// Package device implements the fixed topic and payload rules of SPEC.md
// section 5: it turns one MQTT message into an Event, or rejects it with an
// error that states the actual reason (R3), so callers can log precisely why
// a message was ignored.
//
// Parse is pure: it holds no state and never touches the network. Range
// checking (−40…85 °C) and unit conversion belong to
// control.Engine.Observe, not here.
package device

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"heatctl/internal/config"
)

// Kind classifies a parsed device message.
type Kind string

const (
	// KindReading is a temperature reading from a Shelly or Zigbee sensor.
	KindReading Kind = "reading"
	// KindRelayStatus is a relay's status report, on <device>/status/switch:<id>.
	KindRelayStatus Kind = "relay_status"
	// KindRelayOnline is a relay's availability report, on <device>/online.
	KindRelayOnline Kind = "relay_online"
)

// Event is one accepted device message.
type Event struct {
	Kind     Kind
	Topic    string
	Sensor   config.Sensor // reading only; zero otherwise
	Relay    config.Relay  // relay events only; zero otherwise
	Celsius  float64       // reading only, in °C; not yet converted
	On       bool          // relay status/availability only
	Retained bool          // MQTT delivery flag
	Received time.Time     // transport receipt time; zero means use callback time
}

// Sentinel errors Parse wraps, so callers can classify rejections with
// errors.Is. ParseError carries the stable log reason as well.
var (
	ErrUnknownTopic    = errors.New("unknown topic")
	ErrInvalidPayload  = errors.New("invalid payload")
	ErrRetainedReading = errors.New("retained reading")
)

// Stable reasons for payload_ignored events (the L4 reason catalog).
const (
	ReasonMalformedPayload = "malformed_payload"
	ReasonInvalidReading   = "invalid_reading"
	ReasonUnknownTopic     = "unknown_topic"
	ReasonRetainedReading  = "retained_reading"
)

// ParseError is the error Parse returns for every rejected message.
type ParseError struct {
	// Reason is the stable payload_ignored reason for this rejection.
	Reason string
	// Err is the explanation; it wraps one of the sentinel errors above so
	// callers can use errors.Is.
	Err error
}

func (e *ParseError) Error() string { return e.Err.Error() }

func (e *ParseError) Unwrap() error { return e.Err }

// ReasonOf returns the stable payload_ignored reason for an error returned by
// Parse. Errors that did not come from Parse get the generic reason.
func ReasonOf(err error) string {
	var pe *ParseError
	if errors.As(err, &pe) {
		return pe.Reason
	}
	return ReasonInvalidReading
}

// Parse decodes one message received on topic. It implements exactly the
// topic and payload rules of SPEC.md section 5:
//
//   - <device>/status/temperature:<id> is a Shelly sensor reading: "tC" must
//     be present and numeric, "errors" must be absent, "tF" is ignored.
//   - <zigbee2mqtt_topic>/<name> is a Zigbee sensor reading: "temperature"
//     must be present and numeric; all other fields are ignored.
//   - <device>/status/switch:<id> is a relay status: "output" must be a
//     boolean.
//   - <device>/online is relay availability: the payload is "true" or "false".
//
// Anything else is ErrUnknownTopic. A retained sensor reading is
// ErrRetainedReading (its age is unknown, B1/C7); retained relay events are
// accepted with Retained set so the app can treat them as stale.
func Parse(cfg config.Config, topic string, payload []byte, retained bool) (Event, error) {
	for _, z := range cfg.Zones {
		r := z.Relay
		switch topic {
		case statusTopic(r):
			return parseRelayStatus(r, topic, payload, retained)
		case onlineTopic(r):
			return parseRelayOnline(r, topic, payload, retained)
		}
		for _, room := range z.Rooms {
			for _, s := range room.Sensors {
				if sensorTopic(cfg, s) == topic {
					return parseReading(s, topic, payload, retained)
				}
			}
		}
	}
	return Event{}, &ParseError{
		Reason: ReasonUnknownTopic,
		Err:    fmt.Errorf("%w: %q does not match any configured sensor or relay topic", ErrUnknownTopic, topic),
	}
}

// statusTopic is the topic a relay's status report arrives on.
func statusTopic(r config.Relay) string {
	return r.Device + "/status/switch:" + strconv.Itoa(r.Switch)
}

// onlineTopic is the topic a relay's availability arrives on.
func onlineTopic(r config.Relay) string {
	return r.Device + "/online"
}

// sensorTopic is the topic a configured sensor's reading arrives on: a Shelly
// channel reports on <device>/status/temperature:<component>, a Zigbee sensor
// on <zigbee2mqtt_topic>/<name>.
func sensorTopic(cfg config.Config, s config.Sensor) string {
	if s.Zigbee != "" {
		return cfg.MQTT.Zigbee2MQTTTopic + "/" + s.Zigbee
	}
	return s.Device + "/status/temperature:" + strconv.Itoa(s.Component)
}

// parseReading decodes a sensor reading. A retained message is rejected
// before its payload is looked at: its age is unknown either way.
func parseReading(s config.Sensor, topic string, payload []byte, retained bool) (Event, error) {
	if retained {
		return Event{}, &ParseError{
			Reason: ReasonRetainedReading,
			Err:    fmt.Errorf("%w: %q arrived as a retained message", ErrRetainedReading, topic),
		}
	}
	fields, err := decodeObject(payload)
	if err != nil {
		return Event{}, err
	}
	if s.Zigbee == "" {
		// A Shelly reading is valid only when the device reports no fault,
		// whatever the fault says or how it is spelled (B1).
		if _, ok := fields["errors"]; ok {
			return Event{}, invalid("%s: field \"errors\" is present, the device reports a fault", topic)
		}
	}
	key := "tC"
	if s.Zigbee != "" {
		key = "temperature"
	}
	celsius, err := temperature(fields, topic, key)
	if err != nil {
		return Event{}, err
	}
	return Event{Kind: KindReading, Topic: topic, Sensor: s, Celsius: celsius}, nil
}

// parseRelayStatus decodes a relay status report.
func parseRelayStatus(r config.Relay, topic string, payload []byte, retained bool) (Event, error) {
	fields, err := decodeObject(payload)
	if err != nil {
		return Event{}, err
	}
	raw, ok := fields["output"]
	if !ok {
		return Event{}, invalid("%s: field \"output\" is missing", topic)
	}
	if string(raw) == "null" {
		return Event{}, invalid("%s: field \"output\" is null", topic)
	}
	var on bool
	if err := json.Unmarshal(raw, &on); err != nil {
		return Event{}, invalid("%s: field \"output\" must be a boolean, got %s", topic, string(raw))
	}
	return Event{Kind: KindRelayStatus, Topic: topic, Relay: r, On: on, Retained: retained}, nil
}

// parseRelayOnline decodes a relay availability report: the bare JSON
// booleans "true" and "false".
func parseRelayOnline(r config.Relay, topic string, payload []byte, retained bool) (Event, error) {
	var online bool
	// unmarshalling JSON null into a bool succeeds and leaves it false; the
	// device interface permits only the two literal booleans.
	if string(payload) != "true" && string(payload) != "false" {
		return Event{}, malformed("%s: availability must be \"true\" or \"false\", got %q", topic, string(payload))
	}
	if err := json.Unmarshal(payload, &online); err != nil {
		return Event{}, malformed("%s: availability must be \"true\" or \"false\", got %q", topic, string(payload))
	}
	return Event{Kind: KindRelayOnline, Topic: topic, Relay: r, On: online, Retained: retained}, nil
}

// decodeObject parses payload as a JSON object. Anything that is not a JSON
// object — including malformed JSON — is a malformed payload.
func decodeObject(payload []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, malformed("%s", err)
	}
	return fields, nil
}

// temperature extracts key from fields as a JSON number. Missing, null and
// non-numeric values are invalid readings, never silently zero (B1).
func temperature(fields map[string]json.RawMessage, topic, key string) (float64, error) {
	raw, ok := fields[key]
	if !ok {
		return 0, invalid("%s: field %q is missing", topic, key)
	}
	if string(raw) == "null" {
		return 0, invalid("%s: field %q is null", topic, key)
	}
	var v float64
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0, invalid("%s: field %q must be a number, got %s", topic, key, string(raw))
	}
	return v, nil
}

// malformed reports a payload that cannot be parsed at all.
func malformed(format string, args ...any) error {
	return &ParseError{
		Reason: ReasonMalformedPayload,
		Err:    fmt.Errorf("%w: %s", ErrInvalidPayload, fmt.Sprintf(format, args...)),
	}
}

// invalid reports a well-formed payload whose fields are missing, null or of
// the wrong type.
func invalid(format string, args ...any) error {
	return &ParseError{
		Reason: ReasonInvalidReading,
		Err:    fmt.Errorf("%w: %s", ErrInvalidPayload, fmt.Sprintf(format, args...)),
	}
}
