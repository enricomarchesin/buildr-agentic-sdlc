// Package config defines heatctl's configuration: the YAML model, its
// defaults, strict parsing (unknown keys are an error) and every validation
// rule of SPEC.md section 4.
//
// Parse decodes a configuration document and returns all errors it finds;
// each error string is "<full YAML key path>: <explanation>", for example
//
//	zones[0].rooms[1].target: 30 must be between 7.0 and 25.0 inclusive (unit C)
//
// so the CLI can prefix it with the file path and print one line per error.
// YAML syntax errors carry the line number when go-yaml v3 provides one.
//
// Load reads a named file and parses it. A file that cannot be read is
// reported as a *LoadError naming the path; its message is already in the
// "<path>: <I/O error>" form, so callers print it as-is instead of adding
// another path prefix.
//
// Diagnostics never disclose the MQTT password. Targets and hysteresis stay
// in the configured unit; Unit.FromC converts only incoming °C readings.
package config

import (
	"errors"
	"io/fs"
	"os"
	"time"
)

// Unit is the temperature unit of the whole configuration (SPEC.md section 3).
type Unit string

const (
	C Unit = "C"
	F Unit = "F"
)

// FromC converts a °C reading into the configured unit. With unit C it is
// the identity; only incoming readings are ever converted (B1).
func (u Unit) FromC(celsius float64) float64 {
	if u == F {
		return celsius*9/5 + 32
	}
	return celsius
}

// Config is a fully parsed and defaulted configuration.
type Config struct {
	Unit    Unit
	MQTT    MQTTConfig
	Control ControlConfig
	Zones   []Zone
}

// MQTTConfig holds the broker connection settings. Username and Password are
// never included in log or status output.
type MQTTConfig struct {
	Broker, ClientID, Username, Password, Zigbee2MQTTTopic string
}

// ControlConfig holds the control timing and thresholds. All durations are
// positive; RelayLease is longer than CycleInterval.
type ControlConfig struct {
	CycleInterval     time.Duration
	Hysteresis        float64
	StaleAfter        time.Duration
	MinSwitchInterval time.Duration
	RelayLease        time.Duration
	StartupGrace      time.Duration
	ConfirmTimeout    time.Duration
}

// Zone is one part of the house with exactly one relay and one or more rooms.
type Zone struct {
	ID    string
	Relay Relay
	Rooms []Room
}

// Relay identifies one switch channel on a device. It is comparable and can
// be used as a map key.
type Relay struct {
	Device string
	Switch int
}

// Room belongs to exactly one zone. Target and Schedule are pointers so an
// omitted value stays distinct from a zero or empty one; a non-nil empty
// Schedule is invalid.
type Room struct {
	ID       string
	Target   *float64  // nil means absent
	Schedule *Schedule // nil means absent
	Sensors  []Sensor
}

// Schedule is a weekly list of target changes. A schedule has at least one
// entry whenever a room is configured with one.
type Schedule []ScheduleEntry

// ScheduleEntry changes a room's target at From. A nil Days means every day.
type ScheduleEntry struct {
	From   Clock
	Target float64
	Days   []Day // nil = every day
}

// Clock is a local wall-clock time of day.
type Clock struct {
	Hour, Minute int
}

// Sensor identifies one temperature reading channel. It is comparable and
// can be used as a map key. A sensor is either a Shelly channel (Device with
// Component) or a Zigbee sensor (Zigbee, the Zigbee2MQTT friendly name).
type Sensor struct {
	Device    string
	Component int
	Zigbee    string
}

// Day is a weekday; the constants run Monday through Sunday.
type Day uint8

const (
	Monday Day = iota
	Tuesday
	Wednesday
	Thursday
	Friday
	Saturday
	Sunday
)

// dayNames are the only accepted values of a schedule entry's "days" list.
var dayNames = [7]string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

// dayByName maps the accepted "days" values to Day constants.
var dayByName = func() map[string]Day {
	m := make(map[string]Day, len(dayNames))
	for i, name := range dayNames {
		m[name] = Day(i)
	}
	return m
}()

// Load reads the configuration file at path and parses it. Read failures are
// reported as *LoadError values naming the path.
func Load(path string) (Config, []error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, []error{&LoadError{Path: path, Err: err}}
	}
	return Parse(data)
}

// LoadError reports that a configuration file could not be read.
type LoadError struct {
	Path string
	Err  error
}

// Error returns "<path>: <I/O reason>". The reason from os.ReadFile already
// repeats the path, so it is reduced to the bare cause to keep the message
// in the "<path>: <I/O error>" form without duplication.
func (e *LoadError) Error() string {
	var pe *fs.PathError
	if errors.As(e.Err, &pe) {
		return e.Path + ": " + pe.Err.Error()
	}
	return e.Path + ": " + e.Err.Error()
}

// Unwrap returns the underlying read error.
func (e *LoadError) Unwrap() error { return e.Err }

// Parse decodes and validates a configuration document. It returns every
// error it finds: syntax errors, unknown keys, wrong types and all violated
// section-4 rules. Defaults (including the unit-dependent hysteresis) are
// applied before validation. The returned Config is only meaningful when the
// error slice is empty.
func Parse(data []byte) (Config, []error) {
	return parseDocument(data)
}
