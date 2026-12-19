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

// parseDocument decodes YAML into a Config, collecting every structural
// error (syntax, unknown keys, wrong types, malformed values) it finds, then
// runs the value rules on the result.
func parseDocument(data []byte) (Config, []error) {
	root, err := decodeYAML(data)
	if err != nil {
		return Config{}, []error{err}
	}
	var c Config
	// Defaults that do not depend on the file's other content are set first;
	// sections that are present overwrite them.
	c.MQTT.ClientID = "heatctl"
	c.MQTT.Zigbee2MQTTTopic = "zigbee2mqtt"
	c.Control = ControlConfig{
		CycleInterval:     60 * time.Second,
		Hysteresis:        0.5,
		StaleAfter:        45 * time.Minute,
		MinSwitchInterval: 5 * time.Minute,
		RelayLease:        15 * time.Minute,
		StartupGrace:      2 * time.Minute,
		ConfirmTimeout:    30 * time.Second,
	}
	p := parser{}
	if !p.document(&c, root) {
		return Config{}, p.errs
	}
	// The hysteresis default depends on the unit; apply it once both are known.
	if !p.hysteresisSet {
		c.Control.Hysteresis = 0.5
		if c.Unit == F {
			c.Control.Hysteresis = 1.0
		}
	}
	// Validation errors for keys that already failed to decode are dropped:
	// the decoding error explains the problem, and a second "required" error
	// for the same key would only confuse.
	errs := p.errs
	for _, verr := range Validate(c) {
		if !p.skipIncomplete(verr.Error()) {
			errs = append(errs, verr)
		}
	}
	return c, errs
}

// decodeYAML parses exactly one YAML document and returns its root node
// (the document wrapper removed). An empty input yields an empty mapping.
// Syntax errors keep go-yaml's line number when it provides one; a file with
// more than one document is refused rather than silently truncated.
func decodeYAML(data []byte) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var root yaml.Node
	if err := dec.Decode(&root); err != nil {
		if errors.Is(err, io.EOF) {
			return &yaml.Node{Kind: yaml.MappingNode}, nil
		}
		return nil, fmt.Errorf("%s", syntaxExplanation(err))
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err == nil {
		return nil, errors.New("the file contains more than one YAML document; keep a single configuration document")
	} else if !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s", syntaxExplanation(err))
	}
	if root.Kind == yaml.DocumentNode {
		if len(root.Content) == 0 {
			return &yaml.Node{Kind: yaml.MappingNode}, nil
		}
		return root.Content[0], nil
	}
	return &root, nil
}

// parser accumulates errors while walking the YAML node tree. Paths name
// the offending key, e.g. "zones[0].rooms[1].target".
type parser struct {
	errs          []error
	incomplete    map[string]bool // paths with a decode-level error; Validate skips them
	hysteresisSet bool
}

// reportIncomplete records that path already has a decode-level error, so
// the value rules must not report a second "required"-style error for it.
func (p *parser) reportIncomplete(path string) {
	if p.incomplete == nil {
		p.incomplete = map[string]bool{}
	}
	p.incomplete[path] = true
}

// skipIncomplete reports whether a validation error for path duplicates a
// decode-level error already recorded.
func (p *parser) skipIncomplete(msg string) bool {
	for path := range p.incomplete {
		if strings.HasPrefix(msg, path+": ") {
			return true
		}
	}
	return false
}

func (p *parser) addf(format string, args ...any) {
	p.errs = append(p.errs, fmt.Errorf(format, args...))
}

// syntaxExplanation turns a go-yaml syntax error into an explanation that
// keeps the line number when go-yaml provides one ("line 3: ...") and drops
// the redundant "yaml: " prefix otherwise.
func syntaxExplanation(err error) string {
	return strings.TrimPrefix(err.Error(), "yaml: ")
}

func keyPath(parent, key string) string {
	if parent == "" {
		return key
	}
	return parent + "." + key
}

func indexPath(parent string, i int) string {
	return fmt.Sprintf("%s[%d]", parent, i)
}

// document decodes the top-level mapping and reports whether the root had a
// usable structure. An empty document is treated as an empty mapping, so the
// required keys are reported as missing. A root that is not a mapping is a
// structural failure: the caller then skips the value rules, which would only
// pile "required" errors on top of it.
func (p *parser) document(c *Config, n *yaml.Node) bool {
	if n.Kind != yaml.MappingNode {
		p.addf("the configuration file must be a YAML mapping with the top-level keys unit, mqtt, control and zones, got %s", describe(n))
		return false
	}
	f := p.mapping("", n, "unit", "mqtt", "control", "zones")
	if v, ok := f["unit"]; ok {
		p.unit(c, "unit", v)
	}
	if v, ok := f["mqtt"]; ok {
		p.mqtt(&c.MQTT, "mqtt", v)
	}
	if v, ok := f["control"]; ok {
		p.control(&c.Control, "control", v)
	}
	if v, ok := f["zones"]; ok {
		p.zones(c, "zones", v)
	}
	return true
}

// mapping returns the fields of mapping node n as a map from key to value
// node. Keys outside the allowed set, non-string keys and duplicate keys are
// reported and skipped. A node that is not a mapping yields nil.
func (p *parser) mapping(path string, n *yaml.Node, allowed ...string) map[string]*yaml.Node {
	if n.Kind != yaml.MappingNode {
		p.addf("%s: expected a mapping, got %s", path, describe(n))
		return nil
	}
	out := make(map[string]*yaml.Node, len(allowed))
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Kind != yaml.ScalarNode {
			p.addf("%s: mapping keys must be plain strings, got %s", path, describe(k))
			continue
		}
		child := keyPath(path, k.Value)
		if !slices.Contains(allowed, k.Value) {
			parent := "the configuration file"
			if path != "" {
				parent = fmt.Sprintf("%q", path)
			}
			p.addf("%s: unknown key; %s accepts only: %s", child, parent, joinQuoted(allowed))
			continue
		}
		if _, dup := out[k.Value]; dup {
			p.addf("%s: duplicate key", child)
			continue
		}
		out[k.Value] = v
	}
	return out
}

// sequence returns the elements of sequence node n under path. A node that
// is not a sequence yields nil.
func (p *parser) sequence(path string, n *yaml.Node) []*yaml.Node {
	if n.Kind != yaml.SequenceNode {
		p.addf("%s: expected a sequence, got %s", path, describe(n))
		return nil
	}
	return n.Content
}

// unit decodes the "unit" key. Presence and value rules belong to Validate;
// here only the type is checked, and a failed decode marks the key
// incomplete so Validate does not add a second "required" error for it.
func (p *parser) unit(c *Config, path string, n *yaml.Node) {
	s, ok := p.str(path, n)
	if !ok {
		p.reportIncomplete(path)
		return
	}
	switch s {
	case "C", "F":
		c.Unit = Unit(s)
	default:
		p.addf("%s: must be \"C\" or \"F\", got %q", path, s)
		p.reportIncomplete(path)
	}
}

// mqtt decodes the mqtt section. Presence of the section and of "broker" is
// a value rule checked by Validate; here only types are decoded.
func (p *parser) mqtt(c *MQTTConfig, path string, n *yaml.Node) {
	f := p.mapping(path, n, "broker", "client_id", "username", "password", "zigbee2mqtt_topic")
	if f == nil {
		return
	}
	c.Broker = p.optString(f, path, "broker", "")
	c.ClientID = p.optString(f, path, "client_id", "heatctl")
	c.Username = p.optString(f, path, "username", "")
	c.Password = p.optString(f, path, "password", "")
	c.Zigbee2MQTTTopic = p.optString(f, path, "zigbee2mqtt_topic", "zigbee2mqtt")
}

// control decodes the control section; every key is optional.
func (p *parser) control(c *ControlConfig, path string, n *yaml.Node) {
	f := p.mapping(path, n,
		"cycle_interval", "hysteresis", "stale_after",
		"min_switch_interval", "relay_lease", "startup_grace", "confirm_timeout")
	if f == nil {
		return
	}
	c.CycleInterval = p.optDuration(f, path, "cycle_interval", 60*time.Second)
	c.StaleAfter = p.optDuration(f, path, "stale_after", 45*time.Minute)
	c.MinSwitchInterval = p.optDuration(f, path, "min_switch_interval", 5*time.Minute)
	c.RelayLease = p.optDuration(f, path, "relay_lease", 15*time.Minute)
	c.StartupGrace = p.optDuration(f, path, "startup_grace", 2*time.Minute)
	c.ConfirmTimeout = p.optDuration(f, path, "confirm_timeout", 30*time.Second)
	if v, ok := f["hysteresis"]; ok {
		if h, ok := p.num(keyPath(path, "hysteresis"), v); ok {
			c.Hysteresis = h
			p.hysteresisSet = true
		}
	}
}

// zones decodes the zones sequence.
func (p *parser) zones(c *Config, path string, n *yaml.Node) {
	for i, item := range p.sequence(path, n) {
		ip := indexPath(path, i)
		var z Zone
		f := p.mapping(ip, item, "id", "relay", "rooms")
		if f == nil {
			continue
		}
		z.ID = p.optString(f, ip, "id", "")
		if v, ok := f["relay"]; ok {
			p.relay(&z.Relay, keyPath(ip, "relay"), v)
		} else {
			p.addf("%s.relay: required", ip)
			p.reportIncomplete(ip + ".relay.device")
		}
		if v, ok := f["rooms"]; ok {
			z.Rooms = p.rooms(keyPath(ip, "rooms"), v)
		}
		c.Zones = append(c.Zones, z)
	}
}

// relay decodes a zone's relay mapping. Both device and switch are required.
func (p *parser) relay(r *Relay, path string, n *yaml.Node) {
	f := p.mapping(path, n, "device", "switch")
	if f == nil {
		return
	}
	r.Device = p.optString(f, path, "device", "")
	if v, ok := f["switch"]; ok && !isNil(v) {
		if s, ok := p.integer(keyPath(path, "switch"), v); ok {
			r.Switch = s
		}
	} else {
		p.addf("%s.switch: required, the switch channel id (0 or more)", path)
		p.reportIncomplete(path + ".switch")
	}
}

// rooms decodes a zone's rooms sequence.
func (p *parser) rooms(path string, n *yaml.Node) []Room {
	items := p.sequence(path, n)
	rooms := make([]Room, 0, len(items))
	for i, item := range items {
		ip := indexPath(path, i)
		var room Room
		f := p.mapping(ip, item, "id", "target", "schedule", "sensors")
		if f == nil {
			rooms = append(rooms, room)
			continue
		}
		room.ID = p.optString(f, ip, "id", "")
		if v, ok := f["target"]; ok {
			if t, ok := p.num(keyPath(ip, "target"), v); ok {
				room.Target = &t
			}
		}
		if v, ok := f["schedule"]; ok {
			sch := p.schedule(keyPath(ip, "schedule"), v)
			room.Schedule = &sch
		}
		if v, ok := f["sensors"]; ok {
			room.Sensors = p.sensors(keyPath(ip, "sensors"), v)
		}
		rooms = append(rooms, room)
	}
	return rooms
}

// schedule decodes a room's schedule sequence.
func (p *parser) schedule(path string, n *yaml.Node) Schedule {
	items := p.sequence(path, n)
	schedule := make(Schedule, 0, len(items))
	for i, item := range items {
		ip := indexPath(path, i)
		var e ScheduleEntry
		f := p.mapping(ip, item, "from", "target", "days")
		if f == nil {
			schedule = append(schedule, e)
			continue
		}
		if v, ok := f["from"]; ok {
			if s, ok := p.str(ip+".from", v); ok {
				if clock, ok := p.clock(ip+".from", s); ok {
					e.From = clock
				}
			}
		} else {
			p.addf("%s.from: required", ip)
			p.reportIncomplete(ip + ".from")
		}
		if v, ok := f["target"]; ok {
			if t, ok := p.num(ip+".target", v); ok {
				e.Target = t
			}
		} else {
			p.addf("%s.target: required", ip)
			p.reportIncomplete(ip + ".target")
		}
		if v, ok := f["days"]; ok {
			e.Days = p.days(ip+".days", v)
		}
		schedule = append(schedule, e)
	}
	return schedule
}

// days decodes a schedule entry's days sequence: non-empty, valid names, no
// repeats. Value rules for hand-built Configs live in Validate.
func (p *parser) days(path string, n *yaml.Node) []Day {
	items := p.sequence(path, n)
	if len(items) == 0 {
		p.addf("%s: must list at least one day, or omit \"days\" for every day", path)
		return nil
	}
	days := make([]Day, 0, len(items))
	seen := make(map[Day]bool, len(items))
	for i, item := range items {
		ip := indexPath(path, i)
		s, ok := p.str(ip, item)
		if !ok {
			continue
		}
		d, known := dayByName[s]
		if !known {
			p.addf("%s: unknown day %q; expected one of %s", ip, s, joinQuoted(dayNames[:]))
			continue
		}
		if seen[d] {
			p.addf("%s: day %q is listed twice", ip, s)
			continue
		}
		seen[d] = true
		days = append(days, d)
	}
	return days
}

// sensors decodes a room's sensors sequence. It reads whichever
// identification keys are present; the combination rules (exactly one of
// Shelly or Zigbee) are value rules checked once by Validate. The one
// presence rule that the Config cannot express — a Shelly sensor without
// its component — is checked here.
func (p *parser) sensors(path string, n *yaml.Node) []Sensor {
	items := p.sequence(path, n)
	sensors := make([]Sensor, 0, len(items))
	for i, item := range items {
		ip := indexPath(path, i)
		var s Sensor
		f := p.mapping(ip, item, "device", "component", "zigbee")
		if f == nil {
			sensors = append(sensors, s)
			continue
		}
		_, hasDevice := f["device"]
		_, hasZigbee := f["zigbee"]
		if hasDevice && hasZigbee {
			p.addf("%s: \"zigbee\" and \"device\" are mutually exclusive; a sensor is either a Shelly channel (device, component) or a Zigbee sensor (zigbee)", ip)
			p.reportIncomplete(ip)
			sensors = append(sensors, s)
			continue
		}
		if hasDevice {
			errorsBefore := len(p.errs)
			s.Device = p.optString(f, ip, "device", "")
			if len(p.errs) != errorsBefore {
				p.reportIncomplete(ip)
			}
			if v, ok := f["component"]; ok && !isNil(v) {
				if c, ok := p.integer(ip+".component", v); ok {
					s.Component = c
				}
			} else if !hasZigbee {
				p.addf("%s.component: required when \"device\" is set", ip)
			}
		}
		if hasZigbee {
			if _, hasComponent := f["component"]; hasComponent {
				p.addf("%s.component: only valid for a Shelly sensor with \"device\", not with \"zigbee\"", ip)
				p.reportIncomplete(ip)
			}
			errorsBefore := len(p.errs)
			s.Zigbee = p.optString(f, ip, "zigbee", "")
			if len(p.errs) != errorsBefore {
				p.reportIncomplete(ip)
			}
		}
		sensors = append(sensors, s)
	}
	return sensors
}

// optString returns the string at key or the default when the key is absent.
func (p *parser) optString(f map[string]*yaml.Node, path, key, def string) string {
	v, ok := f[key]
	if !ok {
		return def
	}
	s, ok := p.str(keyPath(path, key), v)
	if !ok {
		return def
	}
	return s
}

// optDuration returns the duration at key or the default when the key is absent.
func (p *parser) optDuration(f map[string]*yaml.Node, path, key string, def time.Duration) time.Duration {
	v, ok := f[key]
	if !ok {
		return def
	}
	d, ok := p.duration(keyPath(path, key), v)
	if !ok {
		return def
	}
	return d
}

// str requires a non-null scalar string.
func (p *parser) str(path string, n *yaml.Node) (string, bool) {
	if n.Kind != yaml.ScalarNode || isNil(n) || n.Tag == "!!int" || n.Tag == "!!float" || n.Tag == "!!bool" {
		p.addf("%s: expected a string, got %s", path, describe(n))
		return "", false
	}
	return n.Value, true
}

// num requires a finite numeric scalar.
func (p *parser) num(path string, n *yaml.Node) (float64, bool) {
	if n.Kind != yaml.ScalarNode || isNil(n) {
		p.addf("%s: expected a number, got %s", path, describe(n))
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(n.Value), 64)
	if math.IsNaN(v) || math.IsInf(v, 0) {
		// A NaN/Inf spelling, or an overflow to infinity (e.g. 1e999).
		p.addf("%s: must be a finite number, got %s", path, n.Value)
		return 0, false
	}
	if err != nil {
		if isNonFiniteLiteral(n.Value) {
			p.addf("%s: must be a finite number, got %s", path, n.Value)
			return 0, false
		}
		p.addf("%s: expected a number, got %s", path, describe(n))
		return 0, false
	}
	return v, true
}

// isNonFiniteLiteral reports whether s is one of YAML's NaN/infinity
// spellings, which strconv does not accept.
func isNonFiniteLiteral(s string) bool {
	switch strings.ToLower(strings.TrimLeft(s, "+-.")) {
	case "nan", "inf", "infinity":
		return true
	}
	return false
}

// integer requires a scalar integer.
func (p *parser) integer(path string, n *yaml.Node) (int, bool) {
	if n.Kind != yaml.ScalarNode || isNil(n) {
		p.addf("%s: expected an integer, got %s", path, describe(n))
		return 0, false
	}
	v, err := strconv.Atoi(strings.TrimSpace(n.Value))
	if err != nil {
		p.addf("%s: expected an integer, got %s", path, describe(n))
		return 0, false
	}
	return v, true
}

// duration requires a scalar in Go duration syntax.
func (p *parser) duration(path string, n *yaml.Node) (time.Duration, bool) {
	if n.Kind != yaml.ScalarNode || isNil(n) {
		p.addf("%s: expected a duration like \"60s\", got %s", path, describe(n))
		return 0, false
	}
	d, err := time.ParseDuration(strings.TrimSpace(n.Value))
	if err != nil {
		p.addf("%s: expected a duration like \"60s\" or \"45m\", got %s", path, describe(n))
		return 0, false
	}
	return d, true
}

// clock parses "HH:MM" 24-hour local time, reporting format errors at path
// and returning false when invalid.
func (p *parser) clock(path, s string) (Clock, bool) {
	if len(s) != 5 || s[2] != ':' ||
		!isDigit(s[0]) || !isDigit(s[1]) || !isDigit(s[3]) || !isDigit(s[4]) {
		p.addf("%s: must be \"HH:MM\" 24-hour local time (e.g. \"06:30\"), got %q", path, s)
		return Clock{}, false
	}
	hour := int(s[0]-'0')*10 + int(s[1]-'0')
	minute := int(s[3]-'0')*10 + int(s[4]-'0')
	if hour > 23 || minute > 59 {
		p.addf("%s: must be \"HH:MM\" 24-hour local time (e.g. \"06:30\"), got %q", path, s)
		return Clock{}, false
	}
	return Clock{Hour: hour, Minute: minute}, true
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func isNil(n *yaml.Node) bool { return n.Tag == "!!null" }

// describe renders a node for error messages.
func describe(n *yaml.Node) string {
	switch n.Kind {
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!null":
			return "null"
		case "!!bool":
			return fmt.Sprintf("boolean %s", n.Value)
		case "!!int", "!!float":
			return fmt.Sprintf("number %s", n.Value)
		default:
			return fmt.Sprintf("string %q", n.Value)
		}
	case yaml.MappingNode:
		return "a mapping"
	case yaml.SequenceNode:
		return "a sequence"
	case yaml.AliasNode:
		return "an alias"
	default:
		return "an empty value"
	}
}

func joinQuoted(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = strconv.Quote(s)
	}
	return strings.Join(quoted, ", ")
}
