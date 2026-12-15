package devices

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// statusUpdate is the payload that requests a relay's status (SPEC section 5).
const statusUpdate = "status_update"

// The valid range of a sensor reading in °C, checked before any conversion (R3).
const (
	minCelsiusC = -40.0
	maxCelsiusC = 85.0
)

// The topics of SPEC section 5. <device> is the device's MQTT topic prefix,
// <base> the Zigbee2MQTT base topic, <name> the sensor's friendly name.

// relayStatusTopic carries a relay's status JSON.
func relayStatusTopic(device string, switchID int) string {
	return fmt.Sprintf("%s/status/switch:%d", device, switchID)
}

// relayCommandTopic carries relay commands and status requests.
func relayCommandTopic(device string, switchID int) string {
	return fmt.Sprintf("%s/command/switch:%d", device, switchID)
}

// relayOnlineTopic carries the device's availability, "true" or "false".
func relayOnlineTopic(device string) string {
	return device + "/online"
}

// shellyTempTopic carries a Shelly temperature channel's status JSON.
func shellyTempTopic(device string, component int) string {
	return fmt.Sprintf("%s/status/temperature:%d", device, component)
}

// zigbeeTopic carries a Zigbee2MQTT sensor's JSON.
func zigbeeTopic(base, name string) string {
	return base + "/" + name
}

// relayPayload is the wire command for a relay. "on" with a lease makes the
// relay turn itself off after that many seconds unless heatctl renews it
// (B9); commands are never retained (I1).
func relayPayload(on bool, leaseSeconds int) string {
	if on {
		return fmt.Sprintf("on,%d", leaseSeconds)
	}
	return "off"
}

// parseTemperature returns the reading in °C from a device payload.
func parseTemperature(zigbee bool, payload []byte) (float64, bool) {
	if zigbee {
		return parseZigbeeTemperature(payload)
	}
	return parseShellyTemperature(payload)
}

// parseShellyTemperature returns tC from a Shelly status/temperature payload.
// The reading is valid only if tC is a number and errors is absent (B1); tF
// is ignored.
func parseShellyTemperature(payload []byte) (float64, bool) {
	var p struct {
		TC     *float64        `json:"tC"`
		Errors json.RawMessage `json:"errors"` // present on a fault, even empty
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return 0, false
	}
	if p.TC == nil || p.Errors != nil {
		return 0, false
	}
	return *p.TC, true
}

// parseZigbeeTemperature returns temperature from a Zigbee2MQTT payload.
// Other fields, such as humidity, battery or linkquality, are ignored.
func parseZigbeeTemperature(payload []byte) (float64, bool) {
	var p struct {
		Temperature *float64 `json:"temperature"`
	}
	if err := json.Unmarshal(payload, &p); err != nil || p.Temperature == nil {
		return 0, false
	}
	return *p.Temperature, true
}

// parseRelayOutput returns output from a relay status payload.
func parseRelayOutput(payload []byte) (bool, bool) {
	var p struct {
		Output *bool `json:"output"`
	}
	if err := json.Unmarshal(payload, &p); err != nil || p.Output == nil {
		return false, false
	}
	return *p.Output, true
}

// parseOnline parses an availability payload, "true" or "false".
func parseOnline(payload []byte) (bool, bool) {
	switch string(bytes.TrimSpace(payload)) {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}
