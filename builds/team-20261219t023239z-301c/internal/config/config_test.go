package config

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// validYAML is a minimal valid configuration used as the base of many tests.
const validYAML = `
unit: C
mqtt:
  broker: tcp://192.168.1.10:1883
zones:
  - id: ground
    relay: { device: shelly1, switch: 0 }
    rooms:
      - id: living
        target: 21.0
        sensors:
          - { device: htg, component: 0 }
`

// specExampleYAML is the complete example from SPEC.md section 4.
const specExampleYAML = `
unit: C

mqtt:
  broker: tcp://192.168.1.10:1883
  client_id: heatctl
  username: ""
  password: ""
  zigbee2mqtt_topic: zigbee2mqtt

control:
  cycle_interval: 60s
  hysteresis: 0.5
  stale_after: 45m
  min_switch_interval: 5m
  relay_lease: 15m
  startup_grace: 2m
  confirm_timeout: 30s

zones:
  - id: ground
    relay:
      device: shellyplus1-a8032ab1c2d3
      switch: 0
    rooms:
      - id: living
        schedule:
          - { from: "06:30", target: 21.0, days: [mon, tue, wed, thu, fri] }
          - { from: "08:00", target: 21.0, days: [sat, sun] }
          - { from: "22:30", target: 18.0 }
        sensors:
          - { device: shellyhtg3-84fce63a1b2c, component: 0 }
          - { zigbee: living-display }
      - id: hallway
  - id: upstairs
    relay:
      device: shellypro4pm-f008d1d8b8b8
      switch: 2
    rooms:
      - id: bedroom
        target: 19.0
        sensors:
          - { zigbee: bedroom-display }
`

// wantError is one expected error: an exact key path and a substring of the
// explanation that must follow it.
type wantError struct {
	path     string
	contains string
}

// checkErrors asserts that errs matches wants exactly: same count, and every
// error has the wanted path prefix and contains the wanted explanation.
func checkErrors(t *testing.T, errs []error, wants ...wantError) {
	t.Helper()
	if len(errs) != len(wants) {
		t.Fatalf("got %d errors, want %d:\n%s", len(errs), len(wants), formatErrs(errs))
	}
	used := make([]bool, len(errs))
	for _, w := range wants {
		found := false
		for i, err := range errs {
			if used[i] {
				continue
			}
			msg := err.Error()
			if strings.HasPrefix(msg, w.path+": ") && strings.Contains(msg, w.contains) {
				used[i] = true
				found = true
				break
			}
		}
		if !found {
			t.Errorf("no error for key path %q containing %q; got:\n%s", w.path, w.contains, formatErrs(errs))
		}
	}
}

func formatErrs(errs []error) string {
	var b strings.Builder
	for _, err := range errs {
		b.WriteString("  ")
		b.WriteString(err.Error())
		b.WriteString("\n")
	}
	return b.String()
}

// parseOK fails the test unless the YAML parses without errors.
func parseOK(t *testing.T, src string) Config {
	t.Helper()
	c, errs := Parse([]byte(src))
	if len(errs) != 0 {
		t.Fatalf("unexpected errors:\n%s", formatErrs(errs))
	}
	return c
}

func TestSpecExampleIsValid(t *testing.T) {
	c := parseOK(t, specExampleYAML)
	if c.Unit != C {
		t.Errorf("unit = %q, want C", c.Unit)
	}
	if c.MQTT.ClientID != "heatctl" || c.MQTT.Zigbee2MQTTTopic != "zigbee2mqtt" {
		t.Errorf("mqtt defaults wrong: %+v", c.MQTT)
	}
	want := ControlConfig{
		CycleInterval:     60 * time.Second,
		Hysteresis:        0.5,
		StaleAfter:        45 * time.Minute,
		MinSwitchInterval: 5 * time.Minute,
		RelayLease:        15 * time.Minute,
		StartupGrace:      2 * time.Minute,
		ConfirmTimeout:    30 * time.Second,
	}
	if c.Control != want {
		t.Errorf("control = %+v, want %+v", c.Control, want)
	}
	if len(c.Zones) != 2 || len(c.Zones[0].Rooms) != 2 || len(c.Zones[1].Rooms) != 1 {
		t.Fatalf("zone/room structure wrong: %+v", c.Zones)
	}
	living := c.Zones[0].Rooms[0]
	if living.Schedule == nil || len(*living.Schedule) != 3 {
		t.Fatalf("living schedule wrong: %+v", living.Schedule)
	}
	sch := *living.Schedule
	if sch[0].From != (Clock{6, 30}) || sch[2].From != (Clock{22, 30}) {
		t.Errorf("schedule times wrong: %+v", sch)
	}
	if sch[2].Days != nil {
		t.Errorf("entry without days must have nil Days, got %v", sch[2].Days)
	}
	if len(sch[0].Days) != 5 || sch[0].Days[0] != Monday || sch[0].Days[4] != Friday {
		t.Errorf("days wrong: %v", sch[0].Days)
	}
	sensors := living.Sensors
	if len(sensors) != 2 || sensors[0] != (Sensor{Device: "shellyhtg3-84fce63a1b2c", Component: 0}) || sensors[1] != (Sensor{Zigbee: "living-display"}) {
		t.Errorf("sensors wrong: %+v", sensors)
	}
	hallway := c.Zones[0].Rooms[1]
	if hallway.Target != nil || hallway.Schedule != nil || len(hallway.Sensors) != 0 {
		t.Errorf("hallway should have neither target nor schedule nor sensors: %+v", hallway)
	}
	bedroomTarget := *c.Zones[1].Rooms[0].Target
	if bedroomTarget != 19.0 {
		t.Errorf("bedroom target = %v, want 19", bedroomTarget)
	}
}

func TestDefaultsApplied(t *testing.T) {
	c := parseOK(t, validYAML)
	if c.MQTT.ClientID != "heatctl" {
		t.Errorf("client_id = %q, want heatctl", c.MQTT.ClientID)
	}
	if c.MQTT.Username != "" || c.MQTT.Password != "" {
		t.Errorf("username/password should default to empty: %+v", c.MQTT)
	}
	if c.MQTT.Zigbee2MQTTTopic != "zigbee2mqtt" {
		t.Errorf("zigbee2mqtt_topic = %q, want zigbee2mqtt", c.MQTT.Zigbee2MQTTTopic)
	}
	want := ControlConfig{
		CycleInterval:     60 * time.Second,
		Hysteresis:        0.5,
		StaleAfter:        45 * time.Minute,
		MinSwitchInterval: 5 * time.Minute,
		RelayLease:        15 * time.Minute,
		StartupGrace:      2 * time.Minute,
		ConfirmTimeout:    30 * time.Second,
	}
	if c.Control != want {
		t.Errorf("control defaults = %+v, want %+v", c.Control, want)
	}
}

func TestHysteresisDefaultDependsOnUnit(t *testing.T) {
	f := strings.Replace(validYAML, "unit: C\n", "unit: F\n", 1)
	f = strings.Replace(f, "target: 21.0", "target: 70", 1)
	c := parseOK(t, f)
	if c.Control.Hysteresis != 1.0 {
		t.Errorf("unit F default hysteresis = %v, want 1.0", c.Control.Hysteresis)
	}
	explicit := strings.Replace(validYAML, "zones:", "control:\n  hysteresis: 2.0\nzones:", 1)
	c = parseOK(t, explicit)
	if c.Control.Hysteresis != 2.0 {
		t.Errorf("explicit hysteresis = %v, want 2.0", c.Control.Hysteresis)
	}
	zero := strings.Replace(validYAML, "zones:", "control:\n  hysteresis: 0\nzones:", 1)
	if c := parseOK(t, zero); c.Control.Hysteresis != 0 {
		t.Errorf("hysteresis 0 must be kept, got %v", c.Control.Hysteresis)
	}
}

func TestValidVariants(t *testing.T) {
	tests := map[string]string{
		"room without sensors and without target": `
unit: C
mqtt: { broker: b }
zones:
  - id: z
    relay: { device: d, switch: 3 }
    rooms:
      - id: r
`,
		"empty sensors list with target": `
unit: C
mqtt: { broker: b }
zones:
  - id: z
    relay: { device: d, switch: 0 }
    rooms:
      - id: r
        target: 20
        sensors: []
`,
		"same device, different switches": `
unit: C
mqtt: { broker: b }
zones:
  - id: z1
    relay: { device: d, switch: 0 }
    rooms: [{ id: r1, target: 20, sensors: [{ device: s, component: 0 }] }]
  - id: z2
    relay: { device: d, switch: 1 }
    rooms: [{ id: r2, sensors: [{ zigbee: z }], schedule: [{ from: "06:30", target: 20 }] }]
`,
		"same time on different days": `
unit: C
mqtt: { broker: b }
zones:
  - id: z
    relay: { device: d, switch: 0 }
    rooms:
      - id: r
        sensors: [{ zigbee: z }]
        schedule:
          - { from: "06:30", target: 20, days: [mon] }
          - { from: "06:30", target: 21, days: [tue] }
`,
		"schedule without sensors": `
unit: C
mqtt: { broker: b }
zones:
  - id: z
    relay: { device: d, switch: 0 }
    rooms:
      - id: r
        schedule: [{ from: "00:00", target: 20 }]
`,
		"quoted number target": `
unit: C
mqtt: { broker: b }
zones:
  - id: z
    relay: { device: d, switch: 0 }
    rooms:
      - id: r
        target: "21.0"
`,
		"target bounds inclusive": `
unit: C
mqtt: { broker: b }
zones:
  - id: z
    relay: { device: d, switch: 0 }
    rooms:
      - id: r
        target: 7.0
        sensors: [{ device: s, component: 0 }]
  - id: z2
    relay: { device: d2, switch: 0 }
    rooms:
      - id: r2
        target: 25
        sensors: [{ zigbee: z2 }]
`,
	}
	for name, src := range tests {
		t.Run(name, func(t *testing.T) { parseOK(t, src) })
	}
}

func TestRequiredAndUnknownKeys(t *testing.T) {
	tests := []struct {
		name  string
		src   string
		wants []wantError
	}{
		{
			"unit missing",
			"mqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r }] }]\n",
			[]wantError{{"unit", "required"}},
		},
		{
			"unit invalid",
			"unit: K\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r }] }]\n",
			[]wantError{{"unit", `must be "C" or "F", got "K"`}},
		},
		{
			"unit wrong type",
			"unit: 5\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r }] }]\n",
			[]wantError{{"unit", "expected a string, got number 5"}},
		},
		{
			"mqtt section missing",
			"unit: C\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r }] }]\n",
			[]wantError{{"mqtt.broker", "required"}},
		},
		{
			"broker missing",
			"unit: C\nmqtt: { client_id: x }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r }] }]\n",
			[]wantError{{"mqtt.broker", "required"}},
		},
		{
			"unknown top-level key",
			"unit: C\nmqtt: { broker: b }\nfoo: 1\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r }] }]\n",
			[]wantError{{"foo", "unknown key"}},
		},
		{
			"unknown key names parent",
			"unit: C\nmqtt: { broker: b, brokerr: x }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r }] }]\n",
			[]wantError{{"mqtt.brokerr", `unknown key; "mqtt" accepts only`}},
		},
		{
			"unknown key in zone",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, idd: 1, relay: { device: d, switch: 0 }, rooms: [{ id: r }] }]\n",
			[]wantError{{"zones[0].idd", "unknown key"}},
		},
		{
			"unknown key in room",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r, targent: 20 }] }]\n",
			[]wantError{{"zones[0].rooms[0].targent", "unknown key"}},
		},
		{
			"unknown key in sensor",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r, target: 20, sensors: [{ device: s, component: 0, zigeeg: x }] }] }]\n",
			[]wantError{{"zones[0].rooms[0].sensors[0].zigeeg", "unknown key"}},
		},
		{
			"unknown key in schedule entry",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r, schedule: [{ from: \"06:30\", target: 20, day: [mon] }] }] }]\n",
			[]wantError{{"zones[0].rooms[0].schedule[0].day", "unknown key"}},
		},
		{
			"duplicate key",
			"unit: C\nunit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r }] }]\n",
			[]wantError{{"unit", "duplicate key"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, errs := Parse([]byte(tt.src))
			checkErrors(t, errs, tt.wants...)
		})
	}
}

func TestControlRules(t *testing.T) {
	withControl := func(control string) string {
		return "unit: C\nmqtt: { broker: b }\ncontrol:\n" + control + "\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r }] }]\n"
	}
	tests := []struct {
		name    string
		control string
		wants   []wantError
	}{
		{
			"duration without unit",
			"  cycle_interval: 60\n",
			[]wantError{{"control.cycle_interval", `expected a duration like "60s" or "45m", got number 60`}},
		},
		{
			"duration unparseable",
			"  stale_after: abc\n",
			[]wantError{{"control.stale_after", "expected a duration"}},
		},
		{
			"zero duration",
			"  min_switch_interval: 0s\n",
			[]wantError{{"control.min_switch_interval", "must be a positive duration, got 0s"}},
		},
		{
			"negative duration",
			"  startup_grace: -2m\n",
			[]wantError{{"control.startup_grace", "must be a positive duration"}},
		},
		{
			"lease not longer than cycle",
			"  cycle_interval: 60s\n  relay_lease: 30s\n",
			[]wantError{{"control.relay_lease", "must be longer than control.cycle_interval (1m0s), got 30s"}},
		},
		{
			"negative hysteresis",
			"  hysteresis: -1\n",
			[]wantError{{"control.hysteresis", "must be at least 0"}},
		},
		{
			"infinite hysteresis",
			"  hysteresis: .inf\n",
			[]wantError{{"control.hysteresis", "must be a finite number"}},
		},
		{
			"overflowing hysteresis",
			"  hysteresis: 1e999\n",
			[]wantError{{"control.hysteresis", "must be a finite number"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, errs := Parse([]byte(withControl(tt.control)))
			checkErrors(t, errs, tt.wants...)
		})
	}
}

func TestTargetRules(t *testing.T) {
	tests := []struct {
		name  string
		src   string
		wants []wantError
	}{
		{
			"target above range in C",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r, target: 26 }] }]\n",
			[]wantError{{"zones[0].rooms[0].target", "must be between 7 and 25 inclusive (unit C)"}},
		},
		{
			"target below range in C",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r, target: 6.5 }] }]\n",
			[]wantError{{"zones[0].rooms[0].target", "must be between 7 and 25 inclusive (unit C)"}},
		},
		{
			"target outside range in F",
			"unit: F\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r, target: 40 }] }]\n",
			[]wantError{{"zones[0].rooms[0].target", "must be between 45 and 77 inclusive (unit F)"}},
		},
		{
			"C range invalid for F value",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r, target: 68 }] }]\n",
			[]wantError{{"zones[0].rooms[0].target", "must be between 7 and 25 inclusive (unit C)"}},
		},
		{
			"schedule entry target out of range",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r, sensors: [{ zigbee: z }], schedule: [{ from: \"06:30\", target: 30 }] }] }]\n",
			[]wantError{{"zones[0].rooms[0].schedule[0].target", "must be between 7 and 25 inclusive (unit C)"}},
		},
		{
			"target not a number",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r, target: warm }] }]\n",
			[]wantError{{"zones[0].rooms[0].target", `expected a number, got string "warm"`}},
		},
		{
			"target NaN",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r, target: .nan }] }]\n",
			[]wantError{{"zones[0].rooms[0].target", "must be a finite number"}},
		},
		{
			"target and schedule together",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r, target: 20, schedule: [{ from: \"06:30\", target: 20 }], sensors: [{ zigbee: z }] }] }]\n",
			[]wantError{{"zones[0].rooms[0].target", `must not be combined with "schedule"`}},
		},
		{
			"room with sensors and no target or schedule",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r, sensors: [{ zigbee: z }] }] }]\n",
			[]wantError{{"zones[0].rooms[0]", `must set either "target" or "schedule"`}},
		},
		{
			"empty schedule",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r, schedule: [] }] }]\n",
			[]wantError{{"zones[0].rooms[0].schedule", "must have at least one entry"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, errs := Parse([]byte(tt.src))
			checkErrors(t, errs, tt.wants...)
		})
	}
}

func TestScheduleRules(t *testing.T) {
	withSchedule := func(entries string) string {
		return "unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r, sensors: [{ zigbee: z }], schedule: [" + entries + "] }] }]\n"
	}
	tests := []struct {
		name    string
		entries string
		wants   []wantError
	}{
		{
			"entry missing from",
			"{ target: 20 }",
			[]wantError{{"zones[0].rooms[0].schedule[0].from", "required"}},
		},
		{
			"entry missing target",
			"{ from: \"06:30\" }",
			[]wantError{{"zones[0].rooms[0].schedule[0].target", "required"}},
		},
		{
			"from hour out of range",
			"{ from: \"24:00\", target: 20 }",
			[]wantError{{"zones[0].rooms[0].schedule[0].from", `must be "HH:MM" 24-hour local time`}},
		},
		{
			"from minute out of range",
			"{ from: \"06:60\", target: 20 }",
			[]wantError{{"zones[0].rooms[0].schedule[0].from", `must be "HH:MM" 24-hour local time`}},
		},
		{
			"from not zero-padded",
			"{ from: \"6:30\", target: 20 }",
			[]wantError{{"zones[0].rooms[0].schedule[0].from", `must be "HH:MM" 24-hour local time`}},
		},
		{
			"from not a time",
			"{ from: \"morning\", target: 20 }",
			[]wantError{{"zones[0].rooms[0].schedule[0].from", `must be "HH:MM" 24-hour local time`}},
		},
		{
			"unknown day",
			"{ from: \"06:30\", target: 20, days: [mon, monday] }",
			[]wantError{{"zones[0].rooms[0].schedule[0].days[1]", `unknown day "monday"`}},
		},
		{
			"repeated day",
			"{ from: \"06:30\", target: 20, days: [mon, mon] }",
			[]wantError{{"zones[0].rooms[0].schedule[0].days[1]", `day "mon" is listed twice`}},
		},
		{
			"empty days list",
			"{ from: \"06:30\", target: 20, days: [] }",
			[]wantError{{"zones[0].rooms[0].schedule[0].days", "must list at least one day"}},
		},
		{
			"daily entry overlaps sun entry at same time",
			"{ from: \"22:30\", target: 18 }, { from: \"22:30\", target: 19, days: [sun] }",
			[]wantError{{"zones[0].rooms[0].schedule[1]", "applies at 22:30 on sun, which schedule[0] already covers"}},
		},
		{
			"two entries same day same time",
			"{ from: \"06:30\", target: 20, days: [mon, tue] }, { from: \"06:30\", target: 21, days: [tue, wed] }",
			[]wantError{{"zones[0].rooms[0].schedule[1]", "applies at 06:30 on tue, which schedule[0] already covers"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, errs := Parse([]byte(withSchedule(tt.entries)))
			checkErrors(t, errs, tt.wants...)
		})
	}
}

func TestSensorRules(t *testing.T) {
	withSensor := func(sensor string) string {
		return "unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r, target: 20, sensors: [" + sensor + "] }] }]\n"
	}
	tests := []struct {
		name   string
		sensor string
		wants  []wantError
	}{
		{
			"device and zigbee together",
			"{ device: s, component: 0, zigbee: n }",
			[]wantError{{"zones[0].rooms[0].sensors[0]", `mutually exclusive`}},
		},
		{
			"device and zigbee together even when device is empty",
			"{ device: \"\", component: 0, zigbee: n }",
			[]wantError{{"zones[0].rooms[0].sensors[0]", `mutually exclusive`}},
		},
		{
			"numeric device id is not a string",
			"{ device: 123, component: 0 }",
			[]wantError{{"zones[0].rooms[0].sensors[0].device", "expected a string"}},
		},
		{
			"zigbee sensor cannot have a component",
			"{ zigbee: n, component: 0 }",
			[]wantError{{"zones[0].rooms[0].sensors[0].component", "only valid for a Shelly sensor"}},
		},
		{
			"neither device nor zigbee",
			"{ component: 0 }",
			[]wantError{{"zones[0].rooms[0].sensors[0]", `must identify a Shelly channel (device, component) or a Zigbee sensor (zigbee)`}},
		},
		{
			"component missing",
			"{ device: s }",
			[]wantError{{"zones[0].rooms[0].sensors[0].component", `required when "device" is set`}},
		},
		{
			"component negative",
			"{ device: s, component: -1 }",
			[]wantError{{"zones[0].rooms[0].sensors[0].component", "must be 0 or more, got -1"}},
		},
		{
			"component not an integer",
			"{ device: s, component: 0.5 }",
			[]wantError{{"zones[0].rooms[0].sensors[0].component", "expected an integer, got number 0.5"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, errs := Parse([]byte(withSensor(tt.sensor)))
			checkErrors(t, errs, tt.wants...)
		})
	}
}

func TestHierarchyRules(t *testing.T) {
	tests := []struct {
		name  string
		src   string
		wants []wantError
	}{
		{
			"zones missing",
			"unit: C\nmqtt: { broker: b }\n",
			[]wantError{{"zones", "required, at least one zone"}},
		},
		{
			"zones empty",
			"unit: C\nmqtt: { broker: b }\nzones: []\n",
			[]wantError{{"zones", "required, at least one zone"}},
		},
		{
			"zone relay missing",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, rooms: [{ id: r }] }]\n",
			[]wantError{{"zones[0].relay", "required"}},
		},
		{
			"zone rooms missing",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 } }]\n",
			[]wantError{{"zones[0].rooms", "required, at least one room"}},
		},
		{
			"zone rooms empty",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [] }]\n",
			[]wantError{{"zones[0].rooms", "required, at least one room"}},
		},
		{
			"zone id missing",
			"unit: C\nmqtt: { broker: b }\nzones: [{ relay: { device: d, switch: 0 }, rooms: [{ id: r }] }]\n",
			[]wantError{{"zones[0].id", "required, must be a non-empty string"}},
		},
		{
			"room id missing",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ target: 20 }] }]\n",
			[]wantError{{"zones[0].rooms[0].id", "required, must be a non-empty string"}},
		},
		{
			"duplicate zone id",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r }] }, { id: z, relay: { device: d2, switch: 0 }, rooms: [{ id: r2 }] }]\n",
			[]wantError{{"zones[1].id", `duplicate zone id "z", already used at zones[0].id`}},
		},
		{
			"duplicate room id across zones",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z1, relay: { device: d, switch: 0 }, rooms: [{ id: r }] }, { id: z2, relay: { device: d2, switch: 0 }, rooms: [{ id: r }] }]\n",
			[]wantError{{"zones[1].rooms[0].id", `duplicate room id "r", already used at zones[0].rooms[0].id`}},
		},
		{
			"relay device missing",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { switch: 0 }, rooms: [{ id: r }] }]\n",
			[]wantError{{"zones[0].relay.device", "required"}},
		},
		{
			"relay switch missing",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d }, rooms: [{ id: r }] }]\n",
			[]wantError{{"zones[0].relay.switch", "required"}},
		},
		{
			"relay switch negative",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: -1 }, rooms: [{ id: r }] }]\n",
			[]wantError{{"zones[0].relay.switch", "must be 0 or more, got -1"}},
		},
		{
			"relay switch not an integer",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: one }, rooms: [{ id: r }] }]\n",
			[]wantError{{"zones[0].relay.switch", "expected an integer"}},
		},
		{
			"two zones share a relay channel",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z1, relay: { device: d, switch: 0 }, rooms: [{ id: r }] }, { id: z2, relay: { device: d, switch: 0 }, rooms: [{ id: r2 }] }]\n",
			[]wantError{{"zones[1].relay", `relay "d" switch 0 is already used by zones[0].relay`}},
		},
		{
			"sensor listed under two rooms",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r1, target: 20, sensors: [{ device: s, component: 0 }] }, { id: r2, target: 20, sensors: [{ device: s, component: 0 }] }] }]\n",
			[]wantError{{"zones[0].rooms[1].sensors[0]", `sensor device "s" component 0 is already listed at zones[0].rooms[0].sensors[0]`}},
		},
		{
			"zigbee sensor listed under two rooms",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r1, target: 20, sensors: [{ zigbee: n }] }, { id: r2, target: 20, sensors: [{ zigbee: n }] }] }]\n",
			[]wantError{{"zones[0].rooms[1].sensors[0]", `sensor zigbee "n" is already listed at zones[0].rooms[0].sensors[0]`}},
		},
		{
			"same zigbee name as shelly device is fine",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r1, target: 20, sensors: [{ zigbee: s }] }, { id: r2, target: 20, sensors: [{ device: s, component: 0 }] }] }]\n",
			nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, errs := Parse([]byte(tt.src))
			checkErrors(t, errs, tt.wants...)
		})
	}
}

func TestRootStructureErrors(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want string // substring of the single expected error
	}{
		{
			"top level is a sequence",
			"- 1\n- 2\n",
			"must be a YAML mapping",
		},
		{
			"top level is a scalar",
			"hello\n",
			"must be a YAML mapping",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, errs := Parse([]byte(tt.src))
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), tt.want) {
				t.Errorf("errors = %v, want one containing %q", errs, tt.want)
			}
		})
	}
}

// TestSectionStructureErrors checks that wrong shapes inside the file are
// named with their key path. Value rules may add further errors on top of a
// structural failure, so only the structural error is asserted here.
func TestSectionStructureErrors(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want string // substring of the expected error
	}{
		{
			"zones is a mapping",
			"unit: C\nmqtt: { broker: b }\nzones:\n  a: 1\n",
			"zones: expected a sequence, got a mapping",
		},
		{
			"zone is a scalar",
			"unit: C\nmqtt: { broker: b }\nzones: [x]\n",
			"zones[0]: expected a mapping, got string \"x\"",
		},
		{
			"relay is a string",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: d, rooms: [{ id: r }] }]\n",
			"zones[0].relay: expected a mapping, got string \"d\"",
		},
		{
			"rooms is a mapping",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: { a: 1 } }]\n",
			"zones[0].rooms: expected a sequence, got a mapping",
		},
		{
			"schedule is a mapping",
			"unit: C\nmqtt: { broker: b }\nzones: [{ id: z, relay: { device: d, switch: 0 }, rooms: [{ id: r, schedule: { a: 1 } }] }]\n",
			"zones[0].rooms[0].schedule: expected a sequence, got a mapping",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, errs := Parse([]byte(tt.src))
			found := false
			for _, err := range errs {
				if strings.Contains(err.Error(), tt.want) {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("errors = %v, want one containing %q", errs, tt.want)
			}
		})
	}
}

func TestSyntaxErrors(t *testing.T) {
	t.Run("with line number", func(t *testing.T) {
		_, errs := Parse([]byte("unit: C\n  bad: [\n"))
		if len(errs) != 1 {
			t.Fatalf("got %v, want exactly one error", errs)
		}
		msg := errs[0].Error()
		if !strings.Contains(msg, "line 2") {
			t.Errorf("syntax error must name the line: %q", msg)
		}
		if strings.Contains(msg, "yaml:") {
			t.Errorf("syntax error must not carry the yaml: prefix: %q", msg)
		}
	})
	t.Run("without line number", func(t *testing.T) {
		_, errs := Parse([]byte("\ttabbed: 1\n"))
		if len(errs) != 1 {
			t.Fatalf("got %v, want exactly one error", errs)
		}
		msg := errs[0].Error()
		if !strings.Contains(msg, "found character that cannot start any token") {
			t.Errorf("unexpected syntax error: %q", msg)
		}
		if strings.Contains(msg, "line ") {
			t.Errorf("must not invent a line number: %q", msg)
		}
	})
}

func TestMalformedSecondDocumentIsRejected(t *testing.T) {
	_, errs := Parse([]byte("unit: C\n---\n  bad: [\n"))
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "line 3") {
		t.Fatalf("malformed second document errors = %v, want its line-3 syntax error", errs)
	}
}

func TestExplicitNullIsNotAnOmittedValue(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"duration", "unit: C\nmqtt: {broker: b}\ncontrol: {cycle_interval: null}\nzones: [{id: z, relay: {device: d, switch: 0}, rooms: [{id: r}]}]\n", "control.cycle_interval: expected a duration"},
		{"hysteresis", "unit: C\nmqtt: {broker: b}\ncontrol: {hysteresis: null}\nzones: [{id: z, relay: {device: d, switch: 0}, rooms: [{id: r}]}]\n", "control.hysteresis: expected a number"},
		{"days", "unit: C\nmqtt: {broker: b}\nzones: [{id: z, relay: {device: d, switch: 0}, rooms: [{id: r, schedule: [{from: \"06:30\", target: 20, days: null}]}]}]\n", "days: expected a sequence"},
		{"client id", "unit: C\nmqtt: {broker: b, client_id: null}\nzones: [{id: z, relay: {device: d, switch: 0}, rooms: [{id: r}]}]\n", "mqtt.client_id: expected a string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, errs := Parse([]byte(tc.src))
			found := false
			for _, err := range errs {
				found = found || strings.Contains(err.Error(), tc.want)
			}
			if !found {
				t.Fatalf("errors = %v, want one containing %q", errs, tc.want)
			}
		})
	}
}

func TestEmptyDocument(t *testing.T) {
	for _, src := range []string{"", "# just a comment\n"} {
		_, errs := Parse([]byte(src))
		checkErrors(t, errs,
			wantError{"unit", "required"},
			wantError{"mqtt.broker", "required"},
			wantError{"zones", "required"},
		)
	}
}

func TestMultipleErrorsReported(t *testing.T) {
	src := "unit: K\nmqtt: { brokerr: b }\nzones: [{ idd: z, relay: { device: d, switch: 0 }, rooms: [{ id: r, targent: 1, sensors: [{ zigbee: z }] }] }]\n"
	_, errs := Parse([]byte(src))
	checkErrors(t, errs,
		wantError{"unit", `must be "C" or "F"`},
		wantError{"mqtt.brokerr", "unknown key"},
		wantError{"mqtt.broker", "required"},
		wantError{"zones[0].idd", "unknown key"},
		wantError{"zones[0].rooms[0].targent", "unknown key"},
		wantError{"zones[0].id", "required"},
		wantError{"zones[0].rooms[0]", `must set either "target" or "schedule"`},
	)
}

func TestPasswordNeverInDiagnostics(t *testing.T) {
	src := "unit: K\nmqtt: { broker: b, password: s3cret, pasword: x }\n"
	_, errs := Parse([]byte(src))
	if len(errs) == 0 {
		t.Fatal("expected errors")
	}
	for _, err := range errs {
		if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("diagnostic discloses the password: %q", err.Error())
		}
	}
}

func TestValidateStandalone(t *testing.T) {
	t.Run("hand-built config violations", func(t *testing.T) {
		bad := Config{
			Unit: "K",
			Control: ControlConfig{
				CycleInterval: time.Minute,
				RelayLease:    30 * time.Second,
				Hysteresis:    -1,
			},
		}
		errs := Validate(bad)
		checkErrors(t, errs,
			wantError{"unit", `must be "C" or "F"`},
			wantError{"mqtt.broker", "required"},
			wantError{"control.hysteresis", "must be at least 0"},
			wantError{"control.stale_after", "must be a positive duration"},
			wantError{"control.min_switch_interval", "must be a positive duration"},
			wantError{"control.relay_lease", "must be longer than control.cycle_interval"},
			wantError{"control.startup_grace", "must be a positive duration"},
			wantError{"control.confirm_timeout", "must be a positive duration"},
			wantError{"zones", "required, at least one zone"},
		)
	})
	t.Run("valid config has no errors", func(t *testing.T) {
		c := parseOK(t, validYAML)
		if errs := Validate(c); len(errs) != 0 {
			t.Errorf("valid config failed validation:\n%s", formatErrs(errs))
		}
	})
	t.Run("NaN hysteresis rejected", func(t *testing.T) {
		c := parseOK(t, validYAML)
		c.Control.Hysteresis = math.NaN()
		errs := Validate(c)
		checkErrors(t, errs, wantError{"control.hysteresis", "must be a finite number"})
	})
	t.Run("non-finite standalone target rejected", func(t *testing.T) {
		c := parseOK(t, validYAML)
		target := math.Inf(1)
		c.Zones[0].Rooms[0].Target = &target
		checkErrors(t, Validate(c), wantError{"zones[0].rooms[0].target", "must be a finite number"})
	})
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "heatctl.yaml")
	if err := os.WriteFile(path, []byte(validYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	c, errs := Load(path)
	if len(errs) != 0 {
		t.Fatalf("unexpected errors:\n%s", formatErrs(errs))
	}
	if c.Unit != C {
		t.Errorf("unit = %q, want C", c.Unit)
	}

	t.Run("missing file", func(t *testing.T) {
		missing := filepath.Join(dir, "nope.yaml")
		_, errs := Load(missing)
		if len(errs) != 1 {
			t.Fatalf("got %v, want one error", errs)
		}
		var loadErr *LoadError
		if !errors.As(errs[0], &loadErr) {
			t.Fatalf("error %v is not a *LoadError", errs[0])
		}
		if loadErr.Path != missing {
			t.Errorf("Path = %q, want %q", loadErr.Path, missing)
		}
		if loadErr.Error() != missing+": no such file or directory" {
			t.Errorf("message = %q", loadErr.Error())
		}
		if errors.Unwrap(loadErr) == nil {
			t.Error("LoadError must unwrap to the read error")
		}
	})

	t.Run("directory instead of file", func(t *testing.T) {
		_, errs := Load(dir)
		if len(errs) != 1 {
			t.Fatalf("got %v, want one error", errs)
		}
		var loadErr *LoadError
		if !errors.As(errs[0], &loadErr) {
			t.Fatalf("error %v is not a *LoadError", errs[0])
		}
		if loadErr.Error() != dir+": is a directory" {
			t.Errorf("message = %q", loadErr.Error())
		}
	})
}

func TestFromC(t *testing.T) {
	if got := C.FromC(20.4); got != 20.4 {
		t.Errorf("C.FromC(20.4) = %v, want 20.4", got)
	}
	for _, tc := range []struct{ c, want float64 }{{20, 68}, {0, 32}, {-40, -40}, {25, 77}} {
		if got := F.FromC(tc.c); got != tc.want {
			t.Errorf("F.FromC(%v) = %v, want %v", tc.c, got, tc.want)
		}
	}
}
