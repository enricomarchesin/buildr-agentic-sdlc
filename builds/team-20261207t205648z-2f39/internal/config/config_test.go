package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// valid is the configuration of SPEC section 4. It must pass (F1.AC1).
const valid = `unit: C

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

// minimal carries only the required keys, so that the defaults show.
const minimal = `unit: C
mqtt:
  broker: tcp://192.168.1.10:1883
zones:
  - id: ground
    relay: { device: shellyplus1, switch: 0 }
    rooms:
      - id: living
        target: 20
`

// A room with sensors but no target and no schedule.
const roomWithoutTarget = `unit: C
mqtt: { broker: tcp://192.168.1.10:1883 }
zones:
  - id: ground
    relay: { device: shellyplus1, switch: 0 }
    rooms:
      - id: living
        sensors:
          - { device: shellyhtg3, component: 0 }
`

// The same room, with an empty schedule.
const emptySchedule = `unit: C
mqtt: { broker: tcp://192.168.1.10:1883 }
zones:
  - id: ground
    relay: { device: shellyplus1, switch: 0 }
    rooms:
      - id: living
        schedule: []
        sensors:
          - { device: shellyhtg3, component: 0 }
`

// A configuration without the zones section.
const noZones = `unit: C
mqtt: { broker: tcp://192.168.1.10:1883 }
`

// changed returns valid with one replacement, so that every rule can be broken
// on its own.
func changed(t *testing.T, old, new string) string {
	t.Helper()
	if !strings.Contains(valid, old) {
		t.Fatalf("the valid configuration does not contain %q", old)
	}
	return strings.Replace(valid, old, new, 1)
}

// TestValidConfigurationPasses is F1.AC1.
func TestValidConfigurationPasses(t *testing.T) {
	cfg, err := Parse([]byte(valid))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Unit != Celsius {
		t.Errorf("Unit = %q, want C", cfg.Unit)
	}
	if cfg.MQTT.Broker != "tcp://192.168.1.10:1883" || cfg.MQTT.ClientID != "heatctl" ||
		cfg.MQTT.Username != "" || cfg.MQTT.Password != "" || cfg.MQTT.Zigbee2MQTTTopic != "zigbee2mqtt" {
		t.Errorf("MQTT = %+v", cfg.MQTT)
	}
	want := Control{
		CycleInterval:     60 * time.Second,
		StaleAfter:        45 * time.Minute,
		MinSwitchInterval: 5 * time.Minute,
		RelayLease:        15 * time.Minute,
		StartupGrace:      2 * time.Minute,
		ConfirmTimeout:    30 * time.Second,
		Hysteresis:        0.5,
	}
	if cfg.Control != want {
		t.Errorf("Control = %+v, want %+v", cfg.Control, want)
	}
	if len(cfg.Zones) != 2 {
		t.Fatalf("got %d zones, want 2", len(cfg.Zones))
	}
	ground := cfg.Zones[0]
	if ground.ID != "ground" || ground.Relay.Device != "shellyplus1-a8032ab1c2d3" || ground.Relay.Switch != 0 {
		t.Errorf("zone 0 = %+v", ground)
	}
	living := ground.Rooms[0]
	if living.ID != "living" || living.Target != nil || len(living.Schedule) != 3 {
		t.Fatalf("room living = %+v", living)
	}
	if living.Schedule[0].From != 6*60+30 || living.Schedule[0].Target != 21.0 {
		t.Errorf("schedule entry 0 = %+v", living.Schedule[0])
	}
	if len(living.Schedule[0].Days) != 5 || living.Schedule[0].Days[0] != time.Monday ||
		living.Schedule[0].Days[4] != time.Friday {
		t.Errorf("schedule entry 0 days = %v", living.Schedule[0].Days)
	}
	if len(living.Schedule[2].Days) != 0 {
		t.Errorf("schedule entry 2 days = %v, want none (every day)", living.Schedule[2].Days)
	}
	if len(living.Sensors) != 2 || living.Sensors[0].ID() != "shelly:shellyhtg3-84fce63a1b2c:0" ||
		living.Sensors[1].ID() != "zigbee:living-display" {
		t.Errorf("living sensors = %+v", living.Sensors)
	}
	hallway := ground.Rooms[1]
	if len(hallway.Sensors) != 0 || hallway.Target != nil || len(hallway.Schedule) != 0 {
		t.Errorf("room hallway = %+v, want no sensors, no target", hallway)
	}
	bedroom := cfg.Zones[1].Rooms[0]
	if bedroom.Target == nil || *bedroom.Target != 19.0 {
		t.Errorf("bedroom target = %v, want 19.0", bedroom.Target)
	}
}

// TestDefaults checks the defaults of SPEC section 4, in both units.
func TestDefaults(t *testing.T) {
	cfg, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.MQTT.ClientID != "heatctl" || cfg.MQTT.Zigbee2MQTTTopic != "zigbee2mqtt" {
		t.Errorf("MQTT = %+v, want the default client id and zigbee topic", cfg.MQTT)
	}
	want := Control{
		CycleInterval:     time.Minute,
		StaleAfter:        45 * time.Minute,
		MinSwitchInterval: 5 * time.Minute,
		RelayLease:        15 * time.Minute,
		StartupGrace:      2 * time.Minute,
		ConfirmTimeout:    30 * time.Second,
		Hysteresis:        0.5,
	}
	if cfg.Control != want {
		t.Errorf("Control = %+v, want %+v", cfg.Control, want)
	}
	if cfg.Zones[0].Rooms[0].Target == nil || *cfg.Zones[0].Rooms[0].Target != 20.0 {
		t.Errorf("target 20 = %v, want 20.0", cfg.Zones[0].Rooms[0].Target)
	}

	f := strings.Replace(minimal, "unit: C", "unit: F", 1)
	f = strings.Replace(f, "target: 20", "target: 68", 1)
	cfg, err = Parse([]byte(f))
	if err != nil {
		t.Fatalf("Parse with unit F: %v", err)
	}
	if cfg.Control.Hysteresis != 1.0 {
		t.Errorf("hysteresis = %v with unit F, want 1.0", cfg.Control.Hysteresis)
	}
}

// TestBrokenRulesNameTheOffendingKey is F1.AC2: every rule of SPEC section 4
// broken on its own is an error that names the key at fault.
func TestBrokenRulesNameTheOffendingKey(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		key  string
	}{
		{"unit missing", strings.Replace(valid, "unit: C", "", 1), "unit"},
		{"unit unknown", strings.Replace(valid, "unit: C", "unit: K", 1), "unit"},
		{"unit is a mapping", strings.Replace(valid, "unit: C", "unit:\n  scale: 1", 1), "unit"},
		{"broker missing", strings.Replace(valid, "  broker: tcp://192.168.1.10:1883\n", "", 1), "mqtt.broker"},
		{"broker empty", strings.Replace(valid, "broker: tcp://192.168.1.10:1883", `broker: ""`, 1), "mqtt.broker"},
		{"hysteresis negative", strings.Replace(valid, "hysteresis: 0.5", "hysteresis: -0.1", 1), "control.hysteresis"},
		{"hysteresis not a number", strings.Replace(valid, "hysteresis: 0.5", "hysteresis: wide", 1), "control.hysteresis"},
		{"cycle interval zero", strings.Replace(valid, "cycle_interval: 60s", "cycle_interval: 0s", 1), "control.cycle_interval"},
		{"stale after not a duration", strings.Replace(valid, "stale_after: 45m", "stale_after: 45", 1), "control.stale_after"},
		{"relay lease not longer than the cycle interval", strings.Replace(valid, "relay_lease: 15m", "relay_lease: 30s", 1), "control.relay_lease"},
		{"relay lease not longer than the default cycle interval", strings.Replace(strings.Replace(valid, "relay_lease: 15m", "relay_lease: 30s", 1), "  cycle_interval: 60s\n", "", 1), "control.relay_lease"},
		{"confirm timeout negative", strings.Replace(valid, "confirm_timeout: 30s", "confirm_timeout: -30s", 1), "control.confirm_timeout"},
		{"zone id missing", strings.Replace(valid, "  - id: ground", "  -", 1), "zones[0].id"},
		{"zone id repeated", strings.Replace(valid, "  - id: upstairs", "  - id: ground", 1), "zones[1].id"},
		{"zone relay missing", strings.Replace(valid, "    relay:\n      device: shellyplus1-a8032ab1c2d3\n      switch: 0\n", "", 1), "zones[0].relay.device"},
		{"relay device empty", strings.Replace(valid, "device: shellyplus1-a8032ab1c2d3", `device: ""`, 1), "zones[0].relay.device"},
		{"relay switch missing", strings.Replace(valid, "      switch: 0\n", "", 1), "zones[0].relay.switch"},
		{"relay switch negative", strings.Replace(valid, "      switch: 0", "      switch: -1", 1), "zones[0].relay.switch"},
		{"relay switch not an integer", strings.Replace(valid, "      switch: 0", "      switch: zero", 1), "zones[0].relay.switch"},
		{"relay shared by two zones", strings.Replace(valid, "      device: shellypro4pm-f008d1d8b8b8\n      switch: 2", "      device: shellyplus1-a8032ab1c2d3\n      switch: 0", 1), "zones[1].relay.device"},
		{"rooms missing", strings.Replace(valid, "    rooms:\n      - id: living", "    rooms_missing:\n      - id: living", 1), "zones[0].rooms"},
		{"rooms empty", `unit: C
mqtt: { broker: tcp://192.168.1.10:1883 }
zones:
  - id: ground
    relay: { device: shellyplus1, switch: 0 }
    rooms: []
`, "zones[0].rooms"},
		{"room id missing", strings.Replace(valid, "      - id: living", "      -", 1), "zones[0].rooms[0].id"},
		{"room id repeated across zones", strings.Replace(valid, "      - id: bedroom", "      - id: hallway", 1), "zones[1].rooms[0].id"},
		{"sensor listed under two rooms", strings.Replace(valid, "        sensors:\n          - { zigbee: bedroom-display }", "        sensors:\n          - { zigbee: bedroom-display }\n          - { zigbee: living-display }", 1), "zones[1].rooms[0].sensors[1]"},
		{"sensor has both kinds", strings.Replace(valid, "{ device: shellyhtg3-84fce63a1b2c, component: 0 }", "{ device: shellyhtg3-84fce63a1b2c, component: 0, zigbee: living-display }", 1), "zones[0].rooms[0].sensors[0].zigbee"},
		{"sensor has neither kind", strings.Replace(valid, "{ device: shellyhtg3-84fce63a1b2c, component: 0 }", "{ room: living }", 1), "zones[0].rooms[0].sensors[0]"},
		{"sensor component missing", strings.Replace(valid, "{ device: shellyhtg3-84fce63a1b2c, component: 0 }", "{ device: shellyhtg3-84fce63a1b2c }", 1), "zones[0].rooms[0].sensors[0].component"},
		{"sensor component negative", strings.Replace(valid, "{ device: shellyhtg3-84fce63a1b2c, component: 0 }", "{ device: shellyhtg3-84fce63a1b2c, component: -1 }", 1), "zones[0].rooms[0].sensors[0].component"},
		{"zigbee name empty", strings.Replace(valid, "{ zigbee: living-display }", `{ zigbee: "" }`, 1), "zones[0].rooms[0].sensors[1].zigbee"},
		{"room with sensors has both target and schedule", strings.Replace(valid, "      - id: living\n        schedule:", "      - id: living\n        target: 21.0\n        schedule:", 1), "zones[0].rooms[0].target"},
		{"room with sensors has neither", roomWithoutTarget, "zones[0].rooms[0]"},
		{"target above the range of C", strings.Replace(valid, "target: 19.0", "target: 26.0", 1), "zones[1].rooms[0].target"},
		{"target below the range of C", strings.Replace(valid, "target: 19.0", "target: 6.5", 1), "zones[1].rooms[0].target"},
		{"target not a number", strings.Replace(valid, "target: 19.0", "target: warm", 1), "zones[1].rooms[0].target"},
		{"schedule entry without from", strings.Replace(valid, `{ from: "22:30", target: 18.0 }`, "{ target: 18.0 }", 1), "zones[0].rooms[0].schedule[2].from"},
		{"schedule entry without target", strings.Replace(valid, `{ from: "22:30", target: 18.0 }`, `{ from: "22:30" }`, 1), "zones[0].rooms[0].schedule[2].target"},
		{"from is not a time", strings.Replace(valid, `{ from: "22:30", target: 18.0 }`, `{ from: "25:70", target: 18.0 }`, 1), "zones[0].rooms[0].schedule[2].from"},
		{"schedule without entries", emptySchedule, "zones[0].rooms[0].schedule"},
		{"day name unknown", strings.Replace(valid, "[mon, tue, wed, thu, fri]", "[mon, mond]", 1), "zones[0].rooms[0].schedule[0].days[1]"},
		{"day listed twice", strings.Replace(valid, "[mon, tue, wed, thu, fri]", "[mon, mon]", 1), "zones[0].rooms[0].schedule[0].days[1]"},
		{"days empty", strings.Replace(valid, "[mon, tue, wed, thu, fri]", "[]", 1), "zones[0].rooms[0].schedule[0].days"},
		{"two entries at the same time on the same day", strings.Replace(valid, `          - { from: "22:30", target: 18.0 }
`, "          - { from: \"22:30\", target: 18.0 }\n          - { from: \"22:30\", target: 19.0, days: [sun] }\n", 1), "zones[0].rooms[0].schedule[3].from"},
		{"zones missing", noZones, "zones"},
		{"zones empty", strings.Replace(valid, valid[strings.Index(valid, "zones:"):], "zones: []\n", 1), "zones"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Parse([]byte(tc.yaml))
			if cfg != nil {
				t.Errorf("Parse returned a configuration for an invalid file")
			}
			if !namesKey(err, tc.key) {
				t.Errorf("errors do not name %q:\n%v", tc.key, err)
			}
		})
	}
}

// TestUnknownKeysAreErrors is F1.AC3, at every level of the file.
func TestUnknownKeysAreErrors(t *testing.T) {
	cases := []struct{ name, old, added, key string }{
		{"top level", "unit: C", "unit: C\nextra: 1", "extra"},
		{"mqtt", "  broker:", "  clientid: heatctl\n  broker:", "mqtt.clientid"},
		{"control", "  hysteresis:", "  cycle: 60s\n  hysteresis:", "control.cycle"},
		{"zone", "    relay:", "    name: ground\n    relay:", "zones[0].name"},
		{"room", "      - id: living", "      - id: living\n        name: living", "zones[0].rooms[0].name"},
		{"sensor", "{ device: shellyhtg3-84fce63a1b2c, component: 0 }", "{ device: shellyhtg3-84fce63a1b2c, component: 0, room: living }", "zones[0].rooms[0].sensors[0].room"},
		{"schedule entry", `{ from: "22:30", target: 18.0 }`, `{ from: "22:30", target: 18.0, at: "22:30" }`, "zones[0].rooms[0].schedule[2].at"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Parse([]byte(changed(t, tc.old, tc.added)))
			if cfg != nil {
				t.Errorf("Parse returned a configuration for an invalid file")
			}
			if !namesKey(err, tc.key) {
				t.Errorf("errors do not name %q:\n%v", tc.key, err)
			}
		})
	}
}

func TestEveryErrorIsReported(t *testing.T) {
	yaml := changed(t, "hysteresis: 0.5", "hysteresis: -1")
	yaml = strings.Replace(yaml, "target: 19.0", "target: 26.0", 1)
	_, err := Parse([]byte(yaml))
	if !namesKey(err, "control.hysteresis") || !namesKey(err, "zones[1].rooms[0].target") {
		t.Errorf("want both keys named, got:\n%v", err)
	}
}

func TestUnparsableFiles(t *testing.T) {
	cases := map[string]string{
		"syntax error":  "unit: C\n\tbad indent: [\n",
		"empty file":    "",
		"null file":     "~\n",
		"a list":        "- one\n- two\n",
		"two documents": "unit: C\nmqtt: { broker: b }\n---\nunit: F\n",
	}
	for name, yaml := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(yaml)); err == nil {
				t.Error("Parse accepted the file, want an error")
			}
		})
	}
}

func TestDuplicateKeyIsAnError(t *testing.T) {
	yaml := "unit: C\nunit: F\n" + minimal[strings.Index(minimal, "mqtt"):]
	if _, err := Parse([]byte(yaml)); !namesKey(err, "unit") {
		t.Errorf("errors do not name \"unit\":\n%v", err)
	}
}

func TestTargetBoundaries(t *testing.T) {
	to := func(unit, target string) string {
		yaml := strings.Replace(minimal, "unit: C", "unit: "+unit, 1)
		return strings.Replace(yaml, "target: 20", "target: "+target, 1)
	}
	cases := []struct {
		yaml string
		ok   bool
	}{
		{to("C", "7"), true},
		{to("C", "25.0"), true},
		{to("C", "6.9"), false},
		{to("C", "25.1"), false},
		{to("F", "45"), true},
		{to("F", "77.0"), true},
		{to("F", "44.9"), false},
		{to("F", "77.1"), false},
		{to("F", "20"), false}, // 20 is only a valid Celsius target
		// 19 and 19.0 are the same temperature.
		{strings.Replace(minimal, "target: 20", "target: 19", 1), true},
	}
	for _, tc := range cases {
		_, err := Parse([]byte(tc.yaml))
		if tc.ok && err != nil {
			t.Errorf("%q was rejected: %v", excerpt(tc.yaml), err)
		}
		if !tc.ok && err == nil {
			t.Errorf("%q was accepted, want an error", excerpt(tc.yaml))
		}
	}
}

func TestSensorsMayBeOmittedOrEmpty(t *testing.T) {
	empty := strings.Replace(valid, `        sensors:
          - { device: shellyhtg3-84fce63a1b2c, component: 0 }
          - { zigbee: living-display }
`, `        sensors: []
`, 1)
	cfg, err := Parse([]byte(empty))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if sensors := cfg.Zones[0].Rooms[0].Sensors; len(sensors) != 0 {
		t.Errorf("living sensors = %+v, want none", sensors)
	}
	// The hallway has no sensors key at all and no target.
	if hallway := cfg.Zones[0].Rooms[1]; len(hallway.Sensors) != 0 || hallway.Target != nil {
		t.Errorf("hallway = %+v, want no sensors and no target", hallway)
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Errorf("Load: %v", err)
	}
	if _, err := Load(filepath.Join(dir, "missing.yaml")); err == nil {
		t.Error("Load of a missing file returned no error")
	}
	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(bad, []byte("unit: K\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(bad); !namesKey(err, "unit") {
		t.Errorf("Load errors do not name \"unit\":\n%v", err)
	}
}

func TestSensorID(t *testing.T) {
	cases := []struct {
		sensor Sensor
		want   string
	}{
		{Sensor{Device: "shellyhtg3", Component: 0}, "shelly:shellyhtg3:0"},
		{Sensor{Device: "shellyhtg3", Component: 12}, "shelly:shellyhtg3:12"},
		{Sensor{Zigbee: "living-display"}, "zigbee:living-display"},
	}
	for _, tc := range cases {
		if got := tc.sensor.ID(); got != tc.want {
			t.Errorf("ID() = %q, want %q", got, tc.want)
		}
	}
}

func TestErrorsError(t *testing.T) {
	errs := Errors{
		{Key: "unit", Msg: "is required"},
		{Key: "control.hysteresis", Msg: "must be at least 0"},
		{Msg: "the file is empty"},
	}
	want := "unit: is required\ncontrol.hysteresis: must be at least 0\nthe file is empty"
	if got := errs.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

// excerpt returns the part of a configuration that a failure message should
// point at.
func excerpt(yaml string) string {
	if i := strings.Index(yaml, "target:"); i >= 0 {
		return strings.Replace(yaml[i:i+20], "\n", " ", -1)
	}
	return yaml
}

// namesKey reports whether err holds an error for the given key.
func namesKey(err error, key string) bool {
	errs, ok := err.(Errors)
	if !ok {
		return false
	}
	for _, fe := range errs {
		if fe.Key == key {
			return true
		}
	}
	return false
}
