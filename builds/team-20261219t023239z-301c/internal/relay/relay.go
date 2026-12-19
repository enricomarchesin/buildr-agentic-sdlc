// Package relay implements heatctl's relay control on top of the fixed MQTT
// command interface of SPEC.md section 5: switching delays (B7), confirmation
// retries (B8), reconnect re-sends and the dead-man lease (B9, R2), the
// startup gating (R4) and the unconditional stop (R5).
//
// # Temporal precedence (normative, from PLAN.md)
//
// R5 stop overrides everything; R4 startup gating overrides ordinary commands;
// broker connectivity gates actual transmission; B7 gates a command that would
// change the commanded state; B8 and lease maintenance may repeat the *same*
// commanded state but may not send a pending new state early. Desired
// evaluation continues while disconnected.
//
// The manager is timer-driven: the app calls its methods with explicit
// timestamps and services due work on Tick/NextDeadline. Ordinary sends are
// performed synchronously on the caller's goroutine, each bounded by a
// timeout no greater than 5 s and one-third of relay_lease, so a stalled
// broker can never stall the event loop for longer. The only exception is
// Stop, which attempts off for every configured relay concurrently under one
// caller deadline.
package relay

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"heatctl/internal/config"
	"heatctl/internal/logging"
)

// Sender publishes relay commands and status requests. *mqtt.Client
// structurally implements it.
type Sender interface {
	Send(ctx context.Context, r config.Relay, payload string) error
	RequestStatus(ctx context.Context, r config.Relay) error
}

// Availability reports whether a relay is reachable. It feeds the app's
// degraded flag (B8, F5.AC4); availability never changes any timing decision.
type Availability uint8

const (
	AvailabilityUnknown Availability = iota
	AvailabilityOnline
	AvailabilityOffline
)

// State is what the app shows for one relay in L1/status: the latest desired
// state, the last reported state and the reported availability. States are
// "on", "off" or "unknown".
type State struct {
	Desired, Reported string
	Availability      Availability
}

// Event names used on the L4 stream (PLAN.md, operator-facing output).
const (
	EventRelayCommand  = "relay_command"
	EventRelayMismatch = "relay_mismatch"
)

// maxSendWait caps how long one ordinary send may wait, whatever the
// configuration.
const maxSendWait = 5 * time.Second

// refreshDivisor is how often the advertised lease is refreshed: about every
// one third of it, so an on relay never expires while commands succeed (B9).
const refreshDivisor = 3

// relayStatus is the in-memory state the Manager keeps for one relay: the
// latest desired state, the last commanded state and its send time, the B7
// switch deadline base, the reported/availability state and the timing of
// confirmation retries and failed sends.
type relayStatus struct {
	desired     bool
	desiredSet  bool
	commanded   bool      // state of the last command that was sent (or possibly sent)
	hasCommand  bool      // a state command was sent at least once since activation
	switchTime  time.Time // when the last commanded-state change was sent (B7 base)
	lastSend    time.Time // when the last successful send of any kind happened
	reported    bool
	reportedSet bool

	confirmAt time.Time // confirmation deadline base; zero when the commanded state was reported
	retryAt   time.Time // earliest time a failed send may be retried; zero when none

	availability Availability
}

// Manager owns the per-relay timing state. The app serializes all calls
// through its event loop; a mutex guards the state anyway because Stop
// completes its concurrent off attempts on other goroutines.
type Manager struct {
	mu     sync.Mutex
	sender Sender
	log    logging.Sink

	order  []config.Relay                // relays in configuration order
	zoneOf map[config.Relay]string       // relay -> zone id, for logs
	relays map[config.Relay]*relayStatus // one entry per configured relay

	base   context.Context // bounds ordinary network waits
	cancel context.CancelFunc
	now    func() time.Time // actual send-completion clock; tests override it
	// stopped guards against later work; it is atomic because Stop must be
	// able to interrupt an ordinary send that holds the mutex for its whole
	// bounded network wait.
	stopped atomic.Bool

	minSwitch      time.Duration
	confirmTimeout time.Duration
	refreshEvery   time.Duration
	waitTimeout    time.Duration
	leaseSeconds   int

	connected bool
	activated bool
}

// NewManager returns a Manager for the configured relays. The constructor's
// ctx bounds ordinary network waits: every send derives its context from it
// and adds a finite timeout no greater than 5 s and one-third of relay_lease.
//
// A fresh Manager inherits nothing from any previous process (C7): no
// commanded state, mismatch window, B7 deadline or lease refresh survives a
// restart; only the device's own lease protects the interval before the new
// first cycle.
func NewManager(ctx context.Context, cfg config.Config, s Sender, log logging.Sink) *Manager {
	m := newManager(ctx, cfg, s, log)
	m.now = time.Now
	return m
}

// newManager uses the caller's logical timestamps for send completion. Tests
// use it to keep explicit-time state transitions deterministic; NewManager is
// the production constructor and uses the actual completion clock.
func newManager(ctx context.Context, cfg config.Config, s Sender, log logging.Sink) *Manager {
	order := make([]config.Relay, 0, len(cfg.Zones))
	zoneOf := make(map[config.Relay]string, len(cfg.Zones))
	relays := make(map[config.Relay]*relayStatus, len(cfg.Zones))
	for _, z := range cfg.Zones {
		if _, dup := relays[z.Relay]; dup {
			// Two zones never share a relay channel (a config rule);
			// stay defensive against a duplicate anyway.
			continue
		}
		order = append(order, z.Relay)
		zoneOf[z.Relay] = z.ID
		relays[z.Relay] = &relayStatus{}
	}
	c, cancel := context.WithCancel(ctx)
	lease := cfg.Control.RelayLease
	return &Manager{
		sender:         s,
		log:            log,
		order:          order,
		zoneOf:         zoneOf,
		relays:         relays,
		base:           c,
		cancel:         cancel,
		minSwitch:      cfg.Control.MinSwitchInterval,
		confirmTimeout: cfg.Control.ConfirmTimeout,
		refreshEvery:   max(time.Duration(max(1, int(lease.Seconds())))*time.Second/refreshDivisor, time.Millisecond),
		waitTimeout:    minDuration(maxSendWait, lease/refreshDivisor),
		leaseSeconds:   max(1, int(lease.Seconds())),
	}
}

// Connected records a (re)connection. Before activation it may request status
// but sends no on/off command (R4). After activation it requests the current
// status of every relay, re-sends each last commanded state (with a fresh
// lease when on), and then services the latest desired state: a change whose
// original B7 deadline has passed is sent now, an earlier one stays pending
// (F5.AC7). The re-send does not reset any B7 deadline; a newly sent desired
// change starts a fresh interval at its send time (F5.AC8).
func (m *Manager) Connected(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.connected = true
	if m.stopped.Load() {
		return
	}
	for _, r := range m.order {
		rs := m.relays[r]
		m.requestStatusLocked(r)
		if !m.activated {
			continue
		}
		if rs.hasCommand {
			// Re-send the last commanded state; a successful send opens a
			// fresh confirmation period and clears the old mismatch window.
			m.sendStateLocked(r, rs, rs.commanded, now, false)
		}
		m.serviceLocked(r, now)
	}
}

// Disconnected makes reported state and availability unknown but preserves
// desired state, last command, pending changes and every B7 deadline (R2).
// Lease refreshes, confirmation retries and pending transmissions are
// suspended; the device-side lease from the last on command remains the B9
// backstop.
func (m *Manager) Disconnected(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.connected = false
	for _, r := range m.order {
		rs := m.relays[r]
		rs.reportedSet = false
		rs.availability = AvailabilityUnknown
	}
}

// Activate opens the startup gate (R4): from now on ordinary commands are
// allowed. Every relay is initialized from scratch — the first on/off command
// of a relay is immediately due when connected, including an initial off, and
// no timestamp or demand from a previous process is inherited (B7, C7).
func (m *Manager) Activate(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activated || m.stopped.Load() {
		return
	}
	m.activated = true
	// Reports and availability received during startup are current device
	// observations, not saved state. Keep them; command timing still starts
	// from zero because this is a fresh Manager (C7).
}

// SetDesired records the latest desired state of a relay, including while
// disconnected or before activation (R4 keeps it from being sent then). When
// the record makes a command immediately due — the relay's first command
// after activation, or a pending change whose B7 deadline has passed — the
// command is sent here; otherwise it stays pending until its deadline.
func (m *Manager) SetDesired(r config.Relay, on bool, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rs := m.relays[r]
	if rs == nil {
		return
	}
	rs.desired = on
	rs.desiredSet = true
	m.serviceLocked(r, now)
}

// SetReported records a fresh relay status report. A report matching the
// desired state clears the mismatch window; a mismatching report opens one
// (only after a command, only while connected), and further mismatching
// reports never restart it (B8).
func (m *Manager) SetReported(r config.Relay, on bool, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rs := m.relays[r]
	if rs == nil {
		return
	}
	rs.reported = on
	rs.reportedSet = true
	// A fresh status packet proves that the device is connected, even if its
	// retained availability message was stale after a broker restart.
	rs.availability = AvailabilityOnline
	if !m.connected || !m.activated || !rs.hasCommand {
		return
	}
	// B8 compares the report with the state last commanded, not with a newer
	// desired state that may still be waiting under B7. A matching report
	// closes the outstanding confirmation window. An opposite report after a
	// match opens a new one; while a window is already open its original
	// deadline is retained.
	if on == rs.commanded {
		rs.confirmAt = time.Time{}
	} else if rs.confirmAt.IsZero() {
		rs.confirmAt = now
	}
}

// SetOnline records a relay's reported availability. Offline marks the zone
// degraded but cancels no desired or pending work and resets no B7 deadline.
func (m *Manager) SetOnline(r config.Relay, online bool, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rs := m.relays[r]
	if rs == nil {
		return
	}
	if online {
		rs.availability = AvailabilityOnline
	} else {
		rs.availability = AvailabilityOffline
	}
}

// Tick services pending desired changes, dead-man refreshes and confirmation
// retries for every relay, in configuration order, using the latest recorded
// desired state. It never evaluates demand and emits no control-cycle event.
func (m *Manager) Tick(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped.Load() || !m.activated || !m.connected {
		return
	}
	for _, r := range m.order {
		m.serviceLocked(r, now)
	}
}

// NextDeadline returns the earliest time at which the manager has work due —
// a pending change, a lease refresh, a confirmation retry or a paced retry of
// a failed send — or the zero time when there is none (before activation,
// while disconnected, after Stop, or when everything is settled). The app
// uses it to service relay timers independently of control cycles.
func (m *Manager) NextDeadline(now time.Time) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped.Load() || !m.activated || !m.connected {
		return time.Time{}
	}
	var next time.Time
	for _, r := range m.order {
		rs := m.relays[r]
		// serviceLocked waits for retryAt before considering any other work.
		// Do not return an earlier confirmation/lease deadline in the meantime,
		// or the app would re-arm an already-expired timer in a busy loop.
		if !rs.retryAt.IsZero() && now.Before(rs.retryAt) {
			if next.IsZero() || rs.retryAt.Before(next) {
				next = rs.retryAt
			}
			continue
		}
		candidate := time.Time{}
		if !rs.retryAt.IsZero() {
			candidate = rs.retryAt
		}
		if rs.desiredSet && rs.hasCommand && rs.desired != rs.commanded {
			if d := rs.switchTime.Add(m.minSwitch); candidate.IsZero() || d.Before(candidate) {
				candidate = d
			}
		}
		if rs.hasCommand && rs.commanded {
			if d := rs.lastSend.Add(m.refreshEvery); candidate.IsZero() || d.Before(candidate) {
				candidate = d
			}
		}
		if rs.hasCommand && rs.desiredSet && rs.desired == rs.commanded && !rs.confirmAt.IsZero() {
			d := rs.confirmAt.Add(m.confirmTimeout)
			if candidate.IsZero() || d.Before(candidate) {
				candidate = d
			}
		}
		if !candidate.IsZero() && (next.IsZero() || candidate.Before(next)) {
			next = candidate
		}
	}
	return next
}

// State returns the latest desired state, last reported state and reported
// availability of a relay, for L1 and status.
func (m *Manager) State(r config.Relay) State {
	m.mu.Lock()
	defer m.mu.Unlock()
	rs := m.relays[r]
	if rs == nil {
		return State{Desired: "unknown", Reported: "unknown"}
	}
	st := State{Desired: "unknown", Reported: "unknown", Availability: rs.availability}
	if rs.desiredSet {
		st.Desired = onOff(rs.desired)
	}
	if rs.reportedSet {
		st.Reported = onOff(rs.reported)
	}
	return st
}

// Stop is R5. It cancels the manager's ordinary-work context, disables every
// future timer, reconnect and desired-state send, and concurrently attempts
// off for every configured relay under the caller's single deadline — during
// startup grace too, and regardless of B7, B8 or the lease. It returns when
// that deadline expires even if the broker is unavailable; failed off
// attempts do not delay exit and the device lease remains the B9 backstop.
// The caller's ctx is independent of the canceled ordinary-work context, and
// no late completion can issue another on or refresh. Stop is idempotent.
func (m *Manager) Stop(ctx context.Context, now time.Time) {
	if !m.stopped.CompareAndSwap(false, true) {
		return // idempotent
	}
	// Cancel without the mutex: an ordinary send may hold it for its whole
	// bounded wait, and interrupting that send is exactly what Stop is for.
	m.cancel()

	var wg sync.WaitGroup
	for _, r := range m.order {
		wg.Add(1)
		go func(r config.Relay) {
			defer wg.Done()
			err := m.sender.Send(ctx, r, "off")
			m.logCommand(r, "off", err)
		}(r)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// serviceLocked performs the work that is due for one relay, in precedence
// order: the desired state (R4/B7 first), then a confirmation retry (B8),
// then a dead-man refresh (B9). The caller holds m.mu.
func (m *Manager) serviceLocked(r config.Relay, now time.Time) {
	if m.stopped.Load() || !m.activated || !m.connected {
		return
	}
	rs := m.relays[r]
	// A failed send is retried on a later bounded tick, never in a tight
	// loop; the first attempt of a send is never delayed by it.
	if !rs.retryAt.IsZero() && now.Before(rs.retryAt) {
		return
	}

	// Desired state: due when it is the relay's first command after
	// activation (immediately due, including an initial off) or when the
	// pending change's original B7 deadline has passed. A too-early change
	// stays pending; its deadline is not restarted by desired fluctuations,
	// reports, disconnects or reconnects.
	if rs.desiredSet && (!rs.hasCommand || rs.desired != rs.commanded) {
		if !rs.hasCommand || !now.Before(rs.switchTime.Add(m.minSwitch)) {
			m.sendStateLocked(r, rs, rs.desired, now, true)
			return
		}
		// Too early: the change stays pending, but fall through so a
		// lease refresh of the last commanded on state still runs (B9).
	}

	// B8 confirmation retry: repeats the same commanded state only (never a
	// pending new state early), at most once per confirm_timeout, and logs
	// the mismatch.
	if rs.hasCommand && rs.desiredSet && rs.desired == rs.commanded && !rs.confirmAt.IsZero() {
		due := rs.confirmAt.Add(m.confirmTimeout)
		if !now.Before(due) {
			// Set the next attempt's base before sending: a failed attempt is
			// still throttled to at most one per confirm_timeout.
			rs.confirmAt = now
			m.logMismatch(r, rs)
			m.sendStateLocked(r, rs, rs.commanded, now, false)
			return
		}
	}

	// B9 dead-man refresh: keep the last commanded on state alive until a
	// successful off, even while a different desired state waits under B7.
	if rs.hasCommand && rs.commanded {
		if !now.Before(rs.lastSend.Add(m.refreshEvery)) {
			// Refreshing the lease must not postpone B8 forever. Preserve an
			// outstanding confirmation window across this same-state refresh.
			confirmAt := rs.confirmAt
			m.sendStateLocked(r, rs, true, now, false)
			rs.confirmAt = confirmAt
		}
	}
}

// sendStateLocked sends one state command and records its outcome. A nil
// result — including an uncertain "possibly sent" one — counts as commanded
// for B7, lease and reconnect purposes; a definite error does not, and paces
// the retry instead. Only a successful send that changes the commanded state
// starts or resets min_switch_interval; refreshes, retries and re-sends do
// not. The caller holds m.mu.
func (m *Manager) sendStateLocked(r config.Relay, rs *relayStatus, on bool, now time.Time, changesState bool) {
	payload := "off"
	if on {
		payload = fmt.Sprintf("on,%d", m.leaseSeconds)
	}
	ctx, cancel := context.WithTimeout(m.base, m.waitTimeout)
	defer cancel()
	err := m.sender.Send(ctx, r, payload)
	sentAt := now
	if m.now != nil {
		sentAt = m.now() // actual completion, not an earlier queue/timer timestamp
	}
	m.logCommand(r, payload, err)
	if m.stopped.Load() {
		return
	}
	if err != nil {
		rs.retryAt = sentAt.Add(m.waitTimeout)
		return
	}
	rs.retryAt = time.Time{}
	rs.commanded = on
	rs.hasCommand = true
	rs.lastSend = sentAt
	// A report already received for this exact commanded state satisfies
	// confirmation; otherwise the deadline starts at this send.
	rs.confirmAt = sentAt
	if rs.reportedSet && rs.reported == on {
		rs.confirmAt = time.Time{}
	}
	if changesState {
		rs.switchTime = sentAt
	}
}

// requestStatusLocked asks a relay for its current status. Its outcome never
// affects switch timing and is not logged as a command. The caller holds m.mu.
func (m *Manager) requestStatusLocked(r config.Relay) {
	ctx, cancel := context.WithTimeout(m.base, m.waitTimeout)
	defer cancel()
	_ = m.sender.RequestStatus(ctx, r)
}

func (m *Manager) logCommand(r config.Relay, payload string, err error) {
	fields := map[string]any{
		"zone":    m.zoneOf[r],
		"device":  r.Device,
		"switch":  r.Switch,
		"payload": payload,
	}
	if err != nil {
		fields["error"] = err.Error()
	}
	m.log.Event(EventRelayCommand, fields)
}

func (m *Manager) logMismatch(r config.Relay, rs *relayStatus) {
	reported := "unknown"
	if rs.reportedSet {
		reported = onOff(rs.reported)
	}
	m.log.Event(EventRelayMismatch, map[string]any{
		"zone":            m.zoneOf[r],
		"device":          r.Device,
		"switch":          r.Switch,
		"desired":         onOff(rs.desired),
		"reported":        reported,
		"confirm_timeout": m.confirmTimeout.String(),
	})
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}
