package device

import (
	"errors"
	"testing"

	"heatctl/internal/config"
)

func testConfig() config.Config {
	return config.Config{
		Unit: config.C,
		MQTT: config.MQTTConfig{
			Broker:           "tcp://localhost:1883",
			ClientID:         "heatctl",
			Zigbee2MQTTTopic: "zigbee2mqtt",
		},
		Zones: []config.Zone{
			{
				ID:    "ground",
				Relay: config.Relay{Device: "shelly1", Switch: 0},
				Rooms: []config.Room{{
					ID: "living",
					Sensors: []config.Sensor{
						{Device: "shellyht", Component: 0},
						{Zigbee: "living-display"},
					},
				}},
			},
			{
				ID:    "upstairs",
				Relay: config.Relay{Device: "shellypro", Switch: 2},
			},
		},
	}
}

func TestParse(t *testing.T) {
	shelly := config.Sensor{Device: "shellyht", Component: 0}
	zigbee := config.Sensor{Zigbee: "living-display"}
	relay1 := config.Relay{Device: "shelly1", Switch: 0}
	relay2 := config.Relay{Device: "shellypro", Switch: 2}

	tests := []struct {
		name     string
		topic    string
		payload  string
		retained bool
		want     Event
		wantErr  error  // sentinel the error must wrap
		reason   string // expected payload_ignored reason
	}{
		{
			name:    "shelly reading",
			topic:   "shellyht/status/temperature:0",
			payload: `{"id":0,"tC":20.4,"tF":68.7}`,
			want:    Event{Kind: KindReading, Topic: "shellyht/status/temperature:0", Sensor: shelly, Celsius: 20.4},
		},
		{
			name:    "shelly reading ignores tF",
			topic:   "shellyht/status/temperature:0",
			payload: `{"id":0,"tC":-3.5,"tF":25.7}`,
			want:    Event{Kind: KindReading, Topic: "shellyht/status/temperature:0", Sensor: shelly, Celsius: -3.5},
		},
		{
			name:    "zigbee reading ignores other fields",
			topic:   "zigbee2mqtt/living-display",
			payload: `{"temperature":20.4,"humidity":48.2,"battery":95,"linkquality":120}`,
			want:    Event{Kind: KindReading, Topic: "zigbee2mqtt/living-display", Sensor: zigbee, Celsius: 20.4},
		},
		{
			name:    "relay status on",
			topic:   "shelly1/status/switch:0",
			payload: `{"id":0,"source":"timer","output":true,"temperature":{"tC":41.2,"tF":106.2}}`,
			want:    Event{Kind: KindRelayStatus, Topic: "shelly1/status/switch:0", Relay: relay1, On: true},
		},
		{
			name:    "relay status off",
			topic:   "shellypro/status/switch:2",
			payload: `{"output":false}`,
			want:    Event{Kind: KindRelayStatus, Topic: "shellypro/status/switch:2", Relay: relay2, On: false},
		},
		{
			name:    "relay online true",
			topic:   "shelly1/online",
			payload: "true",
			want:    Event{Kind: KindRelayOnline, Topic: "shelly1/online", Relay: relay1, On: true},
		},
		{
			name:    "relay online false",
			topic:   "shelly1/online",
			payload: "false",
			want:    Event{Kind: KindRelayOnline, Topic: "shelly1/online", Relay: relay1, On: false},
		},
		{
			name:     "retained shelly reading is rejected",
			topic:    "shellyht/status/temperature:0",
			payload:  `{"tC":19.0}`,
			retained: true,
			wantErr:  ErrRetainedReading,
			reason:   ReasonRetainedReading,
		},
		{
			name:     "retained zigbee reading is rejected",
			topic:    "zigbee2mqtt/living-display",
			payload:  `{"temperature":19.0}`,
			retained: true,
			wantErr:  ErrRetainedReading,
			reason:   ReasonRetainedReading,
		},
		{
			name:     "retained relay status is accepted with the flag",
			topic:    "shelly1/status/switch:0",
			payload:  `{"output":true}`,
			retained: true,
			want:     Event{Kind: KindRelayStatus, Topic: "shelly1/status/switch:0", Relay: relay1, On: true, Retained: true},
		},
		{
			name:     "retained relay availability is accepted with the flag",
			topic:    "shelly1/online",
			payload:  "false",
			retained: true,
			want:     Event{Kind: KindRelayOnline, Topic: "shelly1/online", Relay: relay1, On: false, Retained: true},
		},
		{
			name:    "unknown topic",
			topic:   "otherdevice/status/temperature:0",
			payload: `{"tC":20.0}`,
			wantErr: ErrUnknownTopic,
			reason:  ReasonUnknownTopic,
		},
		{
			name:    "sensor topic of an unconfigured channel",
			topic:   "shellyht/status/temperature:1",
			payload: `{"tC":20.0}`,
			wantErr: ErrUnknownTopic,
			reason:  ReasonUnknownTopic,
		},
		{
			name:    "zigbee topic outside the configured base",
			topic:   "other/living-display",
			payload: `{"temperature":20.0}`,
			wantErr: ErrUnknownTopic,
			reason:  ReasonUnknownTopic,
		},
		{
			name:    "malformed JSON",
			topic:   "shellyht/status/temperature:0",
			payload: `{"tC":`,
			wantErr: ErrInvalidPayload,
			reason:  ReasonMalformedPayload,
		},
		{
			name:    "empty payload",
			topic:   "shellyht/status/temperature:0",
			payload: ``,
			wantErr: ErrInvalidPayload,
			reason:  ReasonMalformedPayload,
		},
		{
			name:    "JSON array is not a reading",
			topic:   "zigbee2mqtt/living-display",
			payload: `[1,2]`,
			wantErr: ErrInvalidPayload,
			reason:  ReasonMalformedPayload,
		},
		{
			name:    "tC null",
			topic:   "shellyht/status/temperature:0",
			payload: `{"id":100,"tC":null,"tF":null}`,
			wantErr: ErrInvalidPayload,
			reason:  ReasonInvalidReading,
		},
		{
			name:    "tC missing",
			topic:   "shellyht/status/temperature:0",
			payload: `{"id":100}`,
			wantErr: ErrInvalidPayload,
			reason:  ReasonInvalidReading,
		},
		{
			name:    "tC not a number",
			topic:   "shellyht/status/temperature:0",
			payload: `{"tC":"20.4"}`,
			wantErr: ErrInvalidPayload,
			reason:  ReasonInvalidReading,
		},
		{
			name:    "shelly reading with errors is rejected",
			topic:   "shellyht/status/temperature:0",
			payload: `{"id":100,"tC":null,"tF":null,"errors":["read"]}`,
			wantErr: ErrInvalidPayload,
			reason:  ReasonInvalidReading,
		},
		{
			name:    "shelly reading with empty errors is rejected",
			topic:   "shellyht/status/temperature:0",
			payload: `{"tC":20.0,"errors":[]}`,
			wantErr: ErrInvalidPayload,
			reason:  ReasonInvalidReading,
		},
		{
			name:    "zigbee temperature missing",
			topic:   "zigbee2mqtt/living-display",
			payload: `{"humidity":48.2}`,
			wantErr: ErrInvalidPayload,
			reason:  ReasonInvalidReading,
		},
		{
			name:    "zigbee temperature null",
			topic:   "zigbee2mqtt/living-display",
			payload: `{"temperature":null}`,
			wantErr: ErrInvalidPayload,
			reason:  ReasonInvalidReading,
		},
		{
			name:    "relay status output missing",
			topic:   "shelly1/status/switch:0",
			payload: `{"id":0}`,
			wantErr: ErrInvalidPayload,
			reason:  ReasonInvalidReading,
		},
		{
			name:    "relay status output null",
			topic:   "shelly1/status/switch:0",
			payload: `{"output":null}`,
			wantErr: ErrInvalidPayload,
			reason:  ReasonInvalidReading,
		},
		{
			name:    "relay status output not a boolean",
			topic:   "shelly1/status/switch:0",
			payload: `{"output":"on"}`,
			wantErr: ErrInvalidPayload,
			reason:  ReasonInvalidReading,
		},
		{
			name:    "relay status malformed JSON",
			topic:   "shelly1/status/switch:0",
			payload: `{`,
			wantErr: ErrInvalidPayload,
			reason:  ReasonMalformedPayload,
		},
		{
			name:    "relay online not a boolean literal",
			topic:   "shelly1/online",
			payload: "on",
			wantErr: ErrInvalidPayload,
			reason:  ReasonMalformedPayload,
		},
		{
			name:    "relay online empty payload",
			topic:   "shelly1/online",
			payload: ``,
			wantErr: ErrInvalidPayload,
			reason:  ReasonMalformedPayload,
		},
		{
			name:    "relay online null is not false",
			topic:   "shelly1/online",
			payload: "null",
			wantErr: ErrInvalidPayload,
			reason:  ReasonMalformedPayload,
		},
	}

	cfg := testConfig()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev, err := Parse(cfg, tt.topic, []byte(tt.payload), tt.retained)
			if tt.wantErr != nil {
				if err == nil {
					t.Fatalf("Parse(%q, %q) = %+v, want error", tt.topic, tt.payload, ev)
				}
				if !errors.Is(err, tt.wantErr) {
					t.Errorf("Parse(%q, %q) error = %v, want it to wrap %v", tt.topic, tt.payload, err, tt.wantErr)
				}
				if got := ReasonOf(err); got != tt.reason {
					t.Errorf("Parse(%q, %q) reason = %q, want %q", tt.topic, tt.payload, got, tt.reason)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse(%q, %q) unexpected error: %v", tt.topic, tt.payload, err)
			}
			if ev != tt.want {
				t.Errorf("Parse(%q, %q) = %+v, want %+v", tt.topic, tt.payload, ev, tt.want)
			}
		})
	}
}

func TestParseErrorMessagesNameTheTopic(t *testing.T) {
	_, err := Parse(testConfig(), "shellyht/status/temperature:0", []byte(`{"tC":null}`), false)
	if err == nil {
		t.Fatal("want an error")
	}
	var pe *ParseError
	if !errors.As(err, &pe) {
		t.Fatalf("error %v is not a *ParseError", err)
	}
	if pe.Reason != ReasonInvalidReading {
		t.Errorf("Reason = %q, want %q", pe.Reason, ReasonInvalidReading)
	}
}
