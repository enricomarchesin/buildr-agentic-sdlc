// Package config loads and validates heatctl's configuration file.
package config

import (
	"fmt"
	"os"
	"time"
)

// Unit is the temperature unit of the whole configuration. Every temperature
// heatctl decides on, shows or logs is in this unit.
type Unit string

// The two units heatctl understands.
const (
	Celsius    Unit = "C"
	Fahrenheit Unit = "F"
)

// Config is a validated configuration file.
type Config struct {
	Unit    Unit
	MQTT    MQTT
	Control Control
	Zones   []Zone
}

// MQTT locates the broker and the Zigbee2MQTT base topic.
type MQTT struct {
	Broker           string
	ClientID         string
	Username         string
	Password         string
	Zigbee2MQTTTopic string
}

// Control holds the timings and the hysteresis of the control loop.
type Control struct {
	CycleInterval     time.Duration
	StaleAfter        time.Duration
	MinSwitchInterval time.Duration
	RelayLease        time.Duration
	StartupGrace      time.Duration
	ConfirmTimeout    time.Duration
	Hysteresis        float64 // either side of the target
}

// Zone is one relay and the rooms it heats.
type Zone struct {
	ID    string
	Relay Relay
	Rooms []Room
}

// Relay is one switch channel of a Shelly device.
type Relay struct {
	Device string
	Switch int
}

// Room is a set of sensors with one target. A room with neither Target nor
// Schedule has no target; a room without sensors never votes.
type Room struct {
	ID       string
	Target   *float64
	Schedule []Entry
	Sensors  []Sensor
}

// Entry is one schedule entry: Target from From until the next entry.
// From is minutes after midnight; an empty Days means every day.
type Entry struct {
	From   int
	Target float64
	Days   []time.Weekday
}

// Sensor is one temperature reading channel. A non-empty Zigbee name makes it
// a Zigbee sensor; otherwise Device and Component name a Shelly channel.
type Sensor struct {
	Device    string
	Component int
	Zigbee    string
}

// ID is the sensor's identity inside the house: "shelly:<device>:<component>"
// or "zigbee:<name>".
func (s Sensor) ID() string {
	if s.Zigbee != "" {
		return "zigbee:" + s.Zigbee
	}
	return fmt.Sprintf("shelly:%s:%d", s.Device, s.Component)
}

// Default client id and Zigbee2MQTT base topic, from SPEC section 4.
const (
	defaultClientID         = "heatctl"
	defaultZigbee2MQTTTopic = "zigbee2mqtt"
)

func defaultControl(unit Unit) Control {
	hysteresis := 0.5
	if unit == Fahrenheit {
		hysteresis = 1.0
	}
	return Control{
		CycleInterval:     60 * time.Second,
		StaleAfter:        45 * time.Minute,
		MinSwitchInterval: 5 * time.Minute,
		RelayLease:        15 * time.Minute,
		StartupGrace:      2 * time.Minute,
		ConfirmTimeout:    30 * time.Second,
		Hysteresis:        hysteresis,
	}
}

// Load reads the configuration file at path and parses it.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Parse decodes a configuration, applies the defaults and validates every
// rule of SPEC section 4. If the configuration is invalid it returns a nil
// Config and an Errors holding every problem it found, each naming the
// offending key.
func Parse(data []byte) (*Config, error) {
	p := &parser{}
	cfg := p.parse(data)
	if len(p.errs) > 0 {
		return nil, Errors(p.errs)
	}
	return cfg, nil
}
