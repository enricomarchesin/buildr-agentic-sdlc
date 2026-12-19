package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"heatctl/internal/config"
	"heatctl/internal/device"
	"heatctl/internal/logging"
)

// fakeBroker records what the controller sends and reports.
type fakeBroker struct {
	mu      sync.Mutex
	sent    []sentCommand
	runs    int
	closed  bool
	statusR int

	closedCh chan struct{}
	once     sync.Once
}

type sentCommand struct {
	relay   config.Relay
	payload string
	at      time.Time
}

func newFakeBroker() *fakeBroker {
	return &fakeBroker{closedCh: make(chan struct{})}
}

func (b *fakeBroker) Run(ctx context.Context) {
	b.mu.Lock()
	b.runs++
	b.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-b.closedCh:
	}
}

func (b *fakeBroker) Send(_ context.Context, r config.Relay, payload string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sent = append(b.sent, sentCommand{relay: r, payload: payload, at: time.Now()})
	return nil
}

func (b *fakeBroker) RequestStatus(_ context.Context, _ config.Relay) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.statusR++
	return nil
}

func (b *fakeBroker) Close() {
	b.once.Do(func() {
		close(b.closedCh)
		b.mu.Lock()
		b.closed = true
		b.mu.Unlock()
	})
}

func (b *fakeBroker) commands() []sentCommand {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]sentCommand(nil), b.sent...)
}

func (b *fakeBroker) payloads() []string {
	var out []string
	for _, c := range b.commands() {
		out = append(out, c.payload)
	}
	return out
}

func (b *fakeBroker) statusRequests() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.statusR
}

// lineSink captures the JSON-lines stream so tests can assert on parsed
// events, not just on their presence.
type lineSink struct {
	mu sync.Mutex
	sb strings.Builder
	lg *logging.Logger
}

type lockedWriter struct{ s *lineSink }

func (w lockedWriter) Write(p []byte) (int, error) {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	return w.s.sb.Write(p)
}

// Event implements logging.Sink.
func (s *lineSink) Event(event string, fields map[string]any) {
	s.lg.Event(event, fields)
}

func newLineSink() *lineSink {
	s := &lineSink{}
	s.lg = logging.New(lockedWriter{s})
	return s
}

// events parses every line emitted so far.
func (s *lineSink) events(t *testing.T) []map[string]any {
	t.Helper()
	s.mu.Lock()
	text := s.sb.String()
	s.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		if line == "" {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("event line is not JSON: %v: %q", err, line)
		}
		out = append(out, ev)
	}
	return out
}

// countOf returns how many events of one name have been emitted.
func (s *lineSink) countOf(t *testing.T, event string) int {
	n := 0
	for _, ev := range s.events(t) {
		if ev["event"] == event {
			n++
		}
	}
	return n
}

// waitForEvents polls until n events of one name exist, or fails.
func (s *lineSink) waitForEvents(t *testing.T, event string, n int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var matched []map[string]any
		for _, ev := range s.events(t) {
			if ev["event"] == event {
				matched = append(matched, ev)
			}
		}
		if len(matched) >= n {
			return matched
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d %q events (have %d)", n, event, s.countOf(t, event))
	return nil
}

// settle waits a little and asserts the event count stopped changing, so a
// test can prove that nothing extra was emitted.
func (s *lineSink) settle(t *testing.T, event string, want int) {
	t.Helper()
	got := s.countOf(t, event)
	if got != want {
		t.Fatalf("%q events: want %d, got %d", event, want, got)
	}
	time.Sleep(250 * time.Millisecond)
	if got := s.countOf(t, event); got != want {
		t.Fatalf("%q events changed after settling: want %d, got %d", event, want, got)
	}
}

// testConfig is a two-zone house with short test timings: the cycle interval
// is long so only readings create cycles, and the grace period is long so
// readiness opens the gate in most tests.
func testConfig() config.Config {
	t21, t19 := 21.0, 19.0
	return config.Config{
		Unit: config.C,
		MQTT: config.MQTTConfig{Broker: "tcp://127.0.0.1:1883", Zigbee2MQTTTopic: "zigbee2mqtt"},
		Control: config.ControlConfig{
			CycleInterval:     10 * time.Second,
			Hysteresis:        0.5,
			StaleAfter:        time.Minute,
			MinSwitchInterval: 200 * time.Millisecond,
			RelayLease:        2 * time.Second,
			StartupGrace:      30 * time.Second,
			ConfirmTimeout:    300 * time.Millisecond,
		},
		Zones: []config.Zone{
			{
				ID:    "ground",
				Relay: config.Relay{Device: "shelly1", Switch: 0},
				Rooms: []config.Room{
					{ID: "living", Target: &t21, Sensors: []config.Sensor{{Zigbee: "living"}}},
					{ID: "hallway"},
				},
			},
			{
				ID:    "upstairs",
				Relay: config.Relay{Device: "shellypro", Switch: 2},
				Rooms: []config.Room{
					{ID: "bedroom", Target: &t19, Sensors: []config.Sensor{{Device: "shellyht", Component: 0}}},
				},
			},
		},
	}
}

// runner starts a controller and returns the handles tests need.
type runner struct {
	ctrl     *Controller
	broker   *fakeBroker
	sink     *lineSink
	dir      string
	path     string
	stop     chan os.Signal
	done     chan error
	returned chan struct{}
}

func startController(t *testing.T, cfg config.Config, sink *lineSink) *runner {
	t.Helper()
	return startControllerInDir(t, cfg, sink, t.TempDir())
}

func (r *runner) waitStarted(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Lstat(r.path); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("status socket %s was never created", r.path)
}

func (r *runner) stopAndWait(t *testing.T) {
	t.Helper()
	r.stop <- os.Interrupt
	select {
	case <-r.returned:
	case <-time.After(6 * time.Second):
		t.Fatal("controller did not stop")
	}
	select {
	case err := <-r.done:
		if err != nil {
			t.Fatalf("controller Run failed: %v", err)
		}
	default:
	}
}

func reading(sensor config.Sensor, celsius float64) device.Event {
	return device.Event{Kind: device.KindReading, Sensor: sensor, Celsius: celsius}
}

func relayStatusEvent(r config.Relay, on bool, retained bool) device.Event {
	return device.Event{Kind: device.KindRelayStatus, Relay: r, On: on, Retained: retained}
}

func relayOnlineEvent(r config.Relay, on bool, retained bool) device.Event {
	return device.Event{Kind: device.KindRelayOnline, Relay: r, On: on, Retained: retained}
}

func asFloat(t *testing.T, v any) float64 {
	t.Helper()
	f, ok := v.(float64)
	if !ok {
		t.Fatalf("value %v is not a JSON number", v)
	}
	return f
}

// TestL1SchemaAndOrdering is the golden test for the L1 event: complete
// fields, nulls, units and configuration order, exactly one line per cycle,
// and no cycle from reports, retained reports or reconnects.
func TestL1SchemaAndOrdering(t *testing.T) {
	cfg := testConfig()
	sink := newLineSink()
	r := startController(t, cfg, sink)
	r.waitStarted(t)

	living := cfg.Zones[0].Rooms[0].Sensors[0]
	bedroom := cfg.Zones[1].Rooms[0].Sensors[0]

	// The broker connects; during the (long) grace period nothing happens.
	r.sendConnected(t)
	r.sink.settle(t, "control_cycle", 0)

	// One reading leaves the house incomplete: no cycle yet (R4).
	r.send(t, reading(living, 20.4))
	r.sink.settle(t, "control_cycle", 0)
	if cmds := r.broker.payloads(); len(cmds) != 0 {
		t.Fatalf("commands sent before startup completed: %v", cmds)
	}

	// The second reading completes readiness: exactly one first cycle.
	r.send(t, reading(bedroom, 18.5))
	cycles := r.sink.waitForEvents(t, "control_cycle", 1)
	r.sink.settle(t, "control_cycle", 1)

	ev := cycles[0]
	if ev["schema"] != float64(1) {
		t.Errorf("schema: want 1, got %v", ev["schema"])
	}
	if ev["unit"] != "C" {
		t.Errorf("unit: want C, got %v", ev["unit"])
	}
	ts, ok := ev["ts"].(string)
	if !ok {
		t.Fatalf("ts missing: %v", ev)
	}
	parsed, err := time.Parse(time.RFC3339, ts)
	if err != nil || parsed.Location() != time.UTC {
		t.Errorf("ts %q is not RFC 3339 in UTC: %v", ts, err)
	}

	rooms, ok := ev["rooms"].([]any)
	if !ok || len(rooms) != 3 {
		t.Fatalf("rooms: want 3 entries, got %v", ev["rooms"])
	}
	livingRoom := rooms[0].(map[string]any)
	if livingRoom["id"] != "living" {
		t.Errorf("rooms[0].id: want living, got %v", livingRoom["id"])
	}
	if got := livingRoom["readings"].([]any); len(got) != 1 || asFloat(t, got[0]) != 20.4 {
		t.Errorf("living readings: want [20.4], got %v", livingRoom["readings"])
	}
	if asFloat(t, livingRoom["temperature"]) != 20.4 {
		t.Errorf("living temperature: want 20.4, got %v", livingRoom["temperature"])
	}
	if asFloat(t, livingRoom["target"]) != 21.0 {
		t.Errorf("living target: want 21, got %v", livingRoom["target"])
	}
	if livingRoom["demand"] != true {
		t.Errorf("living demand: want true, got %v", livingRoom["demand"])
	}

	hallway := rooms[1].(map[string]any)
	if hallway["id"] != "hallway" {
		t.Errorf("rooms[1].id: want hallway, got %v", hallway["id"])
	}
	if hallway["temperature"] != nil {
		t.Errorf("hallway temperature: want null, got %v", hallway["temperature"])
	}
	if hallway["target"] != nil {
		t.Errorf("hallway target: want null, got %v", hallway["target"])
	}
	if len(hallway["readings"].([]any)) != 0 {
		t.Errorf("hallway readings: want [], got %v", hallway["readings"])
	}
	if hallway["demand"] != false {
		t.Errorf("hallway demand: want false, got %v", hallway["demand"])
	}

	// Zones: both demand heat; nothing reported yet; neither degraded.
	zones, ok := ev["zones"].([]any)
	if !ok || len(zones) != 2 {
		t.Fatalf("zones: want 2 entries, got %v", ev["zones"])
	}
	for i, wantID := range []string{"ground", "upstairs"} {
		z := zones[i].(map[string]any)
		if z["id"] != wantID {
			t.Errorf("zones[%d].id: want %s, got %v", i, wantID, z["id"])
		}
		if z["desired"] != "on" {
			t.Errorf("zones[%d].desired: want on, got %v", i, z["desired"])
		}
		if z["reported"] != "unknown" {
			t.Errorf("zones[%d].reported: want unknown, got %v", i, z["reported"])
		}
		if z["degraded"] != false {
			t.Errorf("zones[%d].degraded: want false, got %v", i, z["degraded"])
		}
	}

	// The first cycle commanded both relays on, with the dead-man lease.
	want := []string{"on,2", "on,2"}
	if got := r.broker.payloads(); !equalStrings(got, want) {
		t.Errorf("commands: want %v, got %v", want, got)
	}

	// A fresh status report and a retained one: neither creates a cycle.
	r.send(t, relayStatusEvent(cfg.Zones[0].Relay, true, false))
	r.send(t, relayStatusEvent(cfg.Zones[0].Relay, false, true))
	r.sink.settle(t, "control_cycle", 1)

	// Retained availability true is never fresh; retained false is taken
	// conservatively as offline and degrades the zone.
	r.send(t, relayOnlineEvent(cfg.Zones[0].Relay, true, true))
	rep := r.queryStatus(t)
	if rep.Zones[0].Degraded {
		t.Errorf("retained online=true degraded the zone")
	}
	r.send(t, relayOnlineEvent(cfg.Zones[0].Relay, false, true))
	rep = r.queryStatus(t)
	if !rep.Zones[0].Degraded {
		t.Errorf("retained online=false did not degrade the zone")
	}
	r.sink.settle(t, "control_cycle", 1)

	// A disconnect and reconnect request status but run no cycle.
	r.sendDisconnected(t)
	r.sendConnected(t)
	r.sink.settle(t, "control_cycle", 1)
	if r.broker.statusRequests() == 0 {
		t.Errorf("reconnect did not request relay status")
	}

	// Stopping turns every relay off and exits cleanly (R5).
	r.stopAndWait(t)
	got := r.broker.payloads()
	if len(got) < 2 || got[len(got)-2] != "off" || got[len(got)-1] != "off" {
		t.Errorf("stop did not command every relay off: %v", got)
	}
	if _, err := os.Lstat(r.path); !os.IsNotExist(err) {
		t.Errorf("status socket %s still exists after exit", r.path)
	}
}

// TestGraceGatesCyclesAndCommands covers R4/F6.AC3: during startup grace no
// cycle runs, no L1 event is written and no relay command is sent; readings
// are stored, and the first cycle after the grace uses them.
func TestGraceGatesCyclesAndCommands(t *testing.T) {
	cfg := testConfig()
	cfg.Control.StartupGrace = 800 * time.Millisecond
	sink := newLineSink()
	r := startController(t, cfg, sink)
	r.waitStarted(t)

	living := cfg.Zones[0].Rooms[0].Sensors[0]
	r.sendConnected(t)

	// A reading during grace is stored but produces no cycle.
	r.send(t, reading(living, 20.4))
	time.Sleep(100 * time.Millisecond)
	r.sink.settle(t, "control_cycle", 0)
	if cmds := r.broker.payloads(); len(cmds) != 0 {
		t.Fatalf("commands sent during grace: %v", cmds)
	}

	// A status query during grace shows the stored reading, no decision yet.
	rep := r.queryStatus(t)
	if rep.Rooms[0].Temperature == nil || *rep.Rooms[0].Temperature != 20.4 {
		t.Errorf("status during grace: want living 20.4, got %+v", rep.Rooms[0])
	}
	if rep.Zones[0].Desired != "unknown" {
		t.Errorf("status during grace: desired should be unknown, got %q", rep.Zones[0].Desired)
	}

	// Grace expiry runs the first cycle from scratch.
	r.sink.waitForEvents(t, "control_cycle", 1)
	r.sink.settle(t, "control_cycle", 1)

	ev := r.sink.events(t)[0]
	zones := ev["zones"].([]any)
	if zones[0].(map[string]any)["desired"] != "on" {
		t.Errorf("ground should demand heat at 20.4 against 21.0, got %v", zones[0])
	}
	if zones[1].(map[string]any)["degraded"] != true {
		t.Errorf("upstairs has no temperature and must be degraded: %v", zones[1])
	}
	if zones[1].(map[string]any)["desired"] != "off" {
		t.Errorf("degraded zone must be off: %v", zones[1])
	}

	// The first cycle commands the decided relays, including the initial
	// off of the degraded zone.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(r.broker.payloads()) == 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	got := r.broker.payloads()
	if len(got) != 2 || got[0] != "on,2" || got[1] != "off" {
		t.Errorf("first cycle commands: want [on,2 off], got %v", got)
	}
}

// TestGateOpensOnce covers the exact transition: readiness opens the gate
// once — no duplicate first cycle — even when the grace expiry fires right
// after it. Readiness is per room: a room has a temperature as soon as one
// of its sensors has reported (B2), so two rooms with one sensor each need
// two readings.
func TestGateOpensOnce(t *testing.T) {
	t21 := 21.0
	cfg := config.Config{
		Unit: config.C,
		MQTT: config.MQTTConfig{Broker: "tcp://127.0.0.1:1883", Zigbee2MQTTTopic: "zigbee2mqtt"},
		Control: config.ControlConfig{
			CycleInterval:     10 * time.Second,
			Hysteresis:        0.5,
			StaleAfter:        time.Minute,
			MinSwitchInterval: 200 * time.Millisecond,
			RelayLease:        2 * time.Second,
			StartupGrace:      600 * time.Millisecond,
			ConfirmTimeout:    300 * time.Millisecond,
		},
		Zones: []config.Zone{{
			ID:    "ground",
			Relay: config.Relay{Device: "shelly1", Switch: 0},
			Rooms: []config.Room{
				{ID: "a", Target: &t21, Sensors: []config.Sensor{{Zigbee: "a"}}},
				{ID: "b", Target: &t21, Sensors: []config.Sensor{{Zigbee: "b"}}},
			},
		}},
	}
	sink := newLineSink()
	r := startController(t, cfg, sink)
	r.waitStarted(t)
	r.sendConnected(t)

	// The first reading gives one room a temperature; the other still has
	// none, so the house is not ready and no cycle runs.
	r.send(t, reading(cfg.Zones[0].Rooms[0].Sensors[0], 20.4))
	r.sink.settle(t, "control_cycle", 0)

	// The second completes readiness: exactly one first cycle.
	r.send(t, reading(cfg.Zones[0].Rooms[1].Sensors[0], 20.2))
	r.sink.waitForEvents(t, "control_cycle", 1)
	// The grace timer fires afterwards; it must not add a second cycle.
	time.Sleep(800 * time.Millisecond)
	r.sink.settle(t, "control_cycle", 1)

	// The first cycle used both readings' rooms: both demand heat.
	ev := r.sink.events(t)[0]
	rooms := ev["rooms"].([]any)
	for i := range rooms {
		room := rooms[i].(map[string]any)
		if room["demand"] != true {
			t.Errorf("room %v: want demand true, got %v", room["id"], room["demand"])
		}
	}
	// One zone, one relay: the first cycle commanded it on, and nothing
	// else switches it (a later lease refresh repeats the same on state).
	cmds := r.broker.payloads()
	if len(cmds) == 0 || cmds[0] != "on,2" {
		t.Errorf("first command: want on,2, got %v", cmds)
	}
	for _, c := range cmds {
		if c != "on,2" {
			t.Errorf("unexpected command %q; nothing may switch the relay twice in one cycle", c)
		}
	}
}

// TestPendingChangeWaitsForMinSwitchInterval covers B7 through the event
// loop: a desired change that comes too soon stays pending and is applied
// once the interval passed, without any extra control cycle (L1).
func TestPendingChangeWaitsForMinSwitchInterval(t *testing.T) {
	cfg := testConfig()
	sink := newLineSink()
	r := startController(t, cfg, sink)
	r.waitStarted(t)

	living := cfg.Zones[0].Rooms[0].Sensors[0]
	bedroom := cfg.Zones[1].Rooms[0].Sensors[0]
	r.sendConnected(t)
	r.send(t, reading(living, 20.4)) // ground demands heat
	r.send(t, reading(bedroom, 18.5))
	r.sink.waitForEvents(t, "control_cycle", 1)

	// Wait until the first on command is recorded.
	deadline := time.Now().Add(3 * time.Second)
	for len(r.broker.commands()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	first := r.broker.commands()[0]

	// A reading that ends the demand well within min_switch_interval.
	r.send(t, reading(living, 21.6))
	r.sink.waitForEvents(t, "control_cycle", 2)

	// The off is pending, not sent immediately.
	time.Sleep(50 * time.Millisecond)
	if cmds := r.broker.payloads(); len(cmds) != 2 {
		t.Fatalf("pending change was sent too early: %v", cmds)
	}

	// Once the interval passed the relay timer applies it — with no new
	// control cycle.
	deadline = time.Now().Add(3 * time.Second)
	for len(r.broker.commands()) < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cmds := r.broker.commands()
	if len(cmds) != 3 || cmds[2].payload != "off" {
		t.Fatalf("pending off was never applied: %v", cmds)
	}
	if cmds[2].at.Sub(first.at) < cfg.Control.MinSwitchInterval {
		t.Errorf("off applied %v after the on command, shorter than min_switch_interval", cmds[2].at.Sub(first.at))
	}
	r.sink.settle(t, "control_cycle", 2)
}

func TestMismatchReportArmsConfirmationTimer(t *testing.T) {
	cfg := testConfig()
	cfg.Control.ConfirmTimeout = 150 * time.Millisecond
	sink := newLineSink()
	r := startController(t, cfg, sink)
	r.waitStarted(t)
	r.sendConnected(t)
	r.send(t, reading(cfg.Zones[0].Rooms[0].Sensors[0], 20.4))
	r.send(t, reading(cfg.Zones[1].Rooms[0].Sensors[0], 18.5))
	r.sink.waitForEvents(t, "control_cycle", 1)

	// The first command is on; an opposite report opens a mismatch window.
	// No further reading or control cycle may be needed to service its timer.
	r.send(t, relayStatusEvent(cfg.Zones[0].Relay, false, false))
	r.sink.waitForEvents(t, "relay_mismatch", 1)
	if got := r.sink.countOf(t, "control_cycle"); got != 1 {
		t.Fatalf("confirmation timer caused %d control cycles, want 1", got)
	}
	r.stopAndWait(t)
}

// TestOutOfRangeReadingIgnored covers R3 through the event loop: the
// reading is logged as payload_ignored with topic and reason, and control
// continues.
func TestOutOfRangeReadingIgnored(t *testing.T) {
	cfg := testConfig()
	sink := newLineSink()
	r := startController(t, cfg, sink)
	r.waitStarted(t)

	living := cfg.Zones[0].Rooms[0].Sensors[0]
	bedroom := cfg.Zones[1].Rooms[0].Sensors[0]
	r.sendConnected(t)
	r.send(t, device.Event{Kind: device.KindReading, Topic: "zigbee2mqtt/living", Sensor: living, Celsius: 90})
	ignored := r.sink.waitForEvents(t, "payload_ignored", 1)[0]
	if ignored["topic"] != "zigbee2mqtt/living" {
		t.Errorf("payload_ignored topic: want zigbee2mqtt/living, got %v", ignored["topic"])
	}
	if ignored["reason"] != "out_of_range" {
		t.Errorf("payload_ignored reason: want out_of_range, got %v", ignored["reason"])
	}
	if _, ok := ignored["error"].(string); !ok {
		t.Errorf("payload_ignored must carry the explanation: %v", ignored)
	}

	// The rejected reading did not count: readiness is still incomplete.
	r.sink.settle(t, "control_cycle", 0)
	r.send(t, reading(living, 20.4))
	r.send(t, reading(bedroom, 18.5))
	r.sink.waitForEvents(t, "control_cycle", 1)
}

// TestUnitFConversion covers the unit rule end to end: readings arrive in °C
// and every L1/status value is in the configured unit.
func TestUnitFConversion(t *testing.T) {
	t68 := 68.0
	cfg := config.Config{
		Unit: config.F,
		MQTT: config.MQTTConfig{Broker: "tcp://127.0.0.1:1883", Zigbee2MQTTTopic: "zigbee2mqtt"},
		Control: config.ControlConfig{
			CycleInterval: 10 * time.Second, Hysteresis: 1.0, StaleAfter: time.Minute,
			MinSwitchInterval: 200 * time.Millisecond, RelayLease: 2 * time.Second,
			StartupGrace: 30 * time.Second, ConfirmTimeout: 300 * time.Millisecond,
		},
		Zones: []config.Zone{{
			ID:    "ground",
			Relay: config.Relay{Device: "shelly1", Switch: 0},
			Rooms: []config.Room{{ID: "living", Target: &t68, Sensors: []config.Sensor{{Zigbee: "living"}}}},
		}},
	}
	sink := newLineSink()
	r := startController(t, cfg, sink)
	r.waitStarted(t)

	r.sendConnected(t)
	// 19.4 °C = 66.92 °F, at or below 68 − 1: the relay turns on.
	r.send(t, reading(cfg.Zones[0].Rooms[0].Sensors[0], 19.4))
	ev := r.sink.waitForEvents(t, "control_cycle", 1)[0]
	if ev["unit"] != "F" {
		t.Fatalf("unit: want F, got %v", ev["unit"])
	}
	room := ev["rooms"].([]any)[0].(map[string]any)
	got := asFloat(t, room["temperature"])
	if got < 66.91 || got > 66.93 {
		t.Errorf("temperature: want 66.92 °F, got %v", got)
	}
	if room["demand"] != true {
		t.Errorf("demand: want true at 66.92 °F against 68 ± 1, got %v", room["demand"])
	}
}

// TestStopDuringGraceTurnsEverythingOff covers R5 during startup grace:
// every relay gets an off command even though no cycle ever ran.
func TestStopDuringGraceTurnsEverythingOff(t *testing.T) {
	cfg := testConfig()
	sink := newLineSink()
	r := startController(t, cfg, sink)
	r.waitStarted(t)

	time.Sleep(100 * time.Millisecond)
	r.stopAndWait(t)

	got := r.broker.payloads()
	if len(got) != 2 || got[0] != "off" || got[1] != "off" {
		t.Errorf("stop during grace: want [off off], got %v", got)
	}
	r.broker.mu.Lock()
	closed, runs := r.broker.closed, r.broker.runs
	r.broker.mu.Unlock()
	if !closed || runs != 1 {
		t.Errorf("broker lifecycle: closed=%v runs=%d", closed, runs)
	}
	r.sink.settle(t, "control_cycle", 0)
}

// TestBrokenStdoutKeepsControlGoing covers L3/F8.AC2 at the app level: when
// the log writer fails, decisions and commands are unchanged.
func TestBrokenStdoutKeepsControlGoing(t *testing.T) {
	cfg := testConfig()
	dir := t.TempDir()
	broken := logging.New(failingWriter{})
	ctrl := New(cfg, broken, Options{RuntimeDir: dir})
	broker := newFakeBroker()
	stop := make(chan os.Signal, 1)
	done := make(chan error, 1)
	go func() {
		_, err := ctrl.Run(context.Background(), stop, broker)
		done <- err
	}()
	t.Cleanup(func() {
		stop <- os.Interrupt
		<-done
	})

	waitForSocket(t, filepath.Join(dir, fmt.Sprintf("heatctl-%d.sock", os.Getuid())))
	living := cfg.Zones[0].Rooms[0].Sensors[0]
	bedroom := cfg.Zones[1].Rooms[0].Sensors[0]
	ctrl.OnConnected()
	ctrl.OnDevice(reading(living, 20.4))
	ctrl.OnDevice(reading(bedroom, 18.5))

	deadline := time.Now().Add(3 * time.Second)
	for len(broker.payloads()) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := broker.payloads(); !equalStrings(got, []string{"on,2", "on,2"}) {
		t.Errorf("control with a broken stdout: want [on,2 on,2], got %v", got)
	}
	broken.Close(context.Background())
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("stdout closed") }

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// helpers on runner ---------------------------------------------------------

// send enqueues a device message, the way the broker dispatcher does.
func (r *runner) send(t *testing.T, ev device.Event) {
	t.Helper()
	r.ctrl.OnDevice(ev)
}

func (r *runner) sendConnected(t *testing.T) {
	t.Helper()
	r.ctrl.OnConnected()
}

func (r *runner) sendDisconnected(t *testing.T) {
	t.Helper()
	r.ctrl.OnDisconnected(errors.New("test: connection lost"))
}

// queryStatus asks the running controller for its status snapshot.
func (r *runner) queryStatus(t *testing.T) statusReport {
	t.Helper()
	data, err := QueryStatus(r.dir)
	if err != nil {
		t.Fatalf("status query failed: %v", err)
	}
	var rep statusReport
	if err := json.Unmarshal(data, &rep); err != nil {
		t.Fatalf("status response is not valid JSON: %v", err)
	}
	return rep
}

func waitForSocket(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Lstat(path); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("status socket %s was never created", path)
}
