// Package app is heatctl's runtime: the event loop that serialises the
// control engine, the relay manager and the broker transport, the startup
// gate (R4), the stop path (R5), the L1/L4 event stream and the status
// socket server.
//
// Everything that changes a decision runs on one event-loop goroutine.
// Broker callbacks only enqueue timestamped events, so the engine and the
// relay manager need no locking of their own.
package app

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"heatctl/internal/config"
	"heatctl/internal/control"
	"heatctl/internal/device"
	"heatctl/internal/logging"
	"heatctl/internal/relay"
)

// Broker is the transport the controller needs. *mqtt.Client implements it.
type Broker interface {
	Run(ctx context.Context)
	Send(ctx context.Context, r config.Relay, payload string) error
	RequestStatus(ctx context.Context, r config.Relay) error
	Close()
}

// Options carries the run-time settings that are not part of the
// configuration file.
type Options struct {
	// RuntimeDir is where the status socket is created; empty means the OS
	// temp directory. The directory must already exist: the runtime writes
	// nothing to disk except that one socket (C7, F6.AC5).
	RuntimeDir string
}

// Controller runs one heatctl instance. The On* methods are called from the
// broker's callback goroutine and only enqueue; Run owns the event loop.
type Controller struct {
	cfg  config.Config
	log  logging.Sink
	opts Options

	events chan loopEvent
}

// loopEvent is one thing that happened outside the event loop, with the
// time it was observed. The disconnection reason needs no field: the
// transport already logs it as its own mqtt_disconnected event.
type loopEvent struct {
	at        time.Time     // receipt time, retained across callback dispatch queues
	ev        *device.Event // non-nil for device messages
	connected bool          // the broker (re)connected
	lost      bool          // the broker disconnected
}

// New returns a Controller for cfg. log receives every runtime event; the
// caller owns its lifetime and must Close it after Run returns.
func New(cfg config.Config, log logging.Sink, opts Options) *Controller {
	return &Controller{
		cfg:    cfg,
		log:    log,
		opts:   opts,
		events: make(chan loopEvent, 256),
	}
}

// OnDevice enqueues one device message received from the broker.
func (c *Controller) OnDevice(ev device.Event) {
	at := ev.Received
	if at.IsZero() {
		at = time.Now() // direct callers/tests that do not supply transport time
	}
	c.events <- loopEvent{at: at, ev: &ev}
}

// OnConnected enqueues a successful (re)connection.
func (c *Controller) OnConnected() {
	c.events <- loopEvent{at: time.Now(), connected: true}
}

// OnDisconnected enqueues a disconnection. The reason is logged by the
// transport as its own event; the loop only needs the fact.
func (c *Controller) OnDisconnected(_ error) {
	c.events <- loopEvent{at: time.Now(), lost: true}
}

// stopBudget bounds the whole R5 stop path, below the 5 s the specification
// allows. The device-side lease is the B9 backstop if the broker is gone.
const stopBudget = 3500 * time.Millisecond

// Run starts the status socket, then the broker and the event loop, and
// blocks until a stop signal arrives on stop. It then performs R5 — every
// relay off, broker and socket torn down — and returns exit status 0.
//
// A non-nil error is returned only for setup failures that happen before
// the broker is touched (an unusable status-socket path); the caller prints
// it as a CLI diagnostic and exits non-zero.
func (c *Controller) Run(ctx context.Context, stop <-chan os.Signal, b Broker) (int, error) {
	srv, err := listenStatus(c.opts.RuntimeDir)
	if err != nil {
		return 1, err
	}
	defer srv.Close()

	// The ordinary-work context bounds every ordinary relay send. Cancelling
	// it on stop interrupts a send that is in flight; the stop path itself
	// uses a fresh context so the final off commands can still go out.
	ordinary, cancelOrdinary := context.WithCancel(ctx)
	defer cancelOrdinary()
	mgr := relay.NewManager(ordinary, c.cfg, b, c.log)
	brokerCtx, cancelBroker := context.WithCancel(ctx)
	defer cancelBroker()
	go b.Run(brokerCtx)

	// Signal reception is independent of the event loop: a blocked broker
	// send must not prevent SIGINT/SIGTERM from starting the bounded stop.
	signaled := make(chan struct{})
	var signalOnce sync.Once
	go func() {
		select {
		case <-stop:
			signalOnce.Do(func() { close(signaled) })
			cancelOrdinary()
		case <-ctx.Done():
		case <-brokerCtx.Done():
		}
	}()

	engine := control.New(c.cfg)
	gateOpen := false

	grace := time.NewTimer(c.cfg.Control.StartupGrace)
	defer grace.Stop()
	cycle := time.NewTicker(c.cfg.Control.CycleInterval)
	defer cycle.Stop()

	// The relay-deadline timer services pending changes, lease refreshes and
	// confirmation retries independently of control cycles; a tick of it
	// never evaluates demand and never emits L1.
	var relayTimer *time.Timer
	var relayCh <-chan time.Time
	armRelay := func(now time.Time) {
		d := mgr.NextDeadline(now)
		if d.IsZero() {
			if relayTimer != nil {
				relayTimer.Stop()
			}
			relayCh = nil
			return
		}
		wait := time.Until(d)
		if wait < 0 {
			wait = 0
		}
		if relayTimer == nil {
			relayTimer = time.NewTimer(wait)
		} else {
			if !relayTimer.Stop() {
				select {
				case <-relayTimer.C:
				default:
				}
			}
			relayTimer.Reset(wait)
		}
		relayCh = relayTimer.C
	}
	disarmRelay := func() {
		if relayTimer != nil {
			relayTimer.Stop()
		}
		relayCh = nil
	}

	// openGate is the single R4 transition: the first control cycle from
	// scratch. It runs once, whether grace expiry or readiness opened it.
	openGate := func(now time.Time) {
		if gateOpen {
			return
		}
		gateOpen = true
		grace.Stop()
		snap := engine.Evaluate(now)
		c.logCycle(snap, mgr, now)
		mgr.Activate(now)
		c.applyDesired(mgr, snap, now)
		mgr.Tick(now)
		armRelay(now)
	}

	// A house where no room has sensors is ready immediately (R4).
	if engine.StartupComplete(time.Now()) {
		openGate(time.Now())
	}

	for {
		select {
		case <-signaled:
			c.stop(mgr, b, srv)
			return 0, nil
		case <-ctx.Done():
			cancelOrdinary()
			c.stop(mgr, b, srv)
			return 0, nil
		case ev := <-c.events:
			switch {
			case ev.connected:
				mgr.Connected(ev.at)
				armRelay(time.Now())
			case ev.lost:
				mgr.Disconnected(ev.at)
				disarmRelay()
			default:
				c.handleDevice(ev, engine, mgr, &gateOpen, openGate, armRelay)
				armRelay(time.Now()) // reports can open/close confirmation windows
			}
		case <-grace.C:
			openGate(time.Now())
		case <-cycle.C:
			if gateOpen {
				now := time.Now()
				c.cycle(engine, mgr, now)
				armRelay(now)
			}
		case <-relayCh:
			if gateOpen {
				now := time.Now()
				mgr.Tick(now)
				armRelay(now)
			}
		case req := <-srv.requests:
			now := time.Now()
			data, err := marshalStatus(c.statusSnapshot(engine, mgr, now))
			if err != nil {
				continue
			}
			select {
			case req.reply <- data:
			default: // the handler gave up; nothing is blocked (slow-client isolation)
			}
		}
	}
}

// stop performs R5: cancel ordinary sends, turn every relay off under one
// bounded deadline, then shut the broker and the status socket down.
func (c *Controller) stop(mgr *relay.Manager, b Broker, srv *statusServer) {
	stopCtx, cancel := context.WithTimeout(context.Background(), stopBudget)
	defer cancel()
	mgr.Stop(stopCtx, time.Now())
	b.Close()
	srv.Close()
}

// handleDevice applies one device message. Readings drive control cycles;
// relay status and availability reports never do (PLAN: invalid/retained
// readings, status/availability reports, reconnects and relay-deadline
// ticks cause no control cycle).
func (c *Controller) handleDevice(ev loopEvent, engine *control.Engine, mgr *relay.Manager,
	gateOpen *bool, openGate func(time.Time), armRelay func(time.Time)) {
	de := ev.ev
	received := ev.at
	now := time.Now() // evaluation time; receipt time is used only for freshness/confirmation age
	switch de.Kind {
	case device.KindReading:
		if de.Retained {
			return // defensive: the transport rejects retained readings
		}
		if err := engine.Observe(de.Sensor, de.Celsius, received); err != nil {
			c.log.Event("payload_ignored", map[string]any{
				"topic":  de.Topic,
				"reason": observeReason(err),
				"error":  err.Error(),
			})
			return
		}
		if !*gateOpen {
			// Readings during grace are stored but produce no cycle; the
			// one that completes readiness opens the gate (R4).
			if engine.StartupComplete(now) {
				openGate(now)
			}
			return
		}
		c.cycle(engine, mgr, now)
		armRelay(now)
	case device.KindRelayStatus:
		if de.Retained {
			return // a stale broker-held report is not fresh state (PLAN)
		}
		mgr.SetReported(de.Relay, de.On, now)
	case device.KindRelayOnline:
		switch {
		case de.Retained && de.On:
			// A retained "true" is never fresh availability.
		case de.Retained:
			// A retained "false" (the broker's last will) may be stale but
			// is conservatively taken as offline.
			mgr.SetOnline(de.Relay, false, now)
		default:
			mgr.SetOnline(de.Relay, de.On, now)
		}
	}
}

// cycle is one control cycle (B6): Evaluate, the single L1 event, every
// zone's desired state and the due relay work.
func (c *Controller) cycle(engine *control.Engine, mgr *relay.Manager, now time.Time) {
	snap := engine.Evaluate(now)
	c.logCycle(snap, mgr, now)
	c.applyDesired(mgr, snap, now)
	mgr.Tick(now)
}

// applyDesired records every zone's desired state, in configuration order.
func (c *Controller) applyDesired(mgr *relay.Manager, snap control.Snapshot, now time.Time) {
	for i, z := range snap.Zones {
		mgr.SetDesired(c.cfg.Zones[i].Relay, z.Desired, now)
	}
}

// logCycle writes the single L1 event of one control cycle. Temperatures
// are in the configured unit; nulls are JSON null; zones and rooms follow
// configuration order.
func (c *Controller) logCycle(snap control.Snapshot, mgr *relay.Manager, now time.Time) {
	rooms := make([]map[string]any, 0, len(snap.Rooms))
	for _, r := range snap.Rooms {
		readings := r.Readings
		if readings == nil {
			readings = []float64{}
		}
		rooms = append(rooms, map[string]any{
			"id":          r.ID,
			"readings":    readings,
			"temperature": r.Temperature,
			"target":      r.Target,
			"demand":      r.Demand,
		})
	}
	zones := make([]map[string]any, 0, len(snap.Zones))
	for i, z := range snap.Zones {
		st := mgr.State(c.cfg.Zones[i].Relay)
		zones = append(zones, map[string]any{
			"id":       z.ID,
			"desired":  onOff(z.Desired),
			"reported": st.Reported,
			"degraded": !z.HasTemperature || st.Availability == relay.AvailabilityOffline,
		})
	}
	c.log.Event("control_cycle", map[string]any{
		"schema": 1,
		"ts":     now.UTC().Format(time.RFC3339),
		"unit":   string(snap.Unit),
		"rooms":  rooms,
		"zones":  zones,
	})
}

// observeReason maps an Observe rejection to the stable payload_ignored
// reason. Only out_of_range can arise from transport-parsed readings; the
// fallback keeps the catalog honest for anything else.
func observeReason(err error) string {
	var oe *control.ObserveError
	if errors.As(err, &oe) {
		return oe.Kind.String()
	}
	return "invalid_reading"
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}
