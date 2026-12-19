// Package control is heatctl's decision engine (SPEC.md B1–B6): sensor
// freshness and unit conversion, weekly schedule targets, hysteresis-based
// room demand and zone decisions. It performs no I/O of any kind.
//
// An Engine is created with New and is used from a single goroutine (the
// app's event loop); it is not safe for concurrent use. Evaluate turns the
// current readings into a Snapshot and stores each room's new demand; View
// computes the same picture for the status output without changing any
// stored state. Reading ages use the monotonic component of the supplied
// times when both carry one; only schedule lookup uses local wall time.
package control

import (
	"fmt"
	"math"
	"time"

	"heatctl/internal/config"
)

// minCelsius and maxCelsius bound a sensor reading (R3). The check happens
// in °C, before any conversion to the configured unit.
const (
	minCelsius = -40.0
	maxCelsius = 85.0
)

// reading is a sensor's last valid reading (B1). A zero at means the sensor
// has never reported.
type reading struct {
	value float64 // converted to the configured unit when observed (B1)
	at    time.Time
}

// Engine holds the house's readings and each room's demand between control
// cycles.
type Engine struct {
	cfg config.Config
	// sensors maps each configured sensor to its index in reads.
	sensors map[config.Sensor]int
	reads   []reading

	// roomBase gives, per zone, the offset of the zone's first room in
	// demand; demand holds each room's demand, false until first decided.
	roomBase []int
	demand   []bool
}

// New returns an Engine for cfg. Demand starts false for every room (B4,
// R4): a room inside the hysteresis band starts without demand.
func New(cfg config.Config) *Engine {
	e := &Engine{cfg: cfg, sensors: make(map[config.Sensor]int)}
	for _, zone := range cfg.Zones {
		e.roomBase = append(e.roomBase, len(e.demand))
		for _, room := range zone.Rooms {
			e.demand = append(e.demand, false)
			for _, s := range room.Sensors {
				if _, ok := e.sensors[s]; !ok {
					e.sensors[s] = len(e.reads)
					e.reads = append(e.reads, reading{})
				}
			}
		}
	}
	return e
}

// ObserveErrorKind says why Observe rejected a reading. String gives the
// stable identifier the app logs as an event reason.
type ObserveErrorKind int

const (
	KindUnknownSensor  ObserveErrorKind = iota // the sensor is not in the configuration
	KindNonFiniteValue                         // the value is NaN or infinite
	KindOutOfRange                             // the value is outside −40…85 °C (R3)
)

func (k ObserveErrorKind) String() string {
	switch k {
	case KindUnknownSensor:
		return "unknown_sensor"
	case KindNonFiniteValue:
		return "non_finite_value"
	case KindOutOfRange:
		return "out_of_range"
	}
	return "observe_error"
}

// ObserveError describes a reading Observe rejected. It names the sensor
// and, for value errors, the rejected value; the range error also states the
// permitted range, so the log entry is actionable.
type ObserveError struct {
	Kind   ObserveErrorKind
	Sensor config.Sensor
	Value  float64
}

func (e *ObserveError) Error() string {
	switch e.Kind {
	case KindUnknownSensor:
		return fmt.Sprintf("%s is not configured", describeSensor(e.Sensor))
	case KindNonFiniteValue:
		return fmt.Sprintf("%s: reading %v is not a finite number", describeSensor(e.Sensor), e.Value)
	default:
		return fmt.Sprintf("%s: reading %v °C is outside the allowed range %v to %v °C",
			describeSensor(e.Sensor), e.Value, minCelsius, maxCelsius)
	}
}

func describeSensor(s config.Sensor) string {
	if s.Zigbee != "" {
		return fmt.Sprintf("zigbee sensor %q", s.Zigbee)
	}
	return fmt.Sprintf("sensor %s component %d", s.Device, s.Component)
}

// Observe records a sensor reading in °C (B1). It rejects a sensor that is
// not configured, and values that are not finite numbers or lie outside
// −40…85 °C (checked before conversion), returning an *ObserveError; a
// rejected reading never replaces the sensor's last valid one. On success
// the reading becomes the sensor's last valid reading, timestamped at.
func (e *Engine) Observe(sensor config.Sensor, celsius float64, at time.Time) error {
	i, ok := e.sensors[sensor]
	if !ok {
		return &ObserveError{Kind: KindUnknownSensor, Sensor: sensor}
	}
	if math.IsNaN(celsius) || math.IsInf(celsius, 0) {
		return &ObserveError{Kind: KindNonFiniteValue, Sensor: sensor, Value: celsius}
	}
	if celsius < minCelsius || celsius > maxCelsius {
		return &ObserveError{Kind: KindOutOfRange, Sensor: sensor, Value: celsius}
	}
	value := celsius
	if e.cfg.Unit == config.F {
		value = e.cfg.Unit.FromC(celsius)
	}
	e.reads[i] = reading{value: value, at: at}
	return nil
}

// RoomSnapshot is one room's state at a moment (SPEC.md B2–B4).
type RoomSnapshot struct {
	ID          string
	Readings    []float64 // fresh values, converted to the configured unit
	Temperature *float64  // nil = no fresh sensor
	Target      *float64  // nil = neither fixed target nor schedule
	Demand      bool
}

// ZoneSnapshot is one zone's decision at a moment (SPEC.md B5).
// HasTemperature is false when no room in the zone has a temperature: the
// zone is degraded and its relay should be off.
type ZoneSnapshot struct {
	ID             string
	Desired        bool
	HasTemperature bool
}

// Snapshot is the result of one Evaluate or View, in configuration order.
type Snapshot struct {
	Unit  config.Unit
	Rooms []RoomSnapshot
	Zones []ZoneSnapshot
}

// Evaluate computes the current Snapshot and stores each room's new demand
// (B4–B6): a room demands heat at or below target − hysteresis, stops at or
// above target + hysteresis, and keeps its previous demand in between.
func (e *Engine) Evaluate(now time.Time) Snapshot {
	return e.snapshot(now, true)
}

// View computes the current Snapshot without deciding or storing any
// demand; rooms show the demand their last Evaluate left behind, and the
// zone decisions follow from it.
func (e *Engine) View(now time.Time) Snapshot {
	return e.snapshot(now, false)
}

func (e *Engine) snapshot(now time.Time, commit bool) Snapshot {
	snap := Snapshot{Unit: e.cfg.Unit}
	for zi, zone := range e.cfg.Zones {
		zs := ZoneSnapshot{ID: zone.ID}
		for ri, room := range zone.Rooms {
			rs := e.roomSnapshot(room, e.roomBase[zi]+ri, now, commit)
			snap.Rooms = append(snap.Rooms, rs)
			// Rooms with no temperature do not vote (B5).
			if rs.Temperature != nil {
				zs.HasTemperature = true
				if rs.Demand {
					zs.Desired = true
				}
			}
		}
		snap.Zones = append(snap.Zones, zs)
	}
	return snap
}

// roomSnapshot computes one room's current state. With commit, the room's
// new demand is stored (Evaluate); otherwise the stored demand is reported
// unchanged (View).
func (e *Engine) roomSnapshot(room config.Room, idx int, now time.Time, commit bool) RoomSnapshot {
	rs := RoomSnapshot{ID: room.ID}
	rs.Temperature, rs.Readings = e.freshRoomTemperature(room, now)

	switch {
	case room.Target != nil:
		rs.Target = room.Target // B3: a fixed target always applies
	case room.Schedule != nil:
		if t, ok := targetAt(*room.Schedule, now); ok {
			rs.Target = &t
		}
	}

	demand := e.demand[idx]
	if commit {
		// Demand changes only on Evaluate (B4): the band decides it here,
		// and View reports the demand the last Evaluate left behind.
		if rs.Temperature != nil && rs.Target != nil {
			h := e.cfg.Control.Hysteresis
			switch {
			case *rs.Temperature <= *rs.Target-h: // B4
				demand = true
			case *rs.Temperature >= *rs.Target+h:
				demand = false
			}
		}
		e.demand[idx] = demand
	}
	rs.Demand = demand
	return rs
}

// freshRoomTemperature returns the mean of the room's fresh sensors' last
// valid readings, converted to the configured unit (B1, B2), plus the
// individual converted readings. The temperature is nil when no sensor is
// fresh; a room with no sensors has none either (B2).
func (e *Engine) freshRoomTemperature(room config.Room, now time.Time) (*float64, []float64) {
	var readings []float64
	for _, s := range room.Sensors {
		r := e.reads[e.sensors[s]]
		if !fresh(r.at, now, e.cfg.Control.StaleAfter) {
			continue
		}
		readings = append(readings, r.value)
	}
	if len(readings) == 0 {
		return nil, nil
	}
	var sum float64
	for _, v := range readings {
		sum += v
	}
	temp := sum / float64(len(readings))
	return &temp, readings
}

// StartupComplete reports whether every room that has configured sensors
// currently has a temperature (R4). Sensorless rooms are ignored, so a
// house with none is ready immediately.
func (e *Engine) StartupComplete(now time.Time) bool {
	for _, zone := range e.cfg.Zones {
		for _, room := range zone.Rooms {
			if len(room.Sensors) == 0 {
				continue
			}
			if temp, _ := e.freshRoomTemperature(room, now); temp == nil {
				return false
			}
		}
	}
	return true
}

// fresh reports whether a sensor reading that arrived at has not aged past
// staleAfter (B1). now.Sub uses the monotonic component of the times when
// both carry one, so an OS clock adjustment cannot mark a reading stale
// early; wall time is used otherwise. A negative age (a clock jump back)
// counts as fresh.
func fresh(at, now time.Time, staleAfter time.Duration) bool {
	if at.IsZero() {
		return false
	}
	return now.Sub(at) <= staleAfter
}
