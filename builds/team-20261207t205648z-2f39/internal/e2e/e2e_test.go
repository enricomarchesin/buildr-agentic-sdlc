// Package e2e tests the whole heatctl binary against SPEC.md: a real
// process, a minimal in-process MQTT broker and fake Shelly devices. Timings
// are seconds instead of minutes; the behaviour is the same.
package e2e

import (
	"math"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// F4.AC1, F4.AC2, F8.AC1, F6.AC2, F7.AC1, F6.AC5: on at 19.4, kept on at
// 20.4, off at 20.5; one control_cycle line per cycle with the L1 fields; a
// malformed payload is logged and changes nothing; status shows every zone
// and room; the runtime directory holds only the socket.
func TestHeatOnAndOff(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	r := newRelay(b, "shelly-relay")
	p := startHeatctl(t, house(b, "C", fastControl, oneRoom("20.0")), runOpts{})
	waitSubscribed(t, b, livingTopic)

	b.Publish(livingTopic, zigbee(19.4), false)
	eventually(t, 3*time.Second, r.isOn, "relay on at 19.4")
	ev := p.waitCycle(3*time.Second, func(ev map[string]any) bool {
		z := zone(ev, "ground")
		return z != nil && z["desired"] == "on"
	})
	for _, key := range []string{"event", "schema", "ts", "unit", "rooms", "zones"} {
		if _, ok := ev[key]; !ok {
			t.Errorf("control_cycle lacks %q: %v", key, ev)
		}
	}
	if ev["schema"] != float64(1) || ev["unit"] != "C" {
		t.Errorf("schema/unit = %v/%v", ev["schema"], ev["unit"])
	}
	if ts, _ := ev["ts"].(string); !strings.HasSuffix(ts, "Z") {
		t.Errorf("ts %q is not UTC", ts)
	} else if _, err := time.Parse(time.RFC3339, ts); err != nil {
		t.Errorf("ts %q: %v", ts, err)
	}
	lr := room(ev, "living")
	if lr["temperature"] != 19.4 || lr["target"] != 20.0 || lr["demand"] != true {
		t.Errorf("living = %v", lr)
	}
	if rd, _ := lr["readings"].([]any); len(rd) != 1 || rd[0] != 19.4 {
		t.Errorf("readings = %v", lr["readings"])
	}
	if z := zone(ev, "ground"); z["degraded"] != false {
		t.Errorf("ground = %v", z)
	}
	for _, c := range r.sent() {
		if c != "status_update" && !strings.HasPrefix(c, "on,") && c != "off" {
			t.Errorf("unexpected command %q", c)
		}
	}

	// F6.AC2: malformed payloads are logged and change nothing.
	b.Publish(livingTopic, "not json", false)
	b.Publish(livingTopic, `{"temperature":"warm"}`, false)
	b.Publish(livingTopic, zigbee(99), false) // outside −40..85 °C
	eventually(t, 3*time.Second, func() bool { return len(p.named("payload_ignored")) >= 3 }, "payload_ignored events")

	// F7.AC1 and F6.AC5.
	out, code := p.status()
	if code != 0 {
		t.Fatalf("status exit %d: %s", code, out)
	}
	for _, want := range []string{"zone ground", "desired=on", "reported=on", "degraded=false",
		"room living", "temperature=19.4", "target=20", "demand=true"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	entries, err := os.ReadDir(p.dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "heatctl.sock" {
		t.Errorf("runtime directory holds %v, %v", entries, err)
	}

	time.Sleep(1100 * time.Millisecond) // past min_switch_interval
	b.Publish(livingTopic, zigbee(20.4), false)
	never(t, 1500*time.Millisecond, func() bool { return !r.isOn() }, "relay off at 20.4")
	b.Publish(livingTopic, zigbee(20.5), false)
	eventually(t, 3*time.Second, func() bool { return !r.isOn() }, "relay off at 20.5")

	// F8.AC1: every cycle wrote exactly one line, so cycles keep coming on
	// every cycle_interval, at most one per reading and second.
	n := len(p.named("control_cycle"))
	time.Sleep(2500 * time.Millisecond)
	if more := len(p.named("control_cycle")) - n; more < 2 || more > 4 {
		t.Errorf("%d control_cycle lines in 2.5 s with cycle_interval 1s", more)
	}
	if bad := p.named("not_json"); len(bad) > 0 {
		t.Errorf("stdout lines that are not JSON: %v", bad)
	}
}

// F4.AC6: with unit F, target 68.0 and hysteresis 1.0, 19.4 °C turns the
// relay on, 20.5 °C keeps it on, 20.6 °C turns it off.
func TestFahrenheit(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	r := newRelay(b, "shelly-relay")
	p := startHeatctl(t, house(b, "F", fastControl, oneRoom("68.0")), runOpts{})
	waitSubscribed(t, b, livingTopic)

	b.Publish(livingTopic, zigbee(19.4), false)
	eventually(t, 3*time.Second, r.isOn, "relay on at 19.4 °C")
	ev := p.waitCycle(3*time.Second, func(ev map[string]any) bool { return room(ev, "living")["temperature"] != nil })
	if ev["unit"] != "F" {
		t.Errorf("unit = %v", ev["unit"])
	}
	if temp, _ := room(ev, "living")["temperature"].(float64); math.Abs(temp-66.92) > 1e-6 {
		t.Errorf("temperature = %v °F, want 66.92", temp)
	}

	time.Sleep(1100 * time.Millisecond)
	b.Publish(livingTopic, zigbee(20.5), false)
	never(t, 1500*time.Millisecond, func() bool { return !r.isOn() }, "relay off at 20.5 °C")
	b.Publish(livingTopic, zigbee(20.6), false)
	eventually(t, 3*time.Second, func() bool { return !r.isOn() }, "relay off at 20.6 °C")
}

// F6.AC3, F6.AC7: a retained reading on the broker is ignored; with one room
// still without a temperature, no cycle runs and no relay command is sent
// until startup_grace has passed.
func TestStartupGraceAndRetainedReading(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	r := newRelay(b, "shelly-relay")
	bedroomTopic := "shellyht-1/status/temperature:0"
	b.Publish(bedroomTopic, `{"id":0,"tC":15.0,"tF":59.0}`, true)

	control := strings.Replace(fastControl, "startup_grace: 30s", "startup_grace: 3s", 1)
	zones := `
zones:
  - id: ground
    relay: { device: shelly-relay, switch: 0 }
    rooms:
      - id: living
        target: 20
        sensors: [ { zigbee: living } ]
      - id: bedroom
        target: 20
        sensors: [ { device: shellyht-1, component: 0 } ]
`
	p := startHeatctl(t, house(b, "C", control, zones), runOpts{})
	waitSubscribed(t, b, livingTopic)
	b.Publish(livingTopic, zigbee(19.0), false)

	commanded := func() bool {
		for _, c := range r.sent() {
			if c != "status_update" {
				return true
			}
		}
		return false
	}
	never(t, time.Until(p.started.Add(2500*time.Millisecond)), func() bool {
		return commanded() || len(p.named("control_cycle")) > 0
	}, "a control cycle or relay command during startup_grace")

	ev := p.waitCycle(3*time.Second, func(map[string]any) bool { return true })
	if br := room(ev, "bedroom"); br["temperature"] != nil {
		t.Errorf("bedroom temperature %v came from a retained reading", br["temperature"])
	}
	eventually(t, 2*time.Second, r.isOn, "relay on after startup_grace")

	b.Publish(bedroomTopic, `{"id":0,"tC":21.0,"tF":69.8}`, false)
	p.waitCycle(3*time.Second, func(ev map[string]any) bool { return room(ev, "bedroom")["temperature"] == 21.0 })
}

// F5.AC5, F5.AC3: a relay that should be on stays on for longer than
// relay_lease while heatctl runs; after SIGKILL it is off within relay_lease.
func TestLeaseHoldsAndDeadMan(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	r := newRelay(b, "shelly-relay")
	p := startHeatctl(t, house(b, "C", fastControl, oneRoom("20.0")), runOpts{})
	waitSubscribed(t, b, livingTopic)
	b.Publish(livingTopic, zigbee(18.0), false)
	eventually(t, 3*time.Second, r.isOn, "relay on")

	never(t, 7*time.Second, func() bool { return !r.isOn() }, "relay off while heatctl runs (lease 3s)")
	if h := r.history(); len(h) != 1 {
		t.Errorf("relay changed %d times, want once: %v", len(h), h)
	}

	if err := p.signal(syscall.SIGKILL, 2*time.Second); err == nil {
		t.Fatal("SIGKILL: no exit error")
	}
	killed := time.Now()
	eventually(t, 4*time.Second, func() bool { return !r.isOn() }, "relay off after SIGKILL")
	if d := time.Since(killed); d > 3500*time.Millisecond {
		t.Errorf("relay off %s after SIGKILL, lease is 3s", d)
	}
}

// F5.AC6, F6.AC1, R2: the broker goes away while the relay is on: the relay
// is off within relay_lease. The broker comes back: heatctl reconnects,
// resubscribes and re-sends the desired state.
func TestBrokerRestart(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	r := newRelay(b, "shelly-relay")
	p := startHeatctl(t, house(b, "C", fastControl, oneRoom("20.0")), runOpts{})
	waitSubscribed(t, b, livingTopic)
	b.Publish(livingTopic, zigbee(18.0), false)
	eventually(t, 3*time.Second, r.isOn, "relay on")

	b.Stop()
	down := time.Now()
	eventually(t, 4*time.Second, func() bool { return !r.isOn() }, "relay off after broker loss")
	if d := time.Since(down); d > 3500*time.Millisecond {
		t.Errorf("relay off %s after broker loss, lease is 3s", d)
	}
	eventually(t, 3*time.Second, func() bool { return len(p.named("mqtt_disconnected")) > 0 }, "mqtt_disconnected logged")

	b.Start()
	eventually(t, 60*time.Second, r.isOn, "relay on again after the broker is back")
	if !b.Subscribed(livingTopic) {
		t.Error("heatctl did not resubscribe")
	}
	if n := len(p.named("mqtt_connected")); n < 2 {
		t.Errorf("%d mqtt_connected events, want a reconnect", n)
	}
	// Readings flow again after the resubscribe.
	b.Publish(livingTopic, zigbee(18.5), false)
	p.waitCycle(3*time.Second, func(ev map[string]any) bool { return room(ev, "living")["temperature"] == 18.5 })
}

// F6.AC4, R5: SIGTERM turns every relay off, regardless of
// min_switch_interval, and exits 0 within 5 s.
func TestSIGTERM(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	r := newRelay(b, "shelly-relay")
	control := strings.Replace(fastControl, "min_switch_interval: 1s", "min_switch_interval: 1h", 1)
	p := startHeatctl(t, house(b, "C", control, oneRoom("20.0")), runOpts{})
	waitSubscribed(t, b, livingTopic)
	b.Publish(livingTopic, zigbee(18.0), false)
	eventually(t, 3*time.Second, r.isOn, "relay on")

	start := time.Now()
	if err := p.signal(syscall.SIGTERM, 5*time.Second); err != nil {
		t.Fatalf("exit after SIGTERM: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("exit took %s", d)
	}
	if r.isOn() {
		t.Error("relay still on after SIGTERM")
	}
	if _, err := os.Stat(p.socket); !os.IsNotExist(err) {
		t.Errorf("socket left behind: %v", err)
	}
	// F7.AC2: no controller running.
	if out, code := p.status(); code == 0 || !strings.Contains(out, "no controller") {
		t.Errorf("status with no controller: exit %d, %q", code, out)
	}
}

// F6.AC6: killed and restarted with the relay on: a room at 19.0 against a
// target of 20.0 keeps it on after the first cycle; at 20.1, inside the
// band, the relay is commanded off.
func TestRestartDecidesFromScratch(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	r := newRelay(b, "shelly-relay")
	cfg := house(b, "C", fastControl, oneRoom("20.0"))

	turnOnAndKill := func() {
		p := startHeatctl(t, cfg, runOpts{})
		waitSubscribed(t, b, livingTopic)
		b.Publish(livingTopic, zigbee(18.0), false)
		eventually(t, 3*time.Second, r.isOn, "relay on")
		p.signal(syscall.SIGKILL, 2*time.Second)
		b.mu.Lock()
		b.subs = map[string]int{} // the next waitSubscribed sees the new process
		b.mu.Unlock()
	}

	turnOnAndKill()
	p := startHeatctl(t, cfg, runOpts{})
	waitSubscribed(t, b, livingTopic)
	b.Publish(livingTopic, zigbee(19.0), false)
	ev := p.waitCycle(3*time.Second, func(map[string]any) bool { return true })
	if z := zone(ev, "ground"); z["desired"] != "on" {
		t.Errorf("first cycle at 19.0: %v", z)
	}
	never(t, time.Second, func() bool { return !r.isOn() }, "relay off at 19.0 after restart")
	p.signal(syscall.SIGKILL, 2*time.Second)

	turnOnAndKill()
	p = startHeatctl(t, cfg, runOpts{})
	waitSubscribed(t, b, livingTopic)
	b.Publish(livingTopic, zigbee(20.1), false)
	ev = p.waitCycle(3*time.Second, func(map[string]any) bool { return true })
	if z := zone(ev, "ground"); z["desired"] != "off" {
		t.Errorf("first cycle at 20.1: %v", z)
	}
	eventually(t, time.Second, func() bool { return !r.isOn() }, "relay commanded off at 20.1")
}

// F5.AC2, B8: a relay that does not report the commanded state within
// confirm_timeout gets the command again, and the mismatch is logged.
func TestConfirmResend(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	r := newRelay(b, "shelly-relay")
	// A long lease, so that no renewal comes before the confirmation.
	control := strings.Replace(fastControl, "relay_lease: 3s", "relay_lease: 1m", 1)
	p := startHeatctl(t, house(b, "C", control, oneRoom("20.0")), runOpts{})
	waitSubscribed(t, b, livingTopic)
	eventually(t, 3*time.Second, func() bool { return len(r.sent()) > 0 }, "status_update")
	r.mu.Lock()
	r.mute = 1 // the first command is lost
	r.mu.Unlock()

	b.Publish(livingTopic, zigbee(18.0), false)
	eventually(t, 5*time.Second, r.isOn, "relay on after the re-send")
	if len(p.named("relay_mismatch")) == 0 {
		t.Error("no relay_mismatch logged")
	}
}

// F5.AC4, F4.AC4: a relay reported offline makes its zone degraded; every
// sensor gone stale turns the relay off and degrades the zone.
func TestDegraded(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	r := newRelay(b, "shelly-relay")
	control := strings.Replace(fastControl, "stale_after: 1m", "stale_after: 2s", 1)
	p := startHeatctl(t, house(b, "C", control, oneRoom("20.0")), runOpts{})
	waitSubscribed(t, b, livingTopic)
	b.Publish(livingTopic, zigbee(18.0), false)
	eventually(t, 3*time.Second, r.isOn, "relay on")

	// Offline.
	b.Publish("shelly-relay/online", "false", true)
	p.waitCycle(3*time.Second, func(ev map[string]any) bool { return zone(ev, "ground")["degraded"] == true })
	if out, _ := p.status(); !strings.Contains(out, "degraded=true") {
		t.Errorf("status while offline:\n%s", out)
	}
	b.Publish("shelly-relay/online", "true", true)
	b.Publish(livingTopic, zigbee(18.0), false)
	time.Sleep(1100 * time.Millisecond) // past min_switch_interval
	b.Publish(livingTopic, zigbee(18.0), false)
	eventually(t, 3*time.Second, r.isOn, "relay on again once online")

	// Stale: no more readings.
	eventually(t, 5*time.Second, func() bool { return !r.isOn() }, "relay off once the sensor is stale")
	ev := p.waitCycle(3*time.Second, func(ev map[string]any) bool { return room(ev, "living")["temperature"] == nil })
	if z := zone(ev, "ground"); z["degraded"] != true || z["desired"] != "off" {
		t.Errorf("zone with every sensor stale: %v", z)
	}
	if out, _ := p.status(); !strings.Contains(out, "degraded=true") || !strings.Contains(out, "temperature=none") {
		t.Errorf("status with stale sensors:\n%s", out)
	}
	if len(p.named("sensor_stale")) == 0 {
		t.Error("no sensor_stale logged")
	}
}

// F8.AC2, L3: with standard output closed, relay decisions are unchanged.
func TestClosedStdout(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	r := newRelay(b, "shelly-relay")
	p := startHeatctl(t, house(b, "C", fastControl, oneRoom("20.0")), runOpts{closedStdout: true})
	waitSubscribed(t, b, livingTopic)
	b.Publish(livingTopic, zigbee(19.4), false)
	eventually(t, 3*time.Second, r.isOn, "relay on at 19.4")
	time.Sleep(1100 * time.Millisecond)
	b.Publish(livingTopic, zigbee(20.5), false)
	eventually(t, 3*time.Second, func() bool { return !r.isOn() }, "relay off at 20.5")
	if err := p.signal(syscall.SIGTERM, 5*time.Second); err != nil {
		t.Errorf("exit after SIGTERM: %v", err)
	}
}

// X2: an invalid configuration given to run prints the errors and exits
// non-zero without connecting to the broker.
func TestRunInvalidConfig(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	cfg := house(b, "C", "control:\n  hysteresis: -1\n", oneRoom("30"))
	p := startHeatctl(t, cfg, runOpts{})
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Fatal("run with an invalid configuration did not exit")
	}
	if p.err == nil {
		t.Error("run with an invalid configuration exited 0")
	}
	if n := b.Connects(); n != 0 {
		t.Errorf("%d connections to the broker", n)
	}
}
