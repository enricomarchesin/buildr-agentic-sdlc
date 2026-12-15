// Package control holds heatctl's control logic: sensor readings and room
// temperatures (B1, B2), targets and schedules (B3), heat demand with
// hysteresis (B4), zone decisions (B5), control cycles (B6), relay switching
// with min_switch_interval (B7), confirmation and offline handling (B8), and
// the lease renewal of the dead-man (B9).
//
// The package is pure control logic: it starts no goroutines or timers and
// never calls time.Now. The app drives it with an injected clock, so tests
// can run it at any speed. The Controller is not safe for concurrent use;
// the app calls it from one goroutine.
package control

import (
	"time"

	"heatctl/internal/config"
	"heatctl/internal/eventlog"
)

// Command is a relay command heatctl decided on: turn the relay of the zone
// on or off. Every Command the Controller returns counts as sent at the time
// the caller passed in.
type Command struct {
	Zone string
	On   bool
}

// Snapshot is the state of the last control cycle, and what status shows.
type Snapshot struct {
	Time    time.Time   `json:"ts"`
	Unit    string      `json:"unit"`
	Started bool        `json:"started"` // false until the first control cycle
	Rooms   []RoomState `json:"rooms"`
	Zones   []ZoneState `json:"zones"`
}

// RoomState is one room's view of the last cycle.
type RoomState struct {
	ID          string    `json:"id"`
	Readings    []float64 `json:"readings"`    // fresh sensors' last valid readings
	Temperature *float64  `json:"temperature"` // nil: no fresh sensor
	Target      *float64  `json:"target"`      // nil: no target
	Demand      bool      `json:"demand"`
}

// ZoneState is one zone's view of the last cycle.
type ZoneState struct {
	ID       string `json:"id"`
	Desired  string `json:"desired"`  // "on" or "off"
	Reported string `json:"reported"` // "on", "off" or "unknown"
	Degraded bool   `json:"degraded"`
}

// eps makes boundary comparisons hold: 20.5 >= 20.0 + 0.5 is true, and so
// are the °F cases of F4.AC6.
const eps = 1e-9

type reading struct {
	value float64
	at    time.Time
}

// roomState is what the control logic remembers about a room between cycles.
type roomState struct {
	temp   *float64
	demand bool
}

// zoneState is what the control logic remembers about a zone's relay between
// cycles.
type zoneState struct {
	online        bool      // the relay's device reports itself online
	reportedOn    bool      // the last reported output
	reportedKnown bool      // a status was received at least once
	desired       bool      // the last decision
	issued        bool      // the state the last command asked for
	issuedValid   bool      // at least one command was sent
	lastSwitch    time.Time // the last command that changed the state (B7)
	lastOn        time.Time // the last "on" command, for the lease renewal (B9)
	pending       bool      // a switch deferred by min_switch_interval
	pendingTarget bool
	mismatchSince time.Time // when the reported state started to differ (B8)
	needsResend   bool      // the relay came back online: send the decision again
}

// Controller turns readings and reports into relay commands.
type Controller struct {
	cfg   *config.Config
	log   *eventlog.Logger
	start time.Time

	readings     map[string]reading // sensor id: last valid reading
	staleLogged  map[string]bool    // sensor id: a sensor_stale event was logged
	knownSensors map[string]bool    // sensor id: the configuration lists it

	rooms map[string]*roomState // room id
	zones map[string]*zoneState // zone id

	snap    Snapshot
	started bool // the first control cycle ran
}

// New returns a Controller for cfg. start is the time heatctl started; the
// startup grace (R4) counts from it. log may be nil.
func New(cfg *config.Config, log *eventlog.Logger, start time.Time) *Controller {
	c := &Controller{
		cfg:          cfg,
		log:          log,
		start:        start,
		readings:     map[string]reading{},
		staleLogged:  map[string]bool{},
		knownSensors: map[string]bool{},
		rooms:        map[string]*roomState{},
		zones:        map[string]*zoneState{},
	}
	for _, z := range cfg.Zones {
		c.zones[z.ID] = &zoneState{online: true}
		for _, r := range z.Rooms {
			c.rooms[r.ID] = &roomState{}
			for _, s := range r.Sensors {
				c.knownSensors[s.ID()] = true
			}
		}
	}
	return c
}

// Reading records a valid sensor reading, already in the configured unit
// (B1). Readings of sensors that are not configured are ignored.
func (c *Controller) Reading(sensorID string, value float64, at time.Time) {
	if !c.knownSensors[sensorID] {
		return
	}
	c.readings[sensorID] = reading{value: value, at: at}
	delete(c.staleLogged, sensorID) // the sensor is fresh again
}

// RelayState records the output a relay's device reported (B8).
func (c *Controller) RelayState(zone string, on bool, at time.Time) {
	zs := c.zones[zone]
	if zs == nil {
		return
	}
	zs.reportedOn = on
	zs.reportedKnown = true
}

// RelayOnline records that a relay's device is online or offline. A relay
// reported offline makes its zone degraded (B8). When the relay comes back
// after the first cycle, the current decision is sent again at the next Due.
func (c *Controller) RelayOnline(zone string, online bool, at time.Time) {
	zs := c.zones[zone]
	if zs == nil {
		return
	}
	if online {
		if !zs.online {
			zs.online = true
			c.log.Event("relay_online", map[string]any{"zone": zone})
			if c.started {
				zs.needsResend = true
			}
		}
		return
	}
	if zs.online {
		zs.online = false
		zs.needsResend = false
		zs.pending = false // commands sent while the relay is offline are lost
		zs.mismatchSince = time.Time{}
		c.log.Event("relay_offline", map[string]any{"zone": zone})
	}
}

// Ready reports whether the first control cycle may run (R4): the startup
// grace has passed, or every room with sensors has a temperature. Once the
// first cycle has run the start is over, and Ready stays true (B6).
func (c *Controller) Ready(now time.Time) bool {
	if c.started || now.Sub(c.start) >= c.cfg.Control.StartupGrace {
		return true
	}
	for _, z := range c.cfg.Zones {
		for _, r := range z.Rooms {
			if len(r.Sensors) > 0 && !c.hasTemperature(r, now) {
				return false
			}
		}
	}
	return true
}

// Cycle runs one control cycle (B2–B8) at now and returns the new snapshot
// and the relay commands it decided on. The first cycle commands every relay,
// whatever the relay reports (F6.AC6).
func (c *Controller) Cycle(now time.Time) (Snapshot, []Command) {
	c.started = true
	c.checkStaleSensors(now)

	roomCount := 0
	for _, z := range c.cfg.Zones {
		roomCount += len(z.Rooms)
	}
	rooms := make([]RoomState, 0, roomCount)
	for _, z := range c.cfg.Zones {
		for _, r := range z.Rooms {
			rs := c.rooms[r.ID]
			readings := c.freshReadings(r, now)
			rs.temp = mean(readings)
			target := roomTarget(r, now)
			rs.demand = roomDemand(rs.temp, target, c.cfg.Control.Hysteresis, rs.demand)
			rooms = append(rooms, RoomState{
				ID:          r.ID,
				Readings:    readings,
				Temperature: rs.temp,
				Target:      target,
				Demand:      rs.demand,
			})
		}
	}

	zones := make([]ZoneState, 0, len(c.cfg.Zones))
	var cmds []Command
	for _, z := range c.cfg.Zones {
		zs := c.zones[z.ID]
		desired, degraded := c.decision(z)
		zs.desired = desired
		if cmd, ok := c.applySwitch(z.ID, zs, desired, now); ok {
			cmds = append(cmds, cmd)
		}
		zones = append(zones, ZoneState{
			ID:       z.ID,
			Desired:  onOff(desired),
			Reported: c.reported(zs),
			Degraded: degraded,
		})
	}

	c.snap = Snapshot{Time: now, Unit: string(c.cfg.Unit), Started: true, Rooms: rooms, Zones: zones}
	return c.snap, cmds
}

// Due does the timed work of the dead-man and the confirmation (B8, B9) at
// now: it applies a switch that min_switch_interval deferred, renews the
// lease of every relay that should be on, re-sends a desired state the relay
// did not confirm, and sends the decision of a relay that just came back
// online. The app calls it about once a second. It also logs sensors that
// went stale.
func (c *Controller) Due(now time.Time) []Command {
	c.checkStaleSensors(now)
	if !c.started {
		return nil // no relay command before the first cycle (R4)
	}
	var cmds []Command
	for _, z := range c.cfg.Zones {
		zs := c.zones[z.ID]

		// The relay came back online: send the current decision again (B8).
		if zs.needsResend {
			zs.needsResend = false
			if zs.issuedValid {
				desired, _ := c.decision(z)
				zs.desired = desired
				zs.pending = false
				zs.issued = desired
				zs.mismatchSince = time.Time{}
				if desired {
					zs.lastOn = now
				}
				cmds = append(cmds, Command{Zone: z.ID, On: desired})
			}
		}
		if !zs.online || !zs.issuedValid {
			continue // commands to an offline relay are lost; nothing to renew
		}

		// A switch deferred by min_switch_interval (B7): apply it once the
		// interval has passed, or drop it if the desired state changed back.
		if zs.pending && now.Sub(zs.lastSwitch) >= c.cfg.Control.MinSwitchInterval {
			zs.pending = false
			if zs.pendingTarget != zs.issued {
				c.command(zs, zs.pendingTarget, now)
				cmds = append(cmds, Command{Zone: z.ID, On: zs.pendingTarget})
			}
		}

		// The dead-man (B9): a relay that should be on is re-commanded on
		// once at least relay_lease/3 has passed since its last "on". This
		// renewal is not a switch, and it does not hide a mismatch: a relay
		// that stays off despite renewals is still logged and re-sent (B8).
		if zs.issued && zs.desired && now.Sub(zs.lastOn) >= c.cfg.Control.RelayLease/3 {
			zs.lastOn = now
			cmds = append(cmds, Command{Zone: z.ID, On: true})
		}

		// Confirmation (B8): the reported state, unknown included, that
		// differs from the desired state for longer than confirm_timeout is
		// re-commanded. Every command starts the mismatch clock over, so a
		// re-send happens at most once per confirm_timeout. A deferred switch
		// is not a mismatch: the relay correctly reports the state it was
		// last commanded to.
		if !zs.pending {
			if zs.reportedKnown && zs.reportedOn == zs.desired {
				zs.mismatchSince = time.Time{}
			} else if zs.mismatchSince.IsZero() {
				zs.mismatchSince = now
			} else if now.Sub(zs.mismatchSince) > c.cfg.Control.ConfirmTimeout {
				zs.mismatchSince = time.Time{}
				if zs.desired {
					zs.lastOn = now
				}
				c.log.Event("relay_mismatch", map[string]any{
					"zone":     z.ID,
					"desired":  onOff(zs.desired),
					"reported": c.reported(zs),
				})
				cmds = append(cmds, Command{Zone: z.ID, On: zs.desired})
			}
		}
	}
	return cmds
}

// Resend returns the desired state of every relay, for the app to send after
// an MQTT reconnect (R2). It is empty before the first control cycle.
func (c *Controller) Resend(now time.Time) []Command {
	if !c.started {
		return nil
	}
	cmds := make([]Command, 0, len(c.cfg.Zones))
	for _, z := range c.cfg.Zones {
		zs := c.zones[z.ID]
		cmds = append(cmds, Command{Zone: z.ID, On: zs.desired})
		// A re-send is not a switch (B7), but an "on" renews the lease (B9).
		zs.mismatchSince = time.Time{}
		if zs.desired {
			zs.lastOn = now
		}
	}
	return cmds
}

// Stop returns the commands that turn off every relay heatctl controls,
// regardless of min_switch_interval (R5).
func (c *Controller) Stop() []Command {
	cmds := make([]Command, 0, len(c.cfg.Zones))
	for _, z := range c.cfg.Zones {
		cmds = append(cmds, Command{Zone: z.ID, On: false})
	}
	return cmds
}

// Snapshot returns the state of the last control cycle, with every zone's
// reported relay state as it is now, for status. Before the first cycle it
// is the zero Snapshot, with Started false.
func (c *Controller) Snapshot() Snapshot {
	snap := c.snap
	if !snap.Started {
		return snap
	}
	snap.Zones = make([]ZoneState, len(c.snap.Zones))
	for i, z := range c.snap.Zones {
		z.Reported = c.reported(c.zones[z.ID])
		snap.Zones[i] = z
	}
	return snap
}

// applySwitch commands a new desired state, respecting min_switch_interval
// (B7). The first command of a run is never delayed. A change that comes too
// soon after the last switch becomes pending; Due applies it once the
// interval has passed. It returns the command and whether one was sent.
func (c *Controller) applySwitch(zone string, zs *zoneState, desired bool, now time.Time) (Command, bool) {
	if !zs.issuedValid {
		// The first cycle commands every relay, whatever it reports
		// (F6.AC6). The interval counts from this first command (B7).
		c.command(zs, desired, now)
		return Command{Zone: zone, On: desired}, true
	}
	if desired == zs.issued {
		zs.pending = false // the desired state changed back: drop the pending switch
		return Command{}, false
	}
	if now.Sub(zs.lastSwitch) >= c.cfg.Control.MinSwitchInterval {
		c.command(zs, desired, now)
		return Command{Zone: zone, On: desired}, true
	}
	zs.pending = true
	zs.pendingTarget = desired
	return Command{}, false
}

// command records that a state-changing command was sent to the relay. The
// mismatch clock (B8) starts over: the relay now has confirm_timeout to
// report the state it was just commanded to.
func (c *Controller) command(zs *zoneState, on bool, now time.Time) {
	zs.issued = on
	zs.issuedValid = true
	zs.lastSwitch = now
	zs.pending = false
	zs.mismatchSince = time.Time{}
	if on {
		zs.lastOn = now
	}
}

// decision is the zone's decision from the current room states (B5): on if
// any room with a temperature demands heat. A zone whose relay is reported
// offline, or in which no room has a temperature, is degraded and off.
func (c *Controller) decision(z config.Zone) (desired, degraded bool) {
	zs := c.zones[z.ID]
	anyTemp := false
	for _, r := range z.Rooms {
		if c.rooms[r.ID].temp != nil {
			anyTemp = true
		}
	}
	if !zs.online || !anyTemp {
		return false, true
	}
	for _, r := range z.Rooms {
		if c.rooms[r.ID].demand {
			return true, false
		}
	}
	return false, false
}

// hasTemperature reports whether the room has at least one fresh sensor
// reading at now (B2).
func (c *Controller) hasTemperature(r config.Room, now time.Time) bool {
	for _, s := range r.Sensors {
		if rd, ok := c.readings[s.ID()]; ok && c.fresh(rd, now) {
			return true
		}
	}
	return false
}

// freshReadings returns the fresh sensors' last valid readings, in the order
// the room lists them (B1, B2).
func (c *Controller) freshReadings(r config.Room, now time.Time) []float64 {
	var out []float64
	for _, s := range r.Sensors {
		if rd, ok := c.readings[s.ID()]; ok && c.fresh(rd, now) {
			out = append(out, rd.value)
		}
	}
	return out
}

// fresh reports whether the reading is not older than stale_after (B1).
func (c *Controller) fresh(rd reading, now time.Time) bool {
	return now.Sub(rd.at) <= c.cfg.Control.StaleAfter
}

// checkStaleSensors logs sensor_stale once each time a sensor goes stale.
func (c *Controller) checkStaleSensors(now time.Time) {
	for id, rd := range c.readings {
		if c.staleLogged[id] {
			continue
		}
		if now.Sub(rd.at) > c.cfg.Control.StaleAfter {
			c.staleLogged[id] = true
			c.log.Event("sensor_stale", map[string]any{"sensor": id})
		}
	}
}

// roomTarget is the room's target at now (B3): the fixed target, or the
// schedule's entry that most recently started. A room with neither has no
// target.
func roomTarget(r config.Room, now time.Time) *float64 {
	if r.Target != nil {
		v := *r.Target
		return &v
	}
	if len(r.Schedule) > 0 {
		if v, ok := scheduleTarget(r.Schedule, now); ok {
			return &v
		}
	}
	return nil
}

// roomDemand is the room's demand at a temperature and target (B4). It
// demands heat at or below target − hysteresis, stops at or above target +
// hysteresis, and keeps its previous demand in between. A room with no
// temperature or no target does not demand.
func roomDemand(temp, target *float64, hysteresis float64, prev bool) bool {
	if temp == nil || target == nil {
		return false
	}
	if *temp <= *target-hysteresis+eps {
		return true
	}
	if *temp >= *target+hysteresis-eps {
		return false
	}
	return prev
}

// mean is the mean of the values, or nil for none (B2).
func mean(values []float64) *float64 {
	if len(values) == 0 {
		return nil
	}
	sum := 0.0
	for _, v := range values {
		sum += v
	}
	v := sum / float64(len(values))
	return &v
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func (c *Controller) reported(zs *zoneState) string {
	if !zs.reportedKnown {
		return "unknown"
	}
	return onOff(zs.reportedOn)
}
