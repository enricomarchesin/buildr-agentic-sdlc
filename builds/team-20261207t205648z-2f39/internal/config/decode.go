package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// parser decodes one configuration file and collects every problem it finds.
type parser struct {
	errs []FieldError
}

func (p *parser) errorf(key, format string, args ...any) {
	p.errs = append(p.errs, FieldError{Key: key, Msg: fmt.Sprintf(format, args...)})
}

// parse decodes the whole file. The returned Config is only meaningful when no
// error was recorded.
func (p *parser) parse(data []byte) *Config {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			p.errorf("", "configuration file is empty")
		} else {
			p.errorf("", "cannot parse YAML: %v", err)
		}
		return &Config{}
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		p.errorf("", "the file holds more than one YAML document")
		return &Config{}
	}
	root := &yaml.Node{}
	if doc.Kind != 0 && len(doc.Content) > 0 {
		root = deref(doc.Content[0])
	}
	if root.Kind == 0 || (root.Kind == yaml.ScalarNode && root.Tag == "!!null") {
		p.errorf("", "configuration file is empty")
		return &Config{}
	}

	if root.Kind != yaml.MappingNode {
		p.errorf("", "must be a mapping of unit, mqtt, control and zones")
		return &Config{}
	}
	kids := p.mapping(root, "", topKeys...)
	unit := p.parseUnit(kids)
	cfg := &Config{
		Unit:    unit,
		MQTT:    p.parseMQTT(kids),
		Control: p.parseControl(kids, unit),
		Zones:   p.parseZones(kids, unit),
	}
	p.checkHouse(cfg)
	return cfg
}

// The keys every level of the file may hold. SPEC section 4 fixes the shape.
var (
	topKeys     = []string{"unit", "mqtt", "control", "zones"}
	mqttKeys    = []string{"broker", "client_id", "username", "password", "zigbee2mqtt_topic"}
	controlKeys = []string{"cycle_interval", "hysteresis", "stale_after", "min_switch_interval", "relay_lease", "startup_grace", "confirm_timeout"}
	zoneKeys    = []string{"id", "relay", "rooms"}
	relayKeys   = []string{"device", "switch"}
	roomKeys    = []string{"id", "target", "schedule", "sensors"}
	entryKeys   = []string{"from", "target", "days"}
	sensorKeys  = []string{"device", "component", "zigbee"}
)

// weekdayNames are the day names the configuration uses, Monday first.
var weekdayNames = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

var weekdays = map[string]time.Weekday{
	"mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday, "thu": time.Thursday,
	"fri": time.Friday, "sat": time.Saturday, "sun": time.Sunday,
}

func (p *parser) parseUnit(kids map[string]*yaml.Node) Unit {
	s, ok := p.scalar(kids["unit"], "unit")
	if !ok {
		p.errorf("unit", "is required")
		return Celsius
	}
	switch Unit(s) {
	case Celsius, Fahrenheit:
		return Unit(s)
	}
	p.errorf("unit", "must be C or F, got %q", s)
	return Celsius
}

func (p *parser) parseMQTT(kids map[string]*yaml.Node) MQTT {
	const path = "mqtt"
	m := MQTT{ClientID: defaultClientID, Zigbee2MQTTTopic: defaultZigbee2MQTTTopic}
	inner := p.mapping(kids[path], path, mqttKeys...)
	m.Broker = p.requiredString(inner, "broker", path)
	if s := p.stringValue(inner["client_id"], join(path, "client_id")); s != "" {
		m.ClientID = s
	}
	m.Username = p.stringValue(inner["username"], join(path, "username"))
	m.Password = p.stringValue(inner["password"], join(path, "password"))
	if s := p.stringValue(inner["zigbee2mqtt_topic"], join(path, "zigbee2mqtt_topic")); s != "" {
		m.Zigbee2MQTTTopic = s
	}
	return m
}

func (p *parser) parseControl(kids map[string]*yaml.Node, unit Unit) Control {
	const path = "control"
	c := defaultControl(unit)
	inner := p.mapping(kids[path], path, controlKeys...)

	durations := []struct {
		key string
		dst *time.Duration
	}{
		{"cycle_interval", &c.CycleInterval},
		{"stale_after", &c.StaleAfter},
		{"min_switch_interval", &c.MinSwitchInterval},
		{"relay_lease", &c.RelayLease},
		{"startup_grace", &c.StartupGrace},
		{"confirm_timeout", &c.ConfirmTimeout},
	}
	set := map[string]time.Duration{} // the durations the file gave, parsed
	for _, d := range durations {
		if !present(inner[d.key]) {
			continue
		}
		v, ok := p.durationValue(inner[d.key], join(path, d.key))
		if !ok {
			continue
		}
		if v <= 0 {
			p.errorf(join(path, d.key), "must be positive, got %s", v)
			continue
		}
		*d.dst = v
		set[d.key] = v
	}
	// Compare the values in force, defaults included: a relay_lease of 30s
	// with the default cycle_interval of 60s is as wrong as both given.
	_, cycleOK := set["cycle_interval"]
	_, leaseOK := set["relay_lease"]
	if (cycleOK || leaseOK) && c.RelayLease <= c.CycleInterval {
		p.errorf(join(path, "relay_lease"), "must be longer than cycle_interval (%s), got %s", c.CycleInterval, c.RelayLease)
	}

	if present(inner["hysteresis"]) {
		path := join(path, "hysteresis")
		v, ok := p.floatValue(inner["hysteresis"], path)
		if ok && v < 0 {
			p.errorf(path, "must be at least 0, got %g", v)
			ok = false
		}
		if ok {
			c.Hysteresis = v
		}
	}
	return c
}

func (p *parser) parseZones(kids map[string]*yaml.Node, unit Unit) []Zone {
	const path = "zones"
	if !present(kids[path]) {
		p.errorf(path, "is required")
		return nil
	}
	items := p.sequence(kids[path], path)
	if len(items) == 0 {
		p.errorf(path, "must list at least one zone")
		return nil
	}
	zones := make([]Zone, 0, len(items))
	for i, item := range items {
		zones = append(zones, p.parseZone(item, fmt.Sprintf("%s[%d]", path, i), unit))
	}
	return zones
}

func (p *parser) parseZone(n *yaml.Node, path string, unit Unit) Zone {
	kids := p.mapping(n, path, zoneKeys...)
	relayPath := join(path, "relay")
	return Zone{
		ID:    p.requiredString(kids, "id", path),
		Relay: p.parseRelay(p.mapping(kids["relay"], relayPath, relayKeys...), relayPath),
		Rooms: p.parseRooms(kids["rooms"], join(path, "rooms"), unit),
	}
}

func (p *parser) parseRelay(kids map[string]*yaml.Node, path string) Relay {
	r := Relay{Device: p.requiredString(kids, "device", path)}
	r.Switch, _ = p.channelID(kids, "switch", path)
	return r
}

func (p *parser) parseRooms(n *yaml.Node, path string, unit Unit) []Room {
	if !present(n) {
		p.errorf(path, "is required")
		return nil
	}
	items := p.sequence(n, path)
	if len(items) == 0 {
		p.errorf(path, "must list at least one room")
		return nil
	}
	rooms := make([]Room, 0, len(items))
	for i, item := range items {
		rooms = append(rooms, p.parseRoom(item, fmt.Sprintf("%s[%d]", path, i), unit))
	}
	return rooms
}

func (p *parser) parseRoom(n *yaml.Node, path string, unit Unit) Room {
	kids := p.mapping(n, path, roomKeys...)
	r := Room{ID: p.requiredString(kids, "id", path)}
	r.Sensors = p.parseSensors(kids["sensors"], join(path, "sensors"))

	hasTarget := present(kids["target"])
	hasSchedule := present(kids["schedule"])
	switch {
	case hasTarget && hasSchedule:
		p.errorf(join(path, "target"), "a room has either target or schedule, not both")
	case len(r.Sensors) > 0 && !hasTarget && !hasSchedule:
		p.errorf(path, "a room with sensors has either target or schedule")
	}
	if hasTarget {
		if v, ok := p.targetValue(kids["target"], join(path, "target"), unit); ok {
			r.Target = &v
		}
	}
	if hasSchedule {
		r.Schedule = p.parseSchedule(kids["schedule"], join(path, "schedule"), unit)
	}
	return r
}

func (p *parser) parseSchedule(n *yaml.Node, path string, unit Unit) []Entry {
	items := p.sequence(n, path)
	if len(items) == 0 {
		p.errorf(path, "must have at least one entry")
		return nil
	}
	entries := make([]Entry, 0, len(items))
	for i, item := range items {
		entries = append(entries, p.parseEntry(item, fmt.Sprintf("%s[%d]", path, i), unit))
	}
	p.checkOverlaps(entries, path)
	return entries
}

func (p *parser) parseEntry(n *yaml.Node, path string, unit Unit) Entry {
	kids := p.mapping(n, path, entryKeys...)
	e := Entry{}

	s, ok := p.scalar(kids["from"], join(path, "from"))
	if !ok {
		p.errorf(join(path, "from"), "is required")
	} else {
		t, err := time.Parse("15:04", s)
		if err != nil {
			p.errorf(join(path, "from"), "must be a time HH:MM, got %q", s)
		} else {
			e.From = t.Hour()*60 + t.Minute()
		}
	}
	if !present(kids["target"]) {
		p.errorf(join(path, "target"), "is required")
	} else if v, ok := p.targetValue(kids["target"], join(path, "target"), unit); ok {
		e.Target = v
	}
	e.Days = p.parseDays(kids["days"], join(path, "days"))
	return e
}

func (p *parser) parseDays(n *yaml.Node, path string) []time.Weekday {
	if !present(n) {
		return nil // no days: the entry applies every day
	}
	items := p.sequence(n, path)
	if len(items) == 0 {
		p.errorf(path, "must not be empty")
		return nil
	}
	days := make([]time.Weekday, 0, len(items))
	seen := map[time.Weekday]bool{}
	for i, item := range items {
		key := fmt.Sprintf("%s[%d]", path, i)
		s := p.stringValue(item, key)
		wd, ok := weekdays[s]
		if !ok {
			p.errorf(key, "must be one of %s, got %q", strings.Join(weekdayNames, ", "), s)
			continue
		}
		if seen[wd] {
			p.errorf(key, "%s is listed twice", s)
			continue
		}
		seen[wd] = true
		days = append(days, wd)
	}
	return days
}

// checkOverlaps reports two entries that apply at the same time on the same
// day of the week.
func (p *parser) checkOverlaps(entries []Entry, path string) {
	for i := range entries {
		for j := i + 1; j < len(entries); j++ {
			if entries[i].From != entries[j].From {
				continue
			}
			for _, wd := range weekdayOrder() {
				if appliesOn(entries[i], wd) && appliesOn(entries[j], wd) {
					p.errorf(fmt.Sprintf("%s[%d].from", path, j),
						"applies at the same time as entry %d on %s", i, weekdayNames[wd])
					break
				}
			}
		}
	}
}

func (p *parser) parseSensors(n *yaml.Node, path string) []Sensor {
	items := p.sequence(n, path)
	sensors := make([]Sensor, 0, len(items))
	for i, item := range items {
		sensors = append(sensors, p.parseSensor(item, fmt.Sprintf("%s[%d]", path, i)))
	}
	return sensors
}

func (p *parser) parseSensor(n *yaml.Node, path string) Sensor {
	kids := p.mapping(n, path, sensorKeys...)
	hasDevice, hasZigbee := present(kids["device"]), present(kids["zigbee"])
	switch {
	case hasDevice && hasZigbee:
		p.errorf(join(path, "zigbee"), "a sensor has device and component, or zigbee, not both")
		return Sensor{}
	case !hasDevice && !hasZigbee:
		p.errorf(path, "must have device and component, or zigbee")
		return Sensor{}
	case hasZigbee:
		return Sensor{Zigbee: p.requiredString(kids, "zigbee", path)}
	}

	// A Shelly channel: the device and the component on it.
	s := Sensor{Device: p.requiredString(kids, "device", path)}
	s.Component, _ = p.channelID(kids, "component", path)
	return s
}

// checkHouse applies the rules that span zones and rooms.
func (p *parser) checkHouse(cfg *Config) {
	zoneIDs := map[string]int{}
	roomIDs := map[string]string{} // room id: zone it belongs to
	relays := map[Relay]string{}   // relay: zone it belongs to
	sensors := map[string]string{} // sensor id: room it is listed under
	for zi, z := range cfg.Zones {
		zpath := fmt.Sprintf("zones[%d]", zi)
		if z.ID != "" {
			if first, dup := zoneIDs[z.ID]; dup {
				p.errorf(zpath+".id", "duplicate zone id %q, also in zones[%d]", z.ID, first)
			}
			zoneIDs[z.ID] = zi
		}
		if z.Relay.Device != "" {
			if owner, dup := relays[z.Relay]; dup {
				p.errorf(zpath+".relay.device", "relay %s:%d is already used by zone %q",
					z.Relay.Device, z.Relay.Switch, owner)
			}
			relays[z.Relay] = z.ID
		}
		for ri, room := range z.Rooms {
			rpath := fmt.Sprintf("%s.rooms[%d]", zpath, ri)
			if room.ID != "" {
				if owner, dup := roomIDs[room.ID]; dup {
					p.errorf(rpath+".id", "duplicate room id %q, also in zone %q", room.ID, owner)
				}
				roomIDs[room.ID] = z.ID
			}
			for si, sensor := range room.Sensors {
				id := sensor.ID()
				if owner, dup := sensors[id]; dup {
					p.errorf(fmt.Sprintf("%s.sensors[%d]", rpath, si), "sensor %s is already listed under room %q", id, owner)
					continue
				}
				sensors[id] = room.ID
			}
		}
	}
}

// The value ranges of SPEC section 4.
func targetRange(unit Unit) (min, max float64) {
	if unit == Fahrenheit {
		return 45.0, 77.0
	}
	return 7.0, 25.0
}

func appliesOn(e Entry, wd time.Weekday) bool {
	if len(e.Days) == 0 {
		return true
	}
	return slices.Contains(e.Days, wd)
}

// weekdayOrder lists the days as the configuration names them.
func weekdayOrder() []time.Weekday {
	order := make([]time.Weekday, 0, 7)
	for _, name := range weekdayNames {
		order = append(order, weekdays[name])
	}
	return order
}

// mapping returns the entries of a mapping node, keyed by their name. Every
// key must be one of allowed; unknown keys are errors. path is the key path of
// the node, "" at the root of the file.
func (p *parser) mapping(n *yaml.Node, path string, allowed ...string) map[string]*yaml.Node {
	out := map[string]*yaml.Node{}
	if !present(n) {
		return out
	}
	n = deref(n)
	if n.Kind != yaml.MappingNode {
		p.errorf(path, "must be a mapping")
		return out
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		key := n.Content[i].Value
		if !slices.Contains(allowed, key) {
			p.errorf(join(path, key), "unknown key")
			continue
		}
		if _, dup := out[key]; dup {
			p.errorf(join(path, key), "duplicate key")
			continue
		}
		out[key] = n.Content[i+1]
	}
	return out
}

// sequence returns the items of a sequence node. A missing node has no items;
// a node that is not a sequence is an error.
func (p *parser) sequence(n *yaml.Node, path string) []*yaml.Node {
	if !present(n) {
		return nil
	}
	n = deref(n)
	if n.Kind != yaml.SequenceNode {
		p.errorf(path, "must be a list")
		return nil
	}
	return n.Content
}

// scalar returns the value of a scalar node, and reports whether the node
// holds a value at all.
func (p *parser) scalar(n *yaml.Node, path string) (string, bool) {
	if !present(n) {
		return "", false
	}
	n = deref(n)
	if n.Kind != yaml.ScalarNode {
		p.errorf(path, "must be a value, not a list or a mapping")
		return "", false
	}
	return n.Value, true
}

func (p *parser) stringValue(n *yaml.Node, path string) string {
	s, _ := p.scalar(n, path)
	return s
}

// requiredString returns the value of key under kids, which must be present
// and not empty.
func (p *parser) requiredString(kids map[string]*yaml.Node, key, path string) string {
	full := join(path, key)
	if !present(kids[key]) {
		p.errorf(full, "is required")
		return ""
	}
	s := p.stringValue(kids[key], full)
	if s == "" {
		p.errorf(full, "must not be empty")
	}
	return s
}

// channelID reads a channel id, `switch` or `component`: a required integer,
// 0 or more.
func (p *parser) channelID(kids map[string]*yaml.Node, key, path string) (int, bool) {
	full := join(path, key)
	if !present(kids[key]) {
		p.errorf(full, "is required")
		return 0, false
	}
	v, ok := p.intValue(kids[key], full)
	if !ok {
		return 0, false
	}
	if v < 0 {
		p.errorf(full, "must be 0 or more, got %d", v)
		return 0, false
	}
	return v, true
}

func (p *parser) intValue(n *yaml.Node, path string) (int, bool) {
	s, ok := p.scalar(n, path)
	if !ok {
		return 0, false
	}
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		p.errorf(path, "must be an integer, got %q", s)
		return 0, false
	}
	return v, true
}

func (p *parser) floatValue(n *yaml.Node, path string) (float64, bool) {
	s, ok := p.scalar(n, path)
	if !ok {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		p.errorf(path, "must be a number, got %q", s)
		return 0, false
	}
	return v, true
}

func (p *parser) durationValue(n *yaml.Node, path string) (time.Duration, bool) {
	s, ok := p.scalar(n, path)
	if !ok {
		return 0, false
	}
	v, err := time.ParseDuration(strings.TrimSpace(s))
	if err != nil {
		p.errorf(path, "must be a duration like 90s or 5m, got %q", s)
		return 0, false
	}
	return v, true
}

// targetValue returns a target temperature and checks it against the range of
// the unit.
func (p *parser) targetValue(n *yaml.Node, path string, unit Unit) (float64, bool) {
	v, ok := p.floatValue(n, path)
	if !ok {
		return 0, false
	}
	min, max := targetRange(unit)
	if v < min || v > max {
		p.errorf(path, "must be between %.1f and %.1f with unit %s, got %g", min, max, unit, v)
		return 0, false
	}
	return v, true
}

// present reports whether a node holds a value: it is there and is not an
// explicit null.
func present(n *yaml.Node) bool {
	return n != nil && !(n.Kind == yaml.ScalarNode && n.Tag == "!!null")
}

// deref follows YAML aliases to the node they name.
func deref(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

// join builds the key path of a child.
func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}
