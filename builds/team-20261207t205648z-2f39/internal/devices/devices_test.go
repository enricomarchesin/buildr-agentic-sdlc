package devices

import (
	"bytes"
	"context"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"heatctl/internal/config"
	"heatctl/internal/eventlog"
)

// The fixtures below are the example devices of SPEC section 4.
const (
	relayDevice  = "shellyplus1-a8032ab1c2d3"
	shellyDevice = "shellyhtg3-84fce63a1b2c"
	zigbeeName   = "living-display"
	zigbeeBase   = "zigbee2mqtt"
)

// testConfig is a house with one relay in one zone and sensors of both kinds
// in its room, plus a second zone on a different switch of the same device.
func testConfig(unit config.Unit) *config.Config {
	return &config.Config{
		Unit: unit,
		MQTT: config.MQTT{
			Broker: "tcp://192.168.1.10:1883", ClientID: "heatctl",
			Zigbee2MQTTTopic: zigbeeBase,
		},
		Control: config.Control{RelayLease: 15 * time.Minute},
		Zones: []config.Zone{
			{
				ID:    "ground",
				Relay: config.Relay{Device: relayDevice, Switch: 0},
				Rooms: []config.Room{{
					ID: "living",
					Sensors: []config.Sensor{
						{Device: shellyDevice, Component: 0},
						{Zigbee: zigbeeName},
					},
				}},
			},
			{
				ID:    "upstairs",
				Relay: config.Relay{Device: relayDevice, Switch: 2},
			},
		},
	}
}

// fakeMessage is an mqtt.Message without a broker.
type fakeMessage struct {
	topic    string
	payload  string
	retained bool
}

func (m fakeMessage) Topic() string     { return m.topic }
func (m fakeMessage) Payload() []byte   { return []byte(m.payload) }
func (m fakeMessage) MessageID() uint16 { return 0 }
func (m fakeMessage) Qos() byte         { return 0 }
func (m fakeMessage) Retained() bool    { return m.retained }
func (m fakeMessage) Duplicate() bool   { return false }
func (m fakeMessage) Ack()              {}

// Compile-time check that fakeMessage is an mqtt.Message.
var _ mqtt.Message = fakeMessage{}

// syncWriter collects log lines safely from the logger's goroutine.
type syncWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *syncWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// newTestClient returns a Client for the fixture config, its log, and the
// log writer. flushLog waits until every log line has been written.
func newTestClient(t *testing.T, unit config.Unit) (*Client, *eventlog.Logger, *syncWriter) {
	t.Helper()
	w := &syncWriter{}
	log := eventlog.New(w)
	return New(testConfig(unit), log), log, w
}

func flushLog(log *eventlog.Logger, w *syncWriter) {
	log.Flush(2 * time.Second)
}

// expectEvent reads the next event and checks its kind.
func expectEvent(t *testing.T, c *Client, kind Kind) Event {
	t.Helper()
	select {
	case e := <-c.Events():
		if e.Kind != kind {
			t.Fatalf("event kind = %d, want %d (event %+v)", e.Kind, kind, e)
		}
		if e.At.IsZero() {
			t.Error("event carries no timestamp")
		}
		return e
	case <-time.After(2 * time.Second):
		t.Fatalf("no event of kind %d", kind)
		return Event{}
	}
}

// expectNoEvent checks that no event was emitted.
func expectNoEvent(t *testing.T, c *Client) {
	t.Helper()
	select {
	case e := <-c.Events():
		t.Fatalf("unexpected event %+v", e)
	default:
	}
}

func TestTopicBuilding(t *testing.T) {
	tests := []struct{ got, want string }{
		{relayStatusTopic("dev", 0), "dev/status/switch:0"},
		{relayCommandTopic("dev", 2), "dev/command/switch:2"},
		{relayOnlineTopic("dev"), "dev/online"},
		{shellyTempTopic("dev", 1), "dev/status/temperature:1"},
		{zigbeeTopic("zigbee2mqtt", "kitchen"), "zigbee2mqtt/kitchen"},
	}
	for _, tc := range tests {
		if tc.got != tc.want {
			t.Errorf("topic = %q, want %q", tc.got, tc.want)
		}
	}
}

func TestNewSubscriptions(t *testing.T) {
	c := New(testConfig(config.Celsius), nil)
	want := map[string]bool{
		relayStatusTopic(relayDevice, 0):    false,
		relayStatusTopic(relayDevice, 2):    false,
		relayOnlineTopic(relayDevice):       false,
		shellyTempTopic(shellyDevice, 0):    false,
		zigbeeTopic(zigbeeBase, zigbeeName): false,
	}
	if len(c.subscriptions) != len(want) {
		t.Fatalf("subscriptions = %v, want exactly %d topics", c.subscriptions, len(want))
	}
	for _, topic := range c.subscriptions {
		if _, ok := want[topic]; !ok {
			t.Errorf("unexpected subscription %q", topic)
		}
		want[topic] = true
	}
	for topic, seen := range want {
		if !seen {
			t.Errorf("missing subscription %q", topic)
		}
	}
}

func TestRelayPayload(t *testing.T) {
	// B9: on carries the lease in seconds; off is plain.
	if got := relayPayload(true, 900); got != "on,900" {
		t.Errorf("on payload = %q, want %q", got, "on,900")
	}
	if got := relayPayload(false, 900); got != "off" {
		t.Errorf("off payload = %q, want %q", got, "off")
	}
	c := New(testConfig(config.Celsius), nil)
	if c.leaseSeconds != 900 {
		t.Errorf("leaseSeconds = %d, want 900 (default 15m lease)", c.leaseSeconds)
	}
}

func TestParseShellyTemperature(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		want    float64
		ok      bool
	}{
		{"example from the spec", `{"id":0,"tC":20.4,"tF":68.7}`, 20.4, true},
		{"negative", `{"id":0,"tC":-5.5}`, -5.5, true},
		{"tC null", `{"id":100,"tC":null,"tF":null}`, 0, false},
		{"errors present", `{"id":100,"tC":null,"tF":null,"errors":["read"]}`, 0, false},
		{"errors present with a value", `{"tC":20.4,"errors":[]}`, 0, false},
		{"tC missing", `{"id":0}`, 0, false},
		{"tC a string", `{"tC":"20.4"}`, 0, false},
		{"not JSON", `nonsense`, 0, false},
		{"empty", ``, 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseShellyTemperature([]byte(tc.payload))
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if ok && got != tc.want {
				t.Errorf("value = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestParseZigbeeTemperature(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		want    float64
		ok      bool
	}{
		{"example from the spec", `{"temperature":20.4,"humidity":48.2,"battery":95,"linkquality":120}`, 20.4, true},
		{"negative", `{"temperature":-10.25}`, -10.25, true},
		{"temperature missing", `{"humidity":48.2,"battery":95}`, 0, false},
		{"temperature null", `{"temperature":null}`, 0, false},
		{"temperature a string", `{"temperature":"20.4"}`, 0, false},
		{"not JSON", `nonsense`, 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseZigbeeTemperature([]byte(tc.payload))
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if ok && got != tc.want {
				t.Errorf("value = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestParseRelayOutput(t *testing.T) {
	tests := []struct {
		payload string
		want    bool
		ok      bool
	}{
		{`{"id":0,"source":"timer","output":true,"temperature":{"tC":41.2,"tF":106.2}}`, true, true},
		{`{"output":false}`, false, true},
		{`{"output":null}`, false, false},
		{`{"id":0}`, false, false},
		{`nonsense`, false, false},
	}
	for _, tc := range tests {
		got, ok := parseRelayOutput([]byte(tc.payload))
		if ok != tc.ok || (ok && got != tc.want) {
			t.Errorf("parseRelayOutput(%q) = %v, %v; want %v, %v",
				tc.payload, got, ok, tc.want, tc.ok)
		}
	}
}

func TestParseOnline(t *testing.T) {
	tests := []struct {
		payload string
		want    bool
		ok      bool
	}{
		{"true", true, true},
		{"false", false, true},
		{" true\n", true, true},
		{"", false, false},
		{"1", false, false},
		{"nonsense", false, false},
	}
	for _, tc := range tests {
		got, ok := parseOnline([]byte(tc.payload))
		if ok != tc.ok || (ok && got != tc.want) {
			t.Errorf("parseOnline(%q) = %v, %v; want %v, %v",
				tc.payload, got, ok, tc.want, tc.ok)
		}
	}
}

func TestSensorReadings(t *testing.T) {
	c, _, _ := newTestClient(t, config.Celsius)

	c.onMessage(nil, fakeMessage{
		topic: shellyTempTopic(shellyDevice, 0), payload: `{"id":0,"tC":20.4,"tF":68.7}`,
	})
	e := expectEvent(t, c, Reading)
	if e.Sensor != "shelly:"+shellyDevice+":0" || e.Value != 20.4 {
		t.Errorf("reading = %+v, want sensor shelly:%s:0 value 20.4", e, shellyDevice)
	}

	c.onMessage(nil, fakeMessage{
		topic: zigbeeTopic(zigbeeBase, zigbeeName), payload: `{"temperature":19.75,"battery":95}`,
	})
	e = expectEvent(t, c, Reading)
	if e.Sensor != "zigbee:"+zigbeeName || e.Value != 19.75 {
		t.Errorf("reading = %+v, want sensor zigbee:%s value 19.75", e, zigbeeName)
	}
}

func TestInvalidReadingsAreIgnored(t *testing.T) {
	c, _, _ := newTestClient(t, config.Celsius)
	topic := shellyTempTopic(shellyDevice, 0)
	for _, payload := range []string{
		`{"tC":null,"errors":["read"]}`, // no value
		`{"tC":20.4,"errors":[]}`,       // errors present
		`{"tC":"hot"}`,                  // not a number
		`nonsense`,                      // not JSON
		`{"tC":-40.1}`,                  // below the range
		`{"tC":85.1}`,                   // above the range
	} {
		c.onMessage(nil, fakeMessage{topic: topic, payload: payload})
		expectNoEvent(t, c)
	}
	// F6.AC2: heatctl keeps running: a valid reading afterwards still emits.
	c.onMessage(nil, fakeMessage{topic: topic, payload: `{"tC":21.0}`})
	expectEvent(t, c, Reading)
}

func TestReadingRangeBoundsAndConversion(t *testing.T) {
	// The bounds themselves are valid (R3: outside −40 to 85 is ignored).
	c, _, _ := newTestClient(t, config.Celsius)
	topic := shellyTempTopic(shellyDevice, 0)
	for _, payload := range []string{`{"tC":-40}`, `{"tC":85}`, `{"tC":20.45}`} {
		c.onMessage(nil, fakeMessage{topic: topic, payload: payload})
		expectEvent(t, c, Reading)
	}

	// With unit F each valid reading is converted as it arrives (B1).
	f, _, _ := newTestClient(t, config.Fahrenheit)
	f.onMessage(nil, fakeMessage{topic: topic, payload: `{"tC":20}`})
	e := expectEvent(t, f, Reading)
	if math.Abs(e.Value-68.0) > 1e-9 {
		t.Errorf("converted reading = %v, want 68", e.Value)
	}
	// The range check happens before any conversion (R3): 85.1 °C is outside
	// the range even though 185.18 °F would look in range in °F terms.
	f.onMessage(nil, fakeMessage{topic: topic, payload: `{"tC":85.1}`})
	expectNoEvent(t, f)
}

func TestRetainedSensorMessagesAreDropped(t *testing.T) {
	// F6.AC7: a retained reading has an unknown age and is not a reading.
	c, _, _ := newTestClient(t, config.Celsius)
	c.onMessage(nil, fakeMessage{
		topic: shellyTempTopic(shellyDevice, 0), payload: `{"tC":20.4}`, retained: true,
	})
	c.onMessage(nil, fakeMessage{
		topic: zigbeeTopic(zigbeeBase, zigbeeName), payload: `{"temperature":20.4}`, retained: true,
	})
	expectNoEvent(t, c)
	// The same message not retained is a reading.
	c.onMessage(nil, fakeMessage{
		topic: shellyTempTopic(shellyDevice, 0), payload: `{"tC":20.4}`,
	})
	expectEvent(t, c, Reading)
}

func TestRelayStatusAndOnline(t *testing.T) {
	c, _, _ := newTestClient(t, config.Celsius)
	statusTopic := relayStatusTopic(relayDevice, 0)

	c.onMessage(nil, fakeMessage{
		topic: statusTopic, payload: `{"id":0,"source":"timer","output":true}`,
	})
	e := expectEvent(t, c, RelayState)
	if e.Zone != "ground" || !e.On {
		t.Errorf("relay state = %+v, want zone ground on", e)
	}

	// A retained relay status is accepted: only sensor readings are dropped.
	c.onMessage(nil, fakeMessage{topic: statusTopic, payload: `{"output":false}`, retained: true})
	e = expectEvent(t, c, RelayState)
	if e.Zone != "ground" || e.On {
		t.Errorf("retained relay state = %+v, want zone ground off", e)
	}

	// The online topic is shared by both zones of the device: each gets an event.
	c.onMessage(nil, fakeMessage{topic: relayOnlineTopic(relayDevice), payload: "false"})
	for _, zone := range []string{"ground", "upstairs"} {
		e = expectEvent(t, c, RelayOnline)
		if e.Zone != zone || e.On {
			t.Errorf("availability = %+v, want zone %s offline", e, zone)
		}
	}
}

func TestMalformedDevicePayloadsAreIgnored(t *testing.T) {
	c, log, w := newTestClient(t, config.Celsius)
	c.onMessage(nil, fakeMessage{topic: relayStatusTopic(relayDevice, 0), payload: `nonsense`})
	c.onMessage(nil, fakeMessage{topic: relayOnlineTopic(relayDevice), payload: `maybe`})
	c.onMessage(nil, fakeMessage{topic: shellyTempTopic(shellyDevice, 0), payload: `{`})
	expectNoEvent(t, c)
	flushLog(log, w)
	if n := strings.Count(w.String(), `"event":"payload_ignored"`); n != 3 {
		t.Errorf("payload_ignored lines = %d, want 3:\n%s", n, w.String())
	}
}

func TestUnknownTopicsAreIgnored(t *testing.T) {
	c, _, _ := newTestClient(t, config.Celsius)
	c.onMessage(nil, fakeMessage{topic: shellyTempTopic(shellyDevice, 9), payload: `{"tC":20}`})
	c.onMessage(nil, fakeMessage{topic: zigbeeTopic(zigbeeBase, "other-sensor"), payload: `{"temperature":20}`})
	c.onMessage(nil, fakeMessage{topic: "tele/whatever", payload: `{"tC":20}`})
	expectNoEvent(t, c)
}

func TestSetRelayWithoutConnection(t *testing.T) {
	// SetRelay before any connect must not panic or block; the command is
	// lost (R2: nothing is kept for the relay) and logged.
	c, log, w := newTestClient(t, config.Celsius)
	c.SetRelay("ground", true)
	c.SetRelay("ground", false)
	c.SetRelay("no-such-zone", true) // unknown zone: nothing happens
	flushLog(log, w)
	if !strings.Contains(w.String(), `"event":"error"`) {
		t.Errorf("log does not report the lost command:\n%s", w.String())
	}
}

func TestCloseWithoutConnection(t *testing.T) {
	c, _, _ := newTestClient(t, config.Celsius)
	c.Close(time.Second)
	c.Close(time.Second) // safe to call more than once
	expectNoEvent(t, c)
}

func TestStartStopsWithClose(t *testing.T) {
	// Start against a broker that is not there: it retries in the background,
	// Close stops it, and nothing panics or emits an event.
	c, log, w := newTestClient(t, config.Celsius)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	time.Sleep(50 * time.Millisecond)
	c.Close(time.Second)
	expectNoEvent(t, c)
	flushLog(log, w)
	if !strings.Contains(w.String(), `"event":"error"`) &&
		!strings.Contains(w.String(), `"event":"mqtt_connected"`) {
		t.Errorf("log says nothing about the connect attempts:\n%s", w.String())
	}
}

func TestStartStopsWithContext(t *testing.T) {
	c, _, _ := newTestClient(t, config.Celsius)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Start(ctx) // ctx already done: the loop must return at once
	time.Sleep(50 * time.Millisecond)
	expectNoEvent(t, c)
}
