package control

import (
	"strings"
	"sync"
	"testing"
	"time"

	"heatctl/internal/config"
	"heatctl/internal/eventlog"
)

// t0 is the start of the tests: 2026-11-02 10:00, a Monday.
var t0 = time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)

func ptr(f float64) *float64 { return &f }

// capture keeps every log line written to it.
type capture struct {
	mu    sync.Mutex
	lines []string
}

func (c *capture) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.lines = append(c.lines, string(p))
	c.mu.Unlock()
	return len(p), nil
}

func (c *capture) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.lines...)
}

// newTestConfig is one zone "ground" with one room "living" (target 20.0,
// one Shelly sensor) and the defaults of SPEC section 4.
func newTestConfig() *config.Config {
	return &config.Config{
		Unit: config.Celsius,
		Control: config.Control{
			CycleInterval:     time.Minute,
			Hysteresis:        0.5,
			StaleAfter:        45 * time.Minute,
			MinSwitchInterval: 5 * time.Minute,
			RelayLease:        15 * time.Minute,
			StartupGrace:      2 * time.Minute,
			ConfirmTimeout:    30 * time.Second,
		},
		Zones: []config.Zone{{
			ID: "ground",
			Rooms: []config.Room{{
				ID:      "living",
				Target:  ptr(20.0),
				Sensors: []config.Sensor{{Device: "shellyht", Component: 0}},
			}},
		}},
	}
}

// newController returns a controller for cfg, the log lines it writes, and
// the logger: tests that check log lines flush first.
func newController(cfg *config.Config) (*Controller, *capture, *eventlog.Logger) {
	cap := &capture{}
	log := eventlog.New(cap)
	return New(cfg, log, t0), cap, log
}

func roomIn(t *testing.T, snap Snapshot, id string) RoomState {
	t.Helper()
	for _, r := range snap.Rooms {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("snapshot has no room %q", id)
	return RoomState{}
}

func zoneIn(t *testing.T, snap Snapshot, id string) ZoneState {
	t.Helper()
	for _, z := range snap.Zones {
		if z.ID == id {
			return z
		}
	}
	t.Fatalf("snapshot has no zone %q", id)
	return ZoneState{}
}

func wantCommands(t *testing.T, got []Command, want ...Command) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d commands %v, want %v", len(got), got, want)
	}
	for i, cmd := range want {
		if got[i] != cmd {
			t.Errorf("command %d = %v, want %v", i, got[i], cmd)
		}
	}
}

// F6.AC3: no cycle is ready during startup_grace unless every room with
// sensors has a temperature.
func TestReadyStartupGrace(t *testing.T) {
	cfg := newTestConfig()
	c, _, _ := newController(cfg)

	if c.Ready(t0) {
		t.Error("Ready is true with no reading and the grace not over")
	}
	if c.Ready(t0.Add(90 * time.Second)) {
		t.Error("Ready is true before the startup grace is over")
	}
	if !c.Ready(t0.Add(2 * time.Minute)) {
		t.Error("Ready is false once the startup grace has passed")
	}

	// With a temperature for every room with sensors, Ready holds at once.
	c.Reading("shelly:shellyht:0", 19.0, t0)
	if !c.Ready(t0) {
		t.Error("Ready is false although every room with sensors has a temperature")
	}

	// Once the first cycle ran, the start is over: a sensor gone stale
	// within the grace does not stop the cycles.
	c.Cycle(t0)
	if !c.Ready(t0.Add(time.Minute + c.cfg.Control.StaleAfter)) {
		t.Error("Ready is false after the first cycle")
	}

	// Before the first cycle there is no timed work and nothing to resend.
	c2, _, _ := newController(cfg)
	if cmds := c2.Due(t0.Add(10 * time.Second)); len(cmds) != 0 {
		t.Errorf("Due before the first cycle returned %v, want nothing", cmds)
	}
	if cmds := c2.Resend(t0.Add(10 * time.Second)); len(cmds) != 0 {
		t.Errorf("Resend before the first cycle returned %v, want nothing", cmds)
	}
}

// F6.AC6: after a restart, the first control cycle decides every relay from
// scratch, whatever the relay reports.
func TestFirstCycleCommandsFromScratch(t *testing.T) {
	// The room is cold: the relay is commanded on.
	cfg := newTestConfig()
	c, _, _ := newController(cfg)
	c.Reading("shelly:shellyht:0", 19.0, t0)
	_, cmds := c.Cycle(t0)
	wantCommands(t, cmds, Command{Zone: "ground", On: true})

	// The room is inside the hysteresis band and the relay was on before the
	// restart: the relay is commanded off.
	cfg = newTestConfig()
	c, _, _ = newController(cfg)
	c.RelayState("ground", true, t0)
	c.Reading("shelly:shellyht:0", 20.1, t0)
	snap, cmds := c.Cycle(t0)
	wantCommands(t, cmds, Command{Zone: "ground", On: false})
	if z := zoneIn(t, snap, "ground"); z.Desired != "off" {
		t.Errorf("desired = %q, want off", z.Desired)
	}
}

// The state before the first cycle is the zero snapshot.
func TestSnapshotBeforeFirstCycle(t *testing.T) {
	c, _, _ := newController(newTestConfig())
	snap := c.Snapshot()
	if snap.Started {
		t.Error("Started is true before the first cycle")
	}
	if len(snap.Rooms) != 0 || len(snap.Zones) != 0 {
		t.Errorf("snapshot holds %v / %v, want it empty", snap.Rooms, snap.Zones)
	}
}

// F2.AC1: the room temperature is the mean of its fresh sensors' readings.
// B1: readings of sensors that are not configured are ignored.
func TestRoomTemperatureIsTheMean(t *testing.T) {
	cfg := newTestConfig()
	cfg.Zones[0].Rooms[0].Sensors = []config.Sensor{
		{Device: "shellyht", Component: 0},
		{Zigbee: "living-display"},
	}
	c, _, _ := newController(cfg)
	c.Reading("shelly:shellyht:0", 19.0, t0)
	c.Reading("zigbee:living-display", 20.0, t0)
	c.Reading("shelly:other:0", 5.0, t0) // not configured

	snap, _ := c.Cycle(t0)
	rs := roomIn(t, snap, "living")
	if len(rs.Readings) != 2 || rs.Readings[0] != 19.0 || rs.Readings[1] != 20.0 {
		t.Errorf("readings = %v, want [19 20]", rs.Readings)
	}
	if rs.Temperature == nil || *rs.Temperature != 19.5 {
		t.Errorf("temperature = %v, want 19.5", rs.Temperature)
	}
}

// F2.AC3: a sensor whose last valid reading is older than stale_after no
// longer counts, and sensor_stale is logged once each time it goes stale.
func TestStaleSensorDropsOut(t *testing.T) {
	cfg := newTestConfig()
	cfg.Zones[0].Rooms[0].Sensors = []config.Sensor{
		{Device: "shellyht", Component: 0},
		{Device: "shellyht", Component: 1},
	}
	c, cap, log := newController(cfg)
	c.Reading("shelly:shellyht:0", 19.0, t0)
	c.Reading("shelly:shellyht:1", 21.0, t0)

	// Exactly stale_after old is still fresh.
	snap, _ := c.Cycle(t0.Add(45 * time.Minute))
	if rs := roomIn(t, snap, "living"); rs.Temperature == nil || *rs.Temperature != 20.0 {
		t.Errorf("temperature = %v, want 20.0", rs.Temperature)
	}

	// One second later the sensor is stale: the room has no temperature and
	// the zone is degraded.
	snap, _ = c.Cycle(t0.Add(45*time.Minute + time.Second))
	if rs := roomIn(t, snap, "living"); rs.Temperature != nil {
		t.Errorf("temperature = %v, want nil", rs.Temperature)
	}
	if z := zoneIn(t, snap, "ground"); !z.Degraded || z.Desired != "off" {
		t.Errorf("zone = %+v, want degraded and off", z)
	}

	// Another cycle does not log the sensor a second time.
	c.Cycle(t0.Add(46 * time.Minute))
	c.Due(t0.Add(47 * time.Minute))

	// A fresh reading makes the sensor fresh again; when it goes stale once
	// more, it is logged again. Both sensors went stale once (2 events), and
	// sensor 0 a second time (3 in total).
	c.Reading("shelly:shellyht:0", 19.0, t0.Add(47*time.Minute))
	c.Cycle(t0.Add(47 * time.Minute))
	c.Cycle(t0.Add(93 * time.Minute)) // 46m after the new reading: stale
	log.Flush(time.Second)

	capLines := cap.all()
	stale := 0
	for _, line := range capLines {
		if strings.Contains(line, `"sensor_stale"`) {
			stale++
		}
	}
	if stale != 3 {
		t.Errorf("logged %d sensor_stale events, want 3: %v", stale, capLines)
	}
}

// F4.AC1 and F4.AC2: target 20.0, a fresh reading of 19.4 commands the relay
// on; 20.4 keeps it on; at 20.5 it is commanded off. The readings drive the
// cycles 6 minutes apart, so min_switch_interval (5m) has passed by then.
func TestDemandHysteresis(t *testing.T) {
	c, _, _ := newController(newTestConfig())
	sensor := "shelly:shellyht:0"

	c.Reading(sensor, 19.4, t0)
	_, cmds := c.Cycle(t0)
	wantCommands(t, cmds, Command{Zone: "ground", On: true})

	c.Reading(sensor, 20.4, t0.Add(6*time.Minute))
	snap, cmds := c.Cycle(t0.Add(6 * time.Minute))
	if len(cmds) != 0 {
		t.Errorf("got commands %v at 20.4, want the relay to stay on", cmds)
	}
	if rs := roomIn(t, snap, "living"); !rs.Demand {
		t.Error("demand = false at 20.4, want it kept on")
	}

	c.Reading(sensor, 20.5, t0.Add(12*time.Minute))
	snap, cmds = c.Cycle(t0.Add(12 * time.Minute))
	wantCommands(t, cmds, Command{Zone: "ground", On: false})
	if rs := roomIn(t, snap, "living"); rs.Demand {
		t.Error("demand = true at 20.5, want false")
	}
}

// A room with no previous demand starts without demand (B4): inside the band
// it neither demands nor stops an existing demand it does not have.
func TestRoomStartsWithoutDemand(t *testing.T) {
	c, _, _ := newController(newTestConfig())
	c.Reading("shelly:shellyht:0", 20.2, t0) // inside the band
	snap, cmds := c.Cycle(t0)
	// The first cycle commands every relay from scratch (F6.AC6): here off.
	wantCommands(t, cmds, Command{Zone: "ground", On: false})
	if rs := roomIn(t, snap, "living"); rs.Demand {
		t.Error("demand = true inside the band with no previous demand")
	}
}

// F4.AC3: one room demands heat and another room in the same zone does not:
// the relay is on. F4.AC5: a room without sensors never changes the decision.
func TestZoneDecision(t *testing.T) {
	cfg := newTestConfig()
	cfg.Zones[0].Rooms = []config.Room{
		{ID: "hallway"}, // no sensors, no target: never votes
		{ID: "bedroom", Target: ptr(19.0), Sensors: []config.Sensor{{Zigbee: "bedroom-display"}}},
		{ID: "living", Target: ptr(20.0), Sensors: []config.Sensor{{Device: "shellyht", Component: 0}}},
	}
	c, _, _ := newController(cfg)
	c.Reading("shelly:shellyht:0", 19.4, t0) // living demands
	c.Reading("zigbee:bedroom-display", 21.0, t0)
	snap, cmds := c.Cycle(t0)
	wantCommands(t, cmds, Command{Zone: "ground", On: true})

	// Nothing demands: hallway still does not vote, the relay is off.
	c.Reading("shelly:shellyht:0", 21.0, t0.Add(time.Minute))
	snap, _ = c.Cycle(t0.Add(time.Minute))
	if rs := roomIn(t, snap, "hallway"); rs.Demand || rs.Temperature != nil || rs.Target != nil {
		t.Errorf("hallway = %+v, want no temperature, no target, no demand", rs)
	}
	if z := zoneIn(t, snap, "ground"); z.Desired != "off" {
		t.Errorf("desired = %q, want off", z.Desired)
	}
}

// F4.AC4: every sensor in a zone goes stale: the relay is commanded off and
// the zone shows as degraded.
func TestAllSensorsStaleCommandOff(t *testing.T) {
	c, _, _ := newController(newTestConfig())
	c.Reading("shelly:shellyht:0", 19.4, t0)
	_, cmds := c.Cycle(t0)
	wantCommands(t, cmds, Command{Zone: "ground", On: true})

	snap, cmds := c.Cycle(t0.Add(44 * time.Minute)) // still fresh
	if len(cmds) != 0 {
		t.Errorf("got commands %v although the reading is still fresh", cmds)
	}
	snap, cmds = c.Cycle(t0.Add(46 * time.Minute)) // stale
	wantCommands(t, cmds, Command{Zone: "ground", On: false})
	if z := zoneIn(t, snap, "ground"); !z.Degraded || z.Desired != "off" {
		t.Errorf("zone = %+v, want degraded and off", z)
	}
}

// F4.AC6: with unit F, target 68.0 and the default hysteresis, a reading of
// 19.4 °C (66.92 °F) turns the relay on, 20.5 °C (68.9 °F) keeps it on, and
// 20.6 °C (69.08 °F) turns it off. The readings arrive already converted.
func TestFahrenheitHysteresis(t *testing.T) {
	cfg := newTestConfig()
	cfg.Unit = config.Fahrenheit
	cfg.Control.Hysteresis = 1.0
	cfg.Zones[0].Rooms[0].Target = ptr(68.0)
	c, _, _ := newController(cfg)
	sensor := "shelly:shellyht:0"

	c.Reading(sensor, 66.92, t0)
	_, cmds := c.Cycle(t0)
	wantCommands(t, cmds, Command{Zone: "ground", On: true})

	c.Reading(sensor, 68.9, t0.Add(6*time.Minute))
	snap, cmds := c.Cycle(t0.Add(6 * time.Minute))
	if len(cmds) != 0 {
		t.Errorf("got commands %v at 68.9, want the relay to stay on", cmds)
	}
	if rs := roomIn(t, snap, "living"); !rs.Demand {
		t.Error("demand = false at 68.9, want it kept on")
	}

	c.Reading(sensor, 69.08, t0.Add(12*time.Minute))
	_, cmds = c.Cycle(t0.Add(12 * time.Minute))
	wantCommands(t, cmds, Command{Zone: "ground", On: false})
}

// F5.AC1: a desired change less than min_switch_interval after the last
// switch is applied only once the interval has passed, and not at all if the
// desired state changed back.
func TestMinSwitchInterval(t *testing.T) {
	sensor := "shelly:shellyht:0"

	// The change waits and is then applied, once.
	c, _, _ := newController(newTestConfig())
	c.Reading(sensor, 19.4, t0)
	_, cmds := c.Cycle(t0)
	wantCommands(t, cmds, Command{Zone: "ground", On: true})
	c.RelayState("ground", true, t0) // the well-behaved relay confirms

	c.Reading(sensor, 20.5, t0.Add(time.Minute))
	_, cmds = c.Cycle(t0.Add(time.Minute))
	if len(cmds) != 0 {
		t.Errorf("got commands %v 1m after the switch, want the change to wait", cmds)
	}
	if cmds := c.Due(t0.Add(4 * time.Minute)); len(cmds) != 0 {
		t.Errorf("got commands %v 4m after the switch, want them to wait", cmds)
	}
	cmds = c.Due(t0.Add(5 * time.Minute))
	wantCommands(t, cmds, Command{Zone: "ground", On: false})

	// The change is dropped when the desired state changes back.
	c, _, _ = newController(newTestConfig())
	c.Reading(sensor, 19.4, t0)
	c.Cycle(t0)
	c.RelayState("ground", true, t0)
	c.Reading(sensor, 20.5, t0.Add(time.Minute))
	if _, cmds := c.Cycle(t0.Add(time.Minute)); len(cmds) != 0 {
		t.Errorf("got commands %v, want the change to wait", cmds)
	}
	c.Reading(sensor, 19.4, t0.Add(2*time.Minute)) // demands again: desired changed back
	c.Cycle(t0.Add(2 * time.Minute))
	for step := 3; step <= 10; step++ {
		// Only lease renewals of the "on" may come now, never an off.
		for _, cmd := range c.Due(t0.Add(time.Duration(step) * time.Minute)) {
			if !cmd.On {
				t.Errorf("got an off command %v after the desired state changed back", cmd)
			}
		}
	}
}

// F5.AC2: a relay that does not report the commanded state within
// confirm_timeout gets the command again, at most once per confirm_timeout,
// with a relay_mismatch event.
func TestConfirmResend(t *testing.T) {
	c, cap, log := newController(newTestConfig())
	c.Reading("shelly:shellyht:0", 19.4, t0)
	_, cmds := c.Cycle(t0) // the relay never reports, so reported stays unknown
	wantCommands(t, cmds, Command{Zone: "ground", On: true})

	// Within confirm_timeout nothing happens; the mismatch starts to count
	// at the first Due.
	if cmds := c.Due(t0.Add(10 * time.Second)); len(cmds) != 0 {
		t.Errorf("got commands %v within confirm_timeout", cmds)
	}
	cmds = c.Due(t0.Add(45 * time.Second)) // more than 30s since the first Due
	wantCommands(t, cmds, Command{Zone: "ground", On: true})

	// But at most once per confirm_timeout: the mismatch clock starts over
	// at the first Due after the re-send.
	if cmds := c.Due(t0.Add(60 * time.Second)); len(cmds) != 0 {
		t.Errorf("got commands %v 15s after the re-send, want at most once per confirm_timeout", cmds)
	}
	if cmds := c.Due(t0.Add(90 * time.Second)); len(cmds) != 0 {
		t.Errorf("got commands %v exactly confirm_timeout after the clock restarted, want them to wait", cmds)
	}
	cmds = c.Due(t0.Add(120 * time.Second))
	wantCommands(t, cmds, Command{Zone: "ground", On: true})

	log.Flush(time.Second)
	lines := cap.all()
	mismatches := 0
	for _, line := range lines {
		if strings.Contains(line, `"relay_mismatch"`) {
			mismatches++
		}
	}
	if mismatches != 2 {
		t.Errorf("logged %d relay_mismatch events, want 2: %v", mismatches, lines)
	}
}

// F5.AC5 and B9: a relay that should be on stays on for longer than
// relay_lease: Due renews it every relay_lease/3, and never commands it off.
func TestLeaseRenewal(t *testing.T) {
	c, _, _ := newController(newTestConfig())
	c.Reading("shelly:shellyht:0", 19.4, t0)
	_, cmds := c.Cycle(t0)
	wantCommands(t, cmds, Command{Zone: "ground", On: true})
	c.RelayState("ground", true, t0)

	var renewals []time.Duration
	for step := 1; step <= 44; step++ { // twice relay_lease, one Due each 30s
		at := t0.Add(time.Duration(step) * 30 * time.Second)
		for _, cmd := range c.Due(at) {
			if !cmd.On {
				t.Fatalf("got an off command at %v during the renewal", cmd)
			}
			renewals = append(renewals, at.Sub(t0))
		}
	}
	want := []time.Duration{5 * time.Minute, 10 * time.Minute, 15 * time.Minute, 20 * time.Minute}
	if len(renewals) != len(want) {
		t.Fatalf("renewals = %v, want %v", renewals, want)
	}
	for i, d := range want {
		if renewals[i] != d {
			t.Errorf("renewal %d at %s, want %s", i, renewals[i], d)
		}
	}
}

// F5.AC4 and B8: a relay reported offline makes its zone degraded, and when
// it comes back online its desired state is sent again.
func TestRelayOfflineAndBack(t *testing.T) {
	c, cap, log := newController(newTestConfig())
	c.Reading("shelly:shellyht:0", 19.4, t0)
	_, cmds := c.Cycle(t0)
	wantCommands(t, cmds, Command{Zone: "ground", On: true})

	c.RelayOnline("ground", false, t0.Add(time.Minute))
	snap, _ := c.Cycle(t0.Add(2 * time.Minute))
	if z := zoneIn(t, snap, "ground"); !z.Degraded || z.Desired != "off" {
		t.Errorf("zone = %+v, want degraded and off", z)
	}

	// The room is still cold, so coming back online sends the decision on
	// again, and the relay is no longer degraded.
	c.RelayOnline("ground", true, t0.Add(3*time.Minute))
	cmds = c.Due(t0.Add(3 * time.Minute))
	wantCommands(t, cmds, Command{Zone: "ground", On: true})
	snap, _ = c.Cycle(t0.Add(4 * time.Minute))
	if z := zoneIn(t, snap, "ground"); z.Degraded {
		t.Error("zone is degraded although the relay is back online")
	}

	log.Flush(time.Second)
	lines := cap.all()
	for _, name := range []string{"relay_offline", "relay_online"} {
		found := false
		for _, line := range lines {
			if strings.Contains(line, `"`+name+`"`) {
				found = true
			}
		}
		if !found {
			t.Errorf("no %s event logged: %v", name, lines)
		}
	}
}

// R2: after a reconnect, the desired state of every relay is re-sent.
func TestResend(t *testing.T) {
	cfg := newTestConfig()
	cfg.Zones = append(cfg.Zones, config.Zone{ID: "upstairs"})
	c, _, _ := newController(cfg)
	c.Reading("shelly:shellyht:0", 19.4, t0)
	c.Cycle(t0)

	cmds := c.Resend(t0.Add(time.Minute))
	wantCommands(t, cmds,
		Command{Zone: "ground", On: true},
		Command{Zone: "upstairs", On: false})
}

// R5: Stop turns off every relay, regardless of min_switch_interval.
func TestStop(t *testing.T) {
	cfg := newTestConfig()
	cfg.Zones = append(cfg.Zones, config.Zone{ID: "upstairs"})
	c, _, _ := newController(cfg)
	c.Reading("shelly:shellyht:0", 19.4, t0)
	c.Cycle(t0) // ground was just switched on, upstairs is off

	wantCommands(t, c.Stop(),
		Command{Zone: "ground", On: false},
		Command{Zone: "upstairs", On: false})

	// Stop also works before the first cycle.
	c2, _, _ := newController(cfg)
	wantCommands(t, c2.Stop(),
		Command{Zone: "ground", On: false},
		Command{Zone: "upstairs", On: false})
}
