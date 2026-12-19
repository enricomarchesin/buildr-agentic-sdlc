package relay

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"heatctl/internal/config"
)

// The tests drive the Manager with explicit timestamps from a fixed base
// time and a fake Sender, so every timer interaction is deterministic.

var base = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

func at(d time.Duration) time.Time { return base.Add(d) }

const (
	min        = time.Minute
	sec        = time.Second
	ms         = time.Millisecond
	onPayload  = "on,900" // default 15 m lease, rounded down to whole seconds
	offPayload = "off"
)

var (
	relayA = config.Relay{Device: "shelly-a", Switch: 0} // zone "ground"
	relayB = config.Relay{Device: "shelly-b", Switch: 2} // zone "upstairs"
)

func testConfig() config.Config {
	return config.Config{
		Unit: config.C,
		Control: config.ControlConfig{
			CycleInterval:     time.Minute,
			Hysteresis:        0.5,
			StaleAfter:        45 * time.Minute,
			MinSwitchInterval: 5 * time.Minute,
			RelayLease:        15 * time.Minute,
			StartupGrace:      2 * time.Minute,
			ConfirmTimeout:    30 * time.Second,
		},
		Zones: []config.Zone{
			{ID: "ground", Relay: relayA},
			{ID: "upstairs", Relay: relayB},
		},
	}
}

// fakeSender records every Send in order and counts status requests. Its
// knobs let a test fail sends or block them until the context is done.
type fakeSender struct {
	mu        sync.Mutex
	sends     []sendRecord
	statuses  map[config.Relay]int
	remaining []time.Duration // context time left at each Send; -1 = no deadline

	fail    bool          // Send returns a definite error
	release chan struct{} // when non-nil, Send waits for it or ctx.Done
	entered chan struct{} // when non-nil, one token per blocked Send entry
}

type sendRecord struct {
	relay   config.Relay
	payload string
	err     error
}

func newFakeSender() *fakeSender {
	return &fakeSender{statuses: map[config.Relay]int{}}
}

func (s *fakeSender) Send(ctx context.Context, r config.Relay, payload string) error {
	if s.release != nil {
		if s.entered != nil {
			select {
			case s.entered <- struct{}{}:
			default:
			}
		}
		select {
		case <-s.release:
		case <-ctx.Done():
			return s.record(r, payload, ctx.Err())
		}
	}
	rem := time.Duration(-1)
	if dl, ok := ctx.Deadline(); ok {
		rem = time.Until(dl)
	}
	s.mu.Lock()
	s.remaining = append(s.remaining, rem)
	s.mu.Unlock()
	if s.fail {
		return s.record(r, payload, errors.New("broker away"))
	}
	return s.record(r, payload, nil)
}

func (s *fakeSender) record(r config.Relay, payload string, err error) error {
	s.mu.Lock()
	s.sends = append(s.sends, sendRecord{relay: r, payload: payload, err: err})
	s.mu.Unlock()
	return err
}

func (s *fakeSender) RequestStatus(_ context.Context, r config.Relay) error {
	s.mu.Lock()
	s.statuses[r]++
	s.mu.Unlock()
	return nil
}

func (s *fakeSender) payloads() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.sends))
	for _, rec := range s.sends {
		out = append(out, rec.payload)
	}
	return out
}

func (s *fakeSender) sendCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sends)
}

func (s *fakeSender) statusCount(r config.Relay) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.statuses[r]
}

// recSink records events synchronously for assertions.
type recSink struct {
	mu     sync.Mutex
	events []recEvent
}

type recEvent struct {
	name   string
	fields map[string]any
}

func (s *recSink) Event(name string, fields map[string]any) {
	cp := make(map[string]any, len(fields))
	for k, v := range fields {
		cp[k] = v
	}
	s.mu.Lock()
	s.events = append(s.events, recEvent{name: name, fields: cp})
	s.mu.Unlock()
}

func (s *recSink) of(name string) []recEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []recEvent
	for _, e := range s.events {
		if e.name == name {
			out = append(out, e)
		}
	}
	return out
}

// newRunningManager returns a Manager that is connected and activated, with
// everything at zero: the state a fresh process has after its first cycle.
func newRunningManager(t *testing.T) (*Manager, *fakeSender, *recSink) {
	t.Helper()
	s := newFakeSender()
	sink := &recSink{}
	m := newManager(context.Background(), testConfig(), s, sink)
	m.Connected(at(0))
	m.Activate(at(0))
	return m, s, sink
}

func assertPayloads(t *testing.T, s *fakeSender, want ...string) {
	t.Helper()
	got := s.payloads()
	if len(got) != len(want) {
		t.Fatalf("payloads = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("payloads = %v, want %v", got, want)
		}
	}
}

// R4: before activation the manager requests status but never sends a
// command, whatever the desired state.
func TestBeforeActivationNoCommands(t *testing.T) {
	m, s, _ := newGraceManager()
	m.SetDesired(relayA, true, at(0))
	m.Tick(at(0))
	m.SetReported(relayA, false, at(0))
	m.Tick(at(time.Hour))
	if s.sendCount() != 0 {
		t.Fatalf("commands sent before activation: %v", s.payloads())
	}
	if s.statusCount(relayA) == 0 {
		t.Fatal("expected a status request on connect")
	}
	// R5 overrides the startup gate: Stop always sends off, even during grace.
	m.Stop(context.Background(), at(time.Hour))
	assertPayloads(t, s, offPayload, offPayload)
}

// The first command of a relay is immediately due when connected, including
// an initial off, and for every configured relay.
func TestFirstCommandImmediateOnActivation(t *testing.T) {
	m, s, _ := newRunningManager(t)
	m.SetDesired(relayA, false, at(0))
	m.SetDesired(relayB, true, at(0))
	assertPayloads(t, s, offPayload, onPayload)
}

// If the broker is away at activation, the desired state is recorded and the
// first command waits for Connected.
func TestFirstCommandWaitsForConnection(t *testing.T) {
	s := newFakeSender()
	m := newManager(context.Background(), testConfig(), s, &recSink{})
	m.Activate(at(0))
	m.SetDesired(relayA, true, at(0))
	if s.sendCount() != 0 {
		t.Fatalf("sent while disconnected: %v", s.payloads())
	}
	m.Connected(at(time.Minute))
	assertPayloads(t, s, onPayload)
}

// B7/F5.AC1: a change less than min_switch_interval after the last switch
// waits until the interval has passed.
func TestMinSwitchIntervalPendingDeadline(t *testing.T) {
	m, s, _ := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	assertPayloads(t, s, onPayload)
	m.SetDesired(relayA, false, at(time.Minute))
	m.Tick(at(4*time.Minute + 59*sec))
	assertPayloads(t, s, onPayload) // still pending
	if d := m.NextDeadline(at(time.Minute)); !d.Equal(at(5 * time.Minute)) {
		t.Fatalf("NextDeadline = %v, want %v", d, at(5*time.Minute))
	}
	m.Tick(at(5 * time.Minute))
	assertPayloads(t, s, onPayload, offPayload)
}

// A desired change that flips back to the commanded state is dropped while
// pending; the latest value always wins.
func TestReversalWhilePendingDropped(t *testing.T) {
	m, s, _ := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	m.SetReported(relayA, true, at(0))            // confirmed; this test concerns B7 only
	m.SetDesired(relayA, false, at(time.Minute))  // pending until 5 m
	m.SetDesired(relayA, true, at(2*time.Minute)) // back to commanded
	m.Tick(at(10 * time.Minute))
	for _, p := range s.payloads() {
		if p == offPayload {
			t.Fatalf("reversed change was sent: %v", s.payloads())
		}
	}
	if n := s.sendCount(); n != 2 { // the on command and one lease refresh
		t.Fatalf("sends = %d (%v), want the on command and a refresh only", n, s.payloads())
	}
}

// B7: only a command Send accepts (nil, including "possibly sent") starts
// min_switch_interval; a definite error does not. The retry of a failed send
// is paced by the manager's bounded wait, never in a tight loop.
func TestDefiniteErrorDoesNotStartInterval(t *testing.T) {
	m, s, _ := newRunningManager(t)
	s.fail = true
	m.SetDesired(relayA, true, at(0))
	if s.sendCount() != 1 {
		t.Fatalf("want one failed attempt, got %v", s.payloads())
	}
	// waitTimeout = min(5 s, lease/3) = 5 s paces the retry.
	if d := m.NextDeadline(at(0)); !d.Equal(at(5 * sec)) {
		t.Fatalf("NextDeadline after failure = %v, want %v", d, at(5*sec))
	}
	m.Tick(at(4 * sec))
	if s.sendCount() != 1 {
		t.Fatal("retried too soon")
	}
	s.fail = false
	m.Tick(at(5 * sec)) // second attempt succeeds: switchTime = 5 s
	assertPayloads(t, s, onPayload, onPayload)
	m.SetDesired(relayA, false, at(time.Minute))
	m.Tick(at(5*time.Minute + 4*sec)) // interval from the successful send
	assertPayloads(t, s, onPayload, onPayload)
	m.Tick(at(5*time.Minute + 5*sec))
	assertPayloads(t, s, onPayload, onPayload, offPayload)
}

// R2/F6.AC1: on reconnect the manager re-sends the last commanded state and
// asks for fresh status; reported state and availability become unknown on
// disconnect.
func TestConnectedResendsLastCommanded(t *testing.T) {
	m, s, _ := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	m.Disconnected(at(time.Minute))
	st := m.State(relayA)
	if st.Reported != "unknown" || st.Availability != AvailabilityUnknown || st.Desired != "on" {
		t.Fatalf("state after disconnect = %+v", st)
	}
	m.Tick(at(2 * time.Minute))
	if s.sendCount() != 1 {
		t.Fatal("sent while disconnected")
	}
	if d := m.NextDeadline(at(2 * time.Minute)); !d.IsZero() {
		t.Fatalf("NextDeadline while disconnected = %v, want zero", d)
	}
	m.Connected(at(3 * time.Minute))
	assertPayloads(t, s, onPayload, onPayload) // initial + re-send
	if s.statusCount(relayA) != 2 || s.statusCount(relayB) != 2 {
		t.Fatalf("status requests = %d/%d, want 2/2", s.statusCount(relayA), s.statusCount(relayB))
	}
}

// F5.AC7: a change waiting under B7 when the broker restarts is not
// accelerated; the reconnect re-sends the old state and the waiting change
// is applied only once the original interval has passed.
func TestReconnectDoesNotResetPendingDeadline(t *testing.T) {
	m, s, _ := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	m.SetDesired(relayA, false, at(4*time.Minute)) // pending until 5 m
	m.Disconnected(at(4*time.Minute + 30*sec))
	m.Connected(at(4*time.Minute + 45*sec))
	assertPayloads(t, s, onPayload, onPayload) // re-send only, no early off
	m.Tick(at(5 * time.Minute))
	assertPayloads(t, s, onPayload, onPayload, offPayload) // original deadline
}

// F5.AC8/R2: a change decided while the broker is away is sent after
// reconnecting (its deadline having passed) and is a switch from that
// moment; further changes wait min_switch_interval from that send.
func TestChangeWhileDisconnectedSentAfterReconnect(t *testing.T) {
	m, s, _ := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	m.Disconnected(at(6 * time.Minute))
	m.SetDesired(relayA, false, at(7*time.Minute)) // recorded, not sent
	m.Tick(at(8 * time.Minute))
	assertPayloads(t, s, onPayload)
	m.Connected(at(9 * time.Minute))
	assertPayloads(t, s, onPayload, onPayload, offPayload) // re-send, then the change
	m.SetDesired(relayA, true, at(10*time.Minute))
	m.Tick(at(13 * time.Minute))
	assertPayloads(t, s, onPayload, onPayload, offPayload)
	m.Tick(at(14 * time.Minute)) // 5 m from the 9 m send
	assertPayloads(t, s, onPayload, onPayload, offPayload, onPayload)
}

// Disconnect suspends lease refreshes and confirmation retries.
func TestDisconnectedSuspendsTimers(t *testing.T) {
	m, s, _ := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	m.SetReported(relayA, true, at(0))
	m.Disconnected(at(time.Minute))
	m.Tick(at(20 * time.Minute)) // refresh and more due, but away
	assertPayloads(t, s, onPayload)
	m.Connected(at(21 * time.Minute))
	assertPayloads(t, s, onPayload, onPayload) // re-send with a fresh lease
	m.SetReported(relayA, true, at(21*time.Minute))
	// The refresh clock restarted at the re-send: nothing until 21 m + 5 m.
	m.Tick(at(25 * time.Minute))
	assertPayloads(t, s, onPayload, onPayload)
}

// F5.AC4: an offline relay marks its zone degraded but cancels no pending
// work and resets no deadline.
func TestOfflineAvailabilityDoesNotCancelPending(t *testing.T) {
	m, s, _ := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	m.SetDesired(relayA, false, at(time.Minute))
	m.SetOnline(relayA, false, at(2*time.Minute))
	if st := m.State(relayA); st.Availability != AvailabilityOffline {
		t.Fatalf("availability = %v, want offline", st.Availability)
	}
	m.Tick(at(5 * time.Minute))
	assertPayloads(t, s, onPayload, offPayload)
}

// B8/F5.AC2: a reported state that differs from the desired one for longer
// than confirm_timeout is re-commanded and logged as a mismatch.
func TestMismatchRetryAndLogging(t *testing.T) {
	m, s, sink := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	m.SetReported(relayA, false, at(5*sec)) // mismatch window opens
	m.Tick(at(29 * sec))                    // confirm_timeout not reached
	assertPayloads(t, s, onPayload)
	m.Tick(at(35 * sec))
	assertPayloads(t, s, onPayload, onPayload)

	mismatches := sink.of(EventRelayMismatch)
	if len(mismatches) != 1 {
		t.Fatalf("mismatch events = %d, want 1", len(mismatches))
	}
	f := mismatches[0].fields
	if f["zone"] != "ground" || f["device"] != "shelly-a" || f["switch"] != 0 {
		t.Fatalf("mismatch identity = %v", f)
	}
	if f["desired"] != "on" || f["reported"] != "off" || f["confirm_timeout"] != "30s" {
		t.Fatalf("mismatch fields = %v", f)
	}
	cmds := sink.of(EventRelayCommand)
	if len(cmds) != 2 {
		t.Fatalf("command events = %d, want 2", len(cmds))
	}
	if cmds[0].fields["payload"] != onPayload || cmds[0].fields["zone"] != "ground" ||
		cmds[0].fields["switch"] != 0 || cmds[0].fields["error"] != nil {
		t.Fatalf("first command event = %v", cmds[0].fields)
	}
}

// F5.AC2 also covers a relay that never answers a command: absence of a
// status report must not disable confirmation.
func TestMissingReportRetriesCommand(t *testing.T) {
	m, s, sink := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	m.Tick(at(29 * sec))
	assertPayloads(t, s, onPayload)
	m.Tick(at(30 * sec))
	assertPayloads(t, s, onPayload, onPayload)
	mismatches := sink.of(EventRelayMismatch)
	if len(mismatches) != 1 || mismatches[0].fields["reported"] != "unknown" {
		t.Fatalf("missing-report mismatch = %+v, want reported unknown", mismatches)
	}
}

// A report received during startup is a current observation and satisfies the
// first command's confirmation when it matches.
func TestStartupReportSurvivesActivation(t *testing.T) {
	m, s, _ := newGraceManager()
	m.SetReported(relayA, true, at(0))
	m.Activate(at(0))
	m.SetDesired(relayA, true, at(0))
	m.Tick(at(time.Minute))
	assertPayloads(t, s, onPayload)
}

func TestLeaseRefreshDoesNotPostponeConfirmation(t *testing.T) {
	cfg := testConfig()
	cfg.Control.RelayLease = 9 * sec
	cfg.Control.ConfirmTimeout = 5 * sec
	s := newFakeSender()
	sink := &recSink{}
	m := newManager(context.Background(), cfg, s, sink)
	m.Connected(at(0))
	m.Activate(at(0))
	m.SetDesired(relayA, true, at(0)) // refresh at 3 s, retry still due at 5 s
	m.Tick(at(3 * sec))
	m.Tick(at(4 * sec))
	assertPayloads(t, s, "on,9", "on,9")
	m.Tick(at(5 * sec))
	assertPayloads(t, s, "on,9", "on,9", "on,9")
	if n := len(sink.of(EventRelayMismatch)); n != 1 {
		t.Fatalf("mismatch events = %d, want one at the original 5 s deadline", n)
	}
}

// A definite send failure is logged on the command event.
func TestCommandFailureLogged(t *testing.T) {
	m, s, sink := newRunningManager(t)
	s.fail = true
	m.SetDesired(relayA, true, at(0))
	cmds := sink.of(EventRelayCommand)
	if len(cmds) != 1 {
		t.Fatalf("command events = %d, want 1", len(cmds))
	}
	if cmds[0].fields["error"] != "broker away" {
		t.Fatalf("command event = %v, want the error", cmds[0].fields)
	}
}

// A matching report clears the mismatch window; later mismatching reports
// open a fresh one.
func TestMismatchMatchingReportClears(t *testing.T) {
	m, s, _ := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	m.SetReported(relayA, false, at(5*sec)) // window at 5 s
	m.SetReported(relayA, true, at(10*sec)) // matches desired: cleared
	m.Tick(at(60 * sec))                    // 55 s after the window would have been due
	assertPayloads(t, s, onPayload)
	m.SetReported(relayA, false, at(70*sec)) // fresh window at 70 s
	m.Tick(at(99 * sec))
	assertPayloads(t, s, onPayload)
	m.Tick(at(100 * sec))
	assertPayloads(t, s, onPayload, onPayload)
}

// Further mismatching reports do not restart the window: the retry stays
// anchored to the first mismatching report.
func TestMismatchReportsDoNotRestartWindow(t *testing.T) {
	m, s, _ := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	m.SetReported(relayA, false, at(5*sec))
	m.SetReported(relayA, false, at(15*sec))
	m.SetReported(relayA, false, at(25*sec))
	m.Tick(at(29 * sec))
	assertPayloads(t, s, onPayload)
	m.Tick(at(35 * sec)) // 30 s after the first mismatching report
	assertPayloads(t, s, onPayload, onPayload)
}

// A failed confirmation retry is paced: at most one attempt per
// confirm_timeout, measured from the attempt.
func TestMismatchRetryThrottledAfterFailure(t *testing.T) {
	m, s, _ := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	m.SetReported(relayA, false, at(5*sec))
	s.fail = true
	m.Tick(at(35 * sec)) // attempt fails
	assertPayloads(t, s, onPayload, onPayload)
	s.fail = false
	m.Tick(at(40 * sec)) // too soon: next attempt is 30 s after the last one
	assertPayloads(t, s, onPayload, onPayload)
	m.Tick(at(65 * sec))
	assertPayloads(t, s, onPayload, onPayload, onPayload)
}

// B8 may not send a pending new state early: while a desired change waits
// under B7, a due confirmation retry does nothing.
func TestMismatchCannotSendPendingEarly(t *testing.T) {
	m, s, _ := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	m.SetDesired(relayA, false, at(time.Minute)) // pending until 5 m
	m.SetReported(relayA, true, at(70*sec))      // mismatch vs desired off
	m.Tick(at(100 * sec))                        // retry would be due
	assertPayloads(t, s, onPayload)
	m.Tick(at(5 * time.Minute)) // the pending change is due
	assertPayloads(t, s, onPayload, offPayload)
	m.SetReported(relayA, true, at(5*time.Minute+10*sec)) // stale report: mismatch
	m.Tick(at(5*time.Minute + 29*sec))
	assertPayloads(t, s, onPayload, offPayload)
	m.Tick(at(5*time.Minute + 40*sec)) // 30 s after the off command
	assertPayloads(t, s, onPayload, offPayload, offPayload)
}

// Reconnect/re-send starts a fresh confirmation window; an old mismatch
// cannot cause an immediate extra command.
func TestReconnectStartsFreshMismatchWindow(t *testing.T) {
	m, s, _ := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	m.SetReported(relayA, false, at(5*sec)) // window due at 35 s
	m.Disconnected(at(10 * sec))
	m.Connected(at(20 * sec)) // re-send clears the old window
	m.Tick(at(35 * sec))
	assertPayloads(t, s, onPayload, onPayload) // re-send only
	m.SetReported(relayA, false, at(36*sec))
	m.Tick(at(49 * sec)) // re-send's fresh window not yet due
	assertPayloads(t, s, onPayload, onPayload)
	m.Tick(at(50 * sec))
	assertPayloads(t, s, onPayload, onPayload, onPayload)
}

// B9: an on relay is refreshed with its lease every third of it, and the
// refresh stops after a successful off.
func TestLeaseRefreshPayloadAndInterval(t *testing.T) {
	m, s, _ := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	m.SetReported(relayA, true, at(0))
	m.Tick(at(4*time.Minute + 59*sec))
	assertPayloads(t, s, onPayload)
	m.Tick(at(5 * time.Minute))
	assertPayloads(t, s, onPayload, onPayload)
	m.Tick(at(10 * time.Minute))
	assertPayloads(t, s, onPayload, onPayload, onPayload)
	m.SetDesired(relayA, false, at(11*time.Minute)) // due: last switch at 0
	assertPayloads(t, s, onPayload, onPayload, onPayload, offPayload)
	m.SetReported(relayA, false, at(11*time.Minute))
	m.Tick(at(16 * time.Minute)) // no more refreshes or confirmation retries
	assertPayloads(t, s, onPayload, onPayload, onPayload, offPayload)
}

// Refreshes do not reset the B7 interval: a change due from the last switch
// is sent as soon as it arrives, even right after a refresh.
func TestRefreshDoesNotResetB7(t *testing.T) {
	m, s, _ := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	m.Tick(at(5 * time.Minute)) // refresh at 5 m
	assertPayloads(t, s, onPayload, onPayload)
	m.SetDesired(relayA, false, at(5*time.Minute+sec)) // due from 0 + 5 m
	assertPayloads(t, s, onPayload, onPayload, offPayload)
}

// The last commanded on state is refreshed even while a different desired
// state waits under B7.
func TestRefreshWhileOffPending(t *testing.T) {
	cfg := testConfig()
	cfg.Control.RelayLease = 9 * time.Minute // refresh every 3 m, MSI 5 m
	s := newFakeSender()
	m := newManager(context.Background(), cfg, s, &recSink{})
	m.Connected(at(0))
	m.Activate(at(0))
	m.SetDesired(relayA, true, at(0))
	m.SetDesired(relayA, false, at(time.Minute)) // pending until 5 m
	m.Tick(at(3 * time.Minute))                  // refresh due first
	assertPayloads(t, s, "on,540", "on,540")
	m.Tick(at(5 * time.Minute))
	assertPayloads(t, s, "on,540", "on,540", offPayload)
}

// Lease, confirmation and reconnect work due together is coalesced into one
// same-state command.
func TestCoalesceRetryAndRefresh(t *testing.T) {
	m, s, sink := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	m.SetReported(relayA, false, at(4*time.Minute+30*sec)) // retry due at 5 m = refresh due
	m.Tick(at(5 * time.Minute))
	assertPayloads(t, s, onPayload, onPayload)
	if n := len(sink.of(EventRelayMismatch)); n != 1 {
		t.Fatalf("mismatch events = %d, want 1", n)
	}
}

// NextDeadline exposes the earliest due timer and nothing else.
func TestNextDeadline(t *testing.T) {
	cfg := testConfig()
	cfg.Control.MinSwitchInterval = 2 * time.Minute
	s := newFakeSender()
	sink := &recSink{}
	m := newManager(context.Background(), cfg, s, sink)
	if d := m.NextDeadline(at(0)); !d.IsZero() {
		t.Fatalf("fresh manager: NextDeadline = %v, want zero", d)
	}
	m.Connected(at(0))
	m.Activate(at(0))
	if d := m.NextDeadline(at(0)); !d.IsZero() {
		t.Fatalf("idle: NextDeadline = %v, want zero", d)
	}
	m.SetDesired(relayA, true, at(0))
	if d := m.NextDeadline(at(0)); !d.Equal(at(30 * sec)) {
		t.Fatalf("after unconfirmed on: NextDeadline = %v, want the 30 s confirmation retry", d)
	}
	m.SetReported(relayA, true, at(0))
	if d := m.NextDeadline(at(0)); !d.Equal(at(5 * time.Minute)) {
		t.Fatalf("after confirmed on: NextDeadline = %v, want the 5 m refresh", d)
	}
	m.SetReported(relayA, false, at(40*sec)) // window at 40 s; desired == commanded
	if d := m.NextDeadline(at(40 * sec)); !d.Equal(at(70 * sec)) {
		t.Fatalf("mismatch: NextDeadline = %v, want %v", d, at(70*sec))
	}
	m.SetDesired(relayA, false, at(50*sec)) // pending until 2 m; retry excluded
	if d := m.NextDeadline(at(50 * sec)); !d.Equal(at(2 * time.Minute)) {
		t.Fatalf("pending: NextDeadline = %v, want the 2 m deadline", d)
	}
	m.Disconnected(at(51 * sec))
	if d := m.NextDeadline(at(51 * sec)); !d.IsZero() {
		t.Fatalf("disconnected: NextDeadline = %v, want zero", d)
	}
}

func TestFailedRefreshDoesNotSpinOnOlderConfirmationDeadline(t *testing.T) {
	cfg := testConfig()
	cfg.Control.RelayLease = 9 * sec // refresh at 3 s
	cfg.Control.ConfirmTimeout = 5 * sec
	s := newFakeSender()
	m := newManager(context.Background(), cfg, s, &recSink{})
	m.Connected(at(0))
	m.Activate(at(0))
	m.SetDesired(relayA, true, at(0))
	s.fail = true
	m.Tick(at(3 * sec)) // refresh is due and fails
	if d := m.NextDeadline(at(4 * sec)); !d.Equal(at(6 * sec)) {
		t.Fatalf("deadline while failed refresh backs off = %v, want retry at 6 s", d)
	}
}

func TestSubsecondLeaseRefreshesWithinAdvertisedLease(t *testing.T) {
	cfg := testConfig()
	cfg.Control.RelayLease = 1500 * ms
	s := newFakeSender()
	m := newManager(context.Background(), cfg, s, &recSink{})
	m.Connected(at(0))
	m.Activate(at(0))
	m.SetDesired(relayA, true, at(0))
	m.SetReported(relayA, true, at(0))
	m.Tick(at(333 * ms))
	assertPayloads(t, s, "on,1")
	m.Tick(at(666 * ms))
	assertPayloads(t, s, "on,1", "on,1")
}

// Every ordinary send has a finite context timeout no greater than 5 s and
// one third of relay_lease.
func TestWaitTimeoutBounds(t *testing.T) {
	m, s, _ := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	rems := s.remainingList()
	if len(rems) != 1 || rems[0] <= 0 || rems[0] > 5*sec {
		t.Fatalf("default wait = %v, want (0, 5 s]", rems)
	}

	cfg := testConfig()
	cfg.Control.RelayLease = 3 * time.Second // wait = lease/3 = 1 s
	s2 := newFakeSender()
	m2 := newManager(context.Background(), cfg, s2, &recSink{})
	m2.Connected(at(0))
	m2.Activate(at(0))
	m2.SetDesired(relayA, true, at(0))
	rems2 := s2.remainingList()
	if len(rems2) != 1 || rems2[0] <= 0 || rems2[0] > sec {
		t.Fatalf("short-lease wait = %v, want (0, 1 s]", rems2)
	}
	assertPayloads(t, s2, "on,3") // lease rounded down to whole seconds
}

// R5/F6.AC4: Stop turns off every configured relay regardless of B7, during
// grace too, and disables all later work. It is idempotent.
func TestStopSendsOffToAllRelays(t *testing.T) {
	m, s, sink := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	m.SetDesired(relayA, false, at(10*sec)) // pending; Stop must ignore it
	stopCtx, cancel := context.WithTimeout(context.Background(), 2*sec)
	defer cancel()
	m.Stop(stopCtx, at(10*sec))

	got := s.payloads()
	if len(got) != 3 || got[0] != onPayload {
		t.Fatalf("payloads = %v, want the on command then two offs", got)
	}
	if got[1] != offPayload || got[2] != offPayload {
		t.Fatalf("Stop payloads = %v, want off for both relays", got)
	}
	offs := sink.of(EventRelayCommand)
	zones := map[string]bool{}
	for _, e := range offs {
		if e.fields["payload"] == offPayload {
			zones[e.fields["zone"].(string)] = true
		}
	}
	if !zones["ground"] || !zones["upstairs"] {
		t.Fatalf("Stop did not log off for every zone: %v", zones)
	}

	m.Connected(at(20 * sec))
	m.Tick(at(time.Hour))
	m.SetDesired(relayB, true, at(time.Hour))
	if s.sendCount() != 3 {
		t.Fatalf("work after Stop: %v", s.payloads())
	}
	m.Stop(stopCtx, at(20*sec))
	if s.sendCount() != 3 {
		t.Fatalf("second Stop re-sent: %v", s.payloads())
	}
}

// Stop with a blocked broker: it interrupts ordinary sends in flight and is by the
// caller's deadline even when the broker is gone, and it interrupts ordinary
// sends in flight.
func TestStopWithBlockedBroker(t *testing.T) {
	s := newFakeSender()
	s.release = make(chan struct{}) // never released
	s.entered = make(chan struct{}, 8)
	m := newManager(context.Background(), testConfig(), s, &recSink{})
	m.Connected(at(0)) // status request only; the fake does not block those
	m.Activate(at(0))

	done := make(chan struct{})
	go func() {
		m.SetDesired(relayA, true, at(0))
		close(done)
	}()
	<-s.entered // an ordinary send is blocked on the network

	stopCtx, cancel := context.WithTimeout(context.Background(), 150*ms)
	defer cancel()
	start := time.Now()
	m.Stop(stopCtx, at(0))
	if elapsed := time.Since(start); elapsed > 2*sec {
		t.Fatalf("Stop took %v, want bounded by the caller deadline", elapsed)
	}
	select {
	case <-done:
	case <-time.After(2 * sec):
		t.Fatal("Stop did not interrupt the ordinary send")
	}
	// The ordinary send and both Stop attempts all failed on their contexts.
	deadline := time.Now().Add(2 * sec)
	for s.sendCount() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * ms)
	}
	if s.sendCount() != 3 {
		t.Fatalf("sends = %d (%v), want 3", s.sendCount(), s.payloads())
	}
}

// Activate is idempotent: a second call must not wipe commanded state.
func TestActivateTwiceKeepsState(t *testing.T) {
	m, s, _ := newRunningManager(t)
	m.SetDesired(relayA, true, at(0))
	m.SetReported(relayA, true, at(0))
	m.Activate(at(time.Minute))
	m.Tick(at(time.Minute))
	assertPayloads(t, s, onPayload)
	if st := m.State(relayA); st.Desired != "on" {
		t.Fatalf("state after re-activation = %+v", st)
	}
}

// A restart builds a fresh Manager: the first command is immediately due
// again, with nothing inherited from the previous process (C7, B7).
func TestRestartFreshManager(t *testing.T) {
	old, _, _ := newRunningManager(t)
	old.SetDesired(relayA, true, at(0))
	old.SetDesired(relayA, false, at(10*sec)) // pending when the process dies

	m, s, _ := newRunningManager(t)
	m.SetDesired(relayA, true, at(time.Hour)) // one hour "later"
	assertPayloads(t, s, onPayload)           // immediate, no inherited deadline
}

func TestStateAndUnknownRelay(t *testing.T) {
	m, _, _ := newRunningManager(t)
	if st := m.State(relayA); st.Desired != "unknown" || st.Reported != "unknown" ||
		st.Availability != AvailabilityUnknown {
		t.Fatalf("initial state = %+v", st)
	}
	m.SetDesired(relayA, false, at(0))
	m.SetReported(relayA, true, at(sec))
	m.SetOnline(relayA, true, at(sec))
	if st := m.State(relayA); st.Desired != "off" || st.Reported != "on" ||
		st.Availability != AvailabilityOnline {
		t.Fatalf("state = %+v", st)
	}
	unknown := config.Relay{Device: "nope", Switch: 9}
	m.SetDesired(unknown, true, at(0))
	m.SetReported(unknown, true, at(0))
	m.SetOnline(unknown, true, at(0))
	m.Tick(at(0))
	if st := m.State(unknown); st.Desired != "unknown" || st.Reported != "unknown" {
		t.Fatalf("unknown relay state = %+v", st)
	}
}

func (s *fakeSender) remainingList() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]time.Duration, len(s.remaining))
	copy(out, s.remaining)
	return out
}

// newGraceManager returns a manager that is connected but not yet
// activated (still inside the startup grace).
func newGraceManager() (*Manager, *fakeSender, *recSink) {
	s := newFakeSender()
	sink := &recSink{}
	m := newManager(context.Background(), testConfig(), s, sink)
	m.Connected(at(0))
	return m, s, sink
}
