package app_test

// Black-box tests for the assembled heatctl binary. The broker below speaks
// real MQTT 3.1.1 packets on loopback; no external broker or network service
// is needed. Simulated relays apply on,<seconds> leases and publish status.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	commandTopic = "relay/command/switch:0"
	statusTopic  = "relay/status/switch:0"
	onlineTopic  = "relay/online"
	sensorTopic  = "zigbee2mqtt/living"
)

type packet struct {
	header byte
	body   []byte
}

type publication struct {
	topic   string
	payload string
	qos     byte
	retain  bool
	at      time.Time
}

type connection struct {
	conn net.Conn
	id   int
}

// testBroker is a small single-client MQTT broker. It records commands and
// subscriptions, can retain messages and drop the connection, and relays
// sensor/status publications to the connected controller.
type testBroker struct {
	t  *testing.T
	ln net.Listener

	mu           sync.Mutex
	conn         net.Conn
	connID       int
	accepting    bool
	publications []publication
	subs         map[string]bool
	retained     map[string]publication
	online       bool
	output       bool
	leaseUntil   time.Time
	confirm      bool
	disconnects  int

	wake chan struct{}
}

func newTestBroker(t *testing.T) *testBroker {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &testBroker{
		t: t, ln: ln, accepting: true, subs: map[string]bool{},
		retained: map[string]publication{}, wake: make(chan struct{}, 1),
		online: true, confirm: true,
	}
	go b.acceptLoop()
	t.Cleanup(b.close)
	return b
}

func (b *testBroker) url() string { return "tcp://" + b.ln.Addr().String() }

func (b *testBroker) acceptLoop() {
	for {
		conn, err := b.ln.Accept()
		if err != nil {
			return
		}
		b.mu.Lock()
		if !b.accepting {
			b.mu.Unlock()
			_ = conn.Close()
			continue
		}
		b.connID++
		id := b.connID
		b.conn = conn
		b.mu.Unlock()
		go b.serve(connection{conn: conn, id: id})
	}
}

func (b *testBroker) serve(c connection) {
	defer func() {
		_ = c.conn.Close()
		b.mu.Lock()
		if b.conn == c.conn {
			b.conn = nil
		}
		b.mu.Unlock()
	}()
	r := bufio.NewReader(c.conn)
	for {
		p, err := readMQTTPacket(r)
		if err != nil {
			return
		}
		switch p.header >> 4 {
		case 1: // CONNECT
			if !writePacket(c.conn, packet{header: 0x20, body: []byte{0, 0}}) {
				return
			}
		case 8: // SUBSCRIBE
			pid, topics := parseSubscribePacket(p.body)
			b.mu.Lock()
			for _, topic := range topics {
				b.subs[topic] = true
			}
			var retained []publication
			for _, topic := range topics {
				if m, ok := b.retained[topic]; ok {
					retained = append(retained, m)
				}
			}
			b.mu.Unlock()
			ack := []byte{byte(pid >> 8), byte(pid)}
			for range topics {
				ack = append(ack, 1)
			}
			if !writePacket(c.conn, packet{header: 0x90, body: ack}) {
				return
			}
			for _, m := range retained {
				if !writePacket(c.conn, makePublish(m.topic, m.payload, 0, true)) {
					return
				}
			}
		case 3: // PUBLISH
			qos := (p.header >> 1) & 3
			topic, payload, pid := parsePublishPacket(p.body, qos)
			b.mu.Lock()
			b.publications = append(b.publications, publication{topic: topic, payload: payload, qos: qos, retain: p.header&1 != 0, at: time.Now()})
			b.mu.Unlock()
			if qos == 1 && !writePacket(c.conn, packet{header: 0x40, body: []byte{byte(pid >> 8), byte(pid)}}) {
				return
			}
			if topic == commandTopic {
				b.command(payload)
			}
		case 12: // PINGREQ
			if !writePacket(c.conn, packet{header: 0xd0}) {
				return
			}
		case 14: // DISCONNECT
			return
		}
	}
}

func (b *testBroker) command(payload string) {
	b.mu.Lock()
	if !b.confirm {
		b.mu.Unlock()
		return
	}
	switch {
	case payload == "off":
		b.output = false
		b.leaseUntil = time.Time{}
	case strings.HasPrefix(payload, "on,"):
		seconds, err := strconv.Atoi(strings.TrimPrefix(payload, "on,"))
		if err != nil || seconds < 1 {
			b.mu.Unlock()
			return
		}
		b.output = true
		b.leaseUntil = time.Now().Add(time.Duration(seconds) * time.Second)
	default: // status_update
		b.mu.Unlock()
		b.publish(statusTopic, fmt.Sprintf(`{"output":%t}`, b.relayOutput()), false)
		return
	}
	output := b.output
	b.mu.Unlock()
	b.publish(statusTopic, fmt.Sprintf(`{"output":%t}`, output), false)
}

func (b *testBroker) relayOutput() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.output && !b.leaseUntil.IsZero() && !time.Now().Before(b.leaseUntil) {
		b.output = false
	}
	return b.output
}

func (b *testBroker) publish(topic, payload string, retain bool) {
	b.mu.Lock()
	conn := b.conn
	if retain {
		b.retained[topic] = publication{topic: topic, payload: payload, retain: true}
	} else {
		delete(b.retained, topic)
	}
	b.mu.Unlock()
	if conn != nil {
		_ = writePacket(conn, makePublish(topic, payload, 0, retain))
	}
}

func (b *testBroker) drop() {
	b.mu.Lock()
	conn := b.conn
	b.conn = nil
	b.disconnects++
	b.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func (b *testBroker) stopAccepting() {
	b.mu.Lock()
	b.accepting = false
	b.mu.Unlock()
	b.drop()
}

func (b *testBroker) startAccepting() {
	b.mu.Lock()
	b.accepting = true
	b.mu.Unlock()
}

func (b *testBroker) close() {
	_ = b.ln.Close()
	b.drop()
}

func (b *testBroker) commands() []publication {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []publication
	for _, p := range b.publications {
		if p.topic == commandTopic && p.payload != "status_update" {
			out = append(out, p)
		}
	}
	return out
}

func (b *testBroker) waitCommand(t *testing.T, payload string, count int) publication {
	t.Helper()
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		commands := b.commands()
		matched := 0
		for _, command := range commands {
			if command.payload == payload {
				matched++
				if matched == count {
					return command
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for command %q (wanted at least %d commands); got %v", payload, count, commandPayloads(b.commands()))
	return publication{}
}

func (b *testBroker) waitPublications(t *testing.T, topic, payload string, count int) {
	t.Helper()
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		n := 0
		for _, p := range b.publications {
			if p.topic == topic && p.payload == payload {
				n++
			}
		}
		b.mu.Unlock()
		if n >= count {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d publications of %s %q", count, topic, payload)
}

func commandPayloads(commands []publication) []string {
	out := make([]string, len(commands))
	for i, c := range commands {
		out[i] = c.payload
	}
	return out
}

type runningCLI struct {
	cmd    *exec.Cmd
	stdout *lockedBuffer
	stderr *lockedBuffer
	dir    string
	done   chan error
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

var binaryOnce sync.Once
var binaryPath string
var binaryErr error

func heatctlBinary(t *testing.T) string {
	t.Helper()
	binaryOnce.Do(func() {
		dir, err := os.MkdirTemp("", "heatctl-e2e-bin-")
		if err != nil {
			binaryErr = err
			return
		}
		binaryPath = filepath.Join(dir, "heatctl")
		cmd := exec.Command("go", "build", "-o", binaryPath, "../../cmd/heatctl")
		if output, err := cmd.CombinedOutput(); err != nil {
			binaryErr = fmt.Errorf("build: %w: %s", err, output)
		}
	})
	if binaryErr != nil {
		t.Fatal(binaryErr)
	}
	return binaryPath
}

type e2eTiming struct {
	cycle, stale, minSwitch, lease, grace, confirm string
}

func defaultE2ETiming() e2eTiming {
	return e2eTiming{cycle: "1s", stale: "30s", minSwitch: "400ms", lease: "2s", grace: "5s", confirm: "250ms"}
}

func writeConfig(t *testing.T, broker string, timing e2eTiming) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "heat.yaml")
	text := fmt.Sprintf(`unit: C
mqtt:
  broker: %s
control:
  cycle_interval: %s
  stale_after: %s
  min_switch_interval: %s
  relay_lease: %s
  startup_grace: %s
  confirm_timeout: %s
zones:
  - id: ground
    relay: { device: relay, switch: 0 }
    rooms:
      - id: living
        target: 20
        sensors:
          - { zigbee: living }
`, broker, timing.cycle, timing.stale, timing.minSwitch, timing.lease, timing.grace, timing.confirm)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func startCLI(t *testing.T, configPath string, closedStdout bool) *runningCLI {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command(heatctlBinary(t), "run", "--config", configPath, "--runtime-dir", dir)
	r := &runningCLI{cmd: cmd, stdout: &lockedBuffer{}, stderr: &lockedBuffer{}, dir: dir, done: make(chan error, 1)}
	if closedStdout {
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		_ = read.Close() // every write gets EPIPE; main must ignore SIGPIPE
		cmd.Stdout = write
		t.Cleanup(func() { _ = write.Close() })
	} else {
		cmd.Stdout = r.stdout
	}
	cmd.Stderr = r.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			<-r.done
		}
	})
	go func() { r.done <- cmd.Wait() }()
	return r
}

func (r *runningCLI) signal(t *testing.T, sig os.Signal) {
	t.Helper()
	if err := r.cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
}

func (r *runningCLI) waitExit(t *testing.T, want int) {
	t.Helper()
	select {
	case err := <-r.done:
		code := 0
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatalf("wait: %v", err)
			}
			code = exit.ExitCode()
		}
		if code != want {
			t.Fatalf("exit = %d, want %d; stderr=%s stdout=%s", code, want, r.stderr.String(), r.stdout.String())
		}
	case <-time.After(5 * time.Second):
		_ = r.cmd.Process.Kill()
		t.Fatal("process did not exit within 5 seconds")
	}
}

func (r *runningCLI) status(t *testing.T) map[string]any {
	t.Helper()
	cmd := exec.Command(heatctlBinary(t), "status", "--runtime-dir", r.dir)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	var value map[string]any
	if err := json.Unmarshal(out, &value); err != nil {
		t.Fatalf("status JSON: %v: %s", err, out)
	}
	return value
}

func (r *runningCLI) events(t *testing.T, name string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(r.stdout.String()), "\n") {
		if line == "" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("invalid JSON line %q: %v", line, err)
		}
		if name == "" || event["event"] == name {
			out = append(out, event)
		}
	}
	return out
}

func (r *runningCLI) waitEvents(t *testing.T, name string, count int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		events := r.events(t, name)
		if len(events) >= count {
			return events
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d %s events; stdout=%s stderr=%s", count, name, r.stdout.String(), r.stderr.String())
	return nil
}

func TestE2EStartupRetainedInputControlAndStatus(t *testing.T) {
	broker := newTestBroker(t)
	broker.publish(sensorTopic, `{"temperature":19}`, true)
	broker.publish(statusTopic, `{"output":true}`, true)
	broker.publish(onlineTopic, "true", true)
	config := writeConfig(t, broker.url(), defaultE2ETiming())
	controller := startCLI(t, config, false)

	// Subscription is answered with retained data, but none of it is fresh
	// state: no cycle or on/off command and no retained availability online.
	broker.waitPublications(t, commandTopic, "status_update", 1)
	time.Sleep(150 * time.Millisecond)
	if got := len(controller.events(t, "control_cycle")); got != 0 {
		t.Fatalf("retained input opened startup gate: %d cycles", got)
	}
	if got := len(broker.commands()); got != 0 {
		t.Fatalf("retained input caused relay commands: %v", commandPayloads(broker.commands()))
	}
	ignored := controller.waitEvents(t, "payload_ignored", 1)
	if ignored[0]["reason"] != "retained_reading" || ignored[0]["topic"] != sensorTopic {
		t.Fatalf("retained reading log = %v", ignored[0])
	}

	// A post-start reading opens readiness, produces exactly one cycle, and
	// turns the relay on. The retained report itself was ignored; the status
	// request may subsequently obtain a fresh off report from the relay.
	broker.publish(sensorTopic, `{"temperature":19}`, false)
	controller.waitEvents(t, "control_cycle", 1)
	broker.waitCommand(t, "on,2", 1)
	cycle := controller.events(t, "control_cycle")[0]
	room := cycle["rooms"].([]any)[0].(map[string]any)
	if room["temperature"] != 19.0 || room["demand"] != true {
		t.Fatalf("first cycle room = %v", room)
	}
	zone := cycle["zones"].([]any)[0].(map[string]any)
	if zone["reported"] != "off" || zone["degraded"] != false {
		t.Fatalf("fresh status response was not used: %v", zone)
	}

	status := controller.status(t)
	if status["unit"] != "C" || len(status["zones"].([]any)) != 1 || len(status["rooms"].([]any)) != 1 {
		t.Fatalf("incomplete status: %v", status)
	}

	// Hysteresis: 20.4 C stays on; 20.5 C demands off but B7 delays it.
	broker.publish(sensorTopic, `{"temperature":20.4}`, false)
	controller.waitEvents(t, "control_cycle", 2)
	broker.publish(sensorTopic, `{"temperature":20.5}`, false)
	controller.waitEvents(t, "control_cycle", 3)
	firstOn := broker.waitCommand(t, "on,2", 1)
	off := broker.waitCommand(t, "off", 1)
	if elapsed := off.at.Sub(firstOn.at); elapsed < 400*time.Millisecond {
		t.Fatalf("off sent after %v, before min_switch_interval", elapsed)
	}

	controller.signal(t, syscall.SIGTERM)
	controller.waitExit(t, 0)
	if got := broker.commands()[len(broker.commands())-1].payload; got != "off" {
		t.Fatalf("last SIGTERM command = %q", got)
	}
}

func TestE2EConfirmationReconnectAndPendingSwitch(t *testing.T) {
	broker := newTestBroker(t)
	config := writeConfig(t, broker.url(), func() e2eTiming { t := defaultE2ETiming(); t.minSwitch = "5s"; return t }())
	controller := startCLI(t, config, false)
	broker.waitPublications(t, commandTopic, "status_update", 1)
	// Disable replies before the first command so its missing report opens the
	// confirmation window immediately.
	broker.mu.Lock()
	broker.confirm = false
	broker.mu.Unlock()
	broker.publish(sensorTopic, `{"temperature":19}`, false)
	controller.waitEvents(t, "control_cycle", 1)
	broker.waitCommand(t, "on,2", 1)

	// A relay that never confirms gets the same leased-on command again;
	// timer work adds no control cycles.
	broker.waitCommand(t, "on,2", 2)
	controller.waitEvents(t, "relay_mismatch", 1)
	cyclesBeforeTimers := len(controller.events(t, "control_cycle"))
	time.Sleep(100 * time.Millisecond)
	if got := len(controller.events(t, "control_cycle")); got != cyclesBeforeTimers {
		t.Fatalf("confirmation timer created extra control cycles: %d -> %d", cyclesBeforeTimers, got)
	}

	// Drop the broker while a desired off is waiting. Reconnect re-sends the
	// old on state and never accelerates the pending off.
	broker.publish(sensorTopic, `{"temperature":21}`, false)
	controller.waitEvents(t, "control_cycle", 2)
	broker.stopAccepting()
	controller.waitEvents(t, "mqtt_disconnected", 1)
	broker.startAccepting()
	controller.waitEvents(t, "mqtt_connected", 2)
	broker.waitPublications(t, commandTopic, "status_update", 2)
	// The re-send follows the status request. Wait for a new on after the
	// disconnect rather than inspecting a possibly incomplete prefix.
	beforeReconnect := len(broker.commands())
	deadline := time.Now().Add(3 * time.Second)
	for len(broker.commands()) == beforeReconnect && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	commands := broker.commands()
	if len(commands) <= beforeReconnect || commands[len(commands)-1].payload != "on,2" {
		t.Fatalf("reconnect did not preserve last commanded state: %v", commandPayloads(commands))
	}
	before := len(commands)
	deadline = time.Now().Add(150 * time.Millisecond)
	for time.Now().Before(deadline) {
		if len(broker.commands()) != before {
			t.Fatalf("pending off sent early after reconnect: %v", commandPayloads(broker.commands()))
		}
		time.Sleep(10 * time.Millisecond)
	}
	broker.waitCommand(t, "off", 1)

	controller.signal(t, syscall.SIGTERM)
	controller.waitExit(t, 0)
}

func TestE2EStaleOfflineAndMalformedInput(t *testing.T) {
	broker := newTestBroker(t)
	timing := defaultE2ETiming()
	timing.stale = "300ms"
	config := writeConfig(t, broker.url(), timing)
	controller := startCLI(t, config, false)
	broker.waitPublications(t, commandTopic, "status_update", 1)
	broker.publish(sensorTopic, `{"temperature":19}`, false)
	controller.waitEvents(t, "control_cycle", 1)
	broker.waitCommand(t, "on,2", 1)

	broker.publish(sensorTopic, `{"temperature":`, false)
	ignored := controller.waitEvents(t, "payload_ignored", 1)[0]
	if ignored["reason"] != "malformed_payload" || ignored["topic"] != sensorTopic {
		t.Fatalf("malformed input log = %v", ignored)
	}
	broker.publish(sensorTopic, `{"temperature":90}`, false)
	ignored = controller.waitEvents(t, "payload_ignored", 2)[1]
	if ignored["reason"] != "out_of_range" {
		t.Fatalf("out-of-range input log = %v", ignored)
	}

	// Expiry is observed by the periodic cycle: no fresh room means off and
	// degraded. A fresh offline report also degrades status without a cycle.
	controller.waitEvents(t, "control_cycle", 2)
	status := controller.status(t)
	zone := status["zones"].([]any)[0].(map[string]any)
	room := status["rooms"].([]any)[0].(map[string]any)
	if zone["degraded"] != true || zone["desired"] != "off" || room["temperature"] != nil {
		t.Fatalf("stale status = %v", status)
	}
	broker.publish(sensorTopic, `{"temperature":19}`, false)
	controller.waitEvents(t, "control_cycle", 3)
	broker.publish(onlineTopic, "false", false)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		status = controller.status(t)
		if status["zones"].([]any)[0].(map[string]any)["degraded"] == true {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if status["zones"].([]any)[0].(map[string]any)["degraded"] != true {
		t.Fatalf("offline relay did not degrade status: %v", status)
	}
	controller.signal(t, syscall.SIGTERM)
	controller.waitExit(t, 0)
}

func TestE2EDesiredReversalDropsPendingSwitch(t *testing.T) {
	broker := newTestBroker(t)
	timing := defaultE2ETiming()
	timing.minSwitch = "700ms"
	config := writeConfig(t, broker.url(), timing)
	controller := startCLI(t, config, false)
	broker.waitPublications(t, commandTopic, "status_update", 1)
	broker.publish(sensorTopic, `{"temperature":19}`, false)
	controller.waitEvents(t, "control_cycle", 1)
	broker.waitCommand(t, "on,2", 1)
	broker.publish(sensorTopic, `{"temperature":21}`, false)
	controller.waitEvents(t, "control_cycle", 2)
	broker.publish(sensorTopic, `{"temperature":19}`, false)
	controller.waitEvents(t, "control_cycle", 3)
	time.Sleep(900 * time.Millisecond)
	for _, command := range broker.commands() {
		if command.payload == "off" {
			t.Fatalf("reversed pending change was sent: %v", commandPayloads(broker.commands()))
		}
	}
	controller.signal(t, syscall.SIGTERM)
	controller.waitExit(t, 0)
}

func TestE2EBrokerLossLeaseAndSIGTERMDuringGrace(t *testing.T) {
	t.Run("broker loss", func(t *testing.T) {
		broker := newTestBroker(t)
		config := writeConfig(t, broker.url(), defaultE2ETiming())
		controller := startCLI(t, config, false)
		broker.waitPublications(t, commandTopic, "status_update", 1)
		broker.publish(sensorTopic, `{"temperature":19}`, false)
		broker.waitCommand(t, "on,2", 1)
		broker.stopAccepting()
		controller.waitEvents(t, "mqtt_disconnected", 1)
		deadline := time.Now().Add(3 * time.Second)
		for broker.relayOutput() && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if broker.relayOutput() {
			t.Fatal("relay stayed on beyond its lease after broker loss")
		}
		controller.signal(t, syscall.SIGTERM)
		controller.waitExit(t, 0)
	})

	t.Run("startup grace", func(t *testing.T) {
		broker := newTestBroker(t)
		config := writeConfig(t, broker.url(), defaultE2ETiming())
		controller := startCLI(t, config, false)
		broker.waitPublications(t, commandTopic, "status_update", 1)
		if len(broker.commands()) != 0 || len(controller.events(t, "control_cycle")) != 0 {
			t.Fatal("controller left startup gate without a reading")
		}
		controller.signal(t, syscall.SIGTERM)
		controller.waitExit(t, 0)
		broker.waitCommand(t, "off", 1)
		if len(controller.events(t, "control_cycle")) != 0 {
			t.Fatal("SIGTERM during grace caused a control cycle")
		}
	})
}

func TestE2ESIGKILLLeaseAndClosedStdout(t *testing.T) {
	broker := newTestBroker(t)
	config := writeConfig(t, broker.url(), defaultE2ETiming())
	controller := startCLI(t, config, true)
	broker.waitPublications(t, commandTopic, "status_update", 1)
	broker.publish(sensorTopic, `{"temperature":19}`, false)
	on := broker.waitCommand(t, "on,2", 1)
	deadline := time.Now().Add(time.Second)
	for !broker.relayOutput() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !broker.relayOutput() {
		t.Fatalf("simulated relay did not turn on after %s", on.at)
	}

	// Lease refreshes continue even though every stdout write fails.
	time.Sleep(900 * time.Millisecond)
	if got := len(broker.commands()); got < 2 {
		t.Fatalf("closed stdout stopped lease refreshes: %v", commandPayloads(broker.commands()))
	}
	controller.signal(t, syscall.SIGKILL)
	controller.waitExit(t, -1)
	deadline = time.Now().Add(3 * time.Second)
	for broker.relayOutput() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if broker.relayOutput() {
		t.Fatal("relay lease did not turn relay off after SIGKILL")
	}
}

func TestE2EVersionValidateAndUnavailableStatus(t *testing.T) {
	binary := heatctlBinary(t)
	out, err := exec.Command(binary, "version").Output()
	if err != nil || !strings.HasPrefix(string(out), "heatctl ") {
		t.Fatalf("version: %q, %v", out, err)
	}
	dir := t.TempDir()
	cmd := exec.Command(binary, "status", "--runtime-dir", dir)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err == nil {
		t.Fatal("status without controller succeeded")
	}
	if !strings.Contains(stderr.String(), "no controller is running or responding") {
		t.Fatalf("status diagnostic: %s", stderr.String())
	}

	broker := newTestBroker(t)
	config := writeConfig(t, broker.url(), defaultE2ETiming())
	if out, err := exec.Command(binary, "validate", "--config", config).CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("validate: %q, %v", out, err)
	}
	bad := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(bad, []byte("unit: C\nunknown: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command(binary, "run", "--config", bad)
	out, err = cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "unknown") {
		t.Fatalf("invalid run: %q, %v", out, err)
	}
	broker.mu.Lock()
	connections := broker.connID
	broker.mu.Unlock()
	if connections != 0 {
		t.Fatal("invalid run connected to the broker")
	}
}

// MQTT packet helpers.

func readMQTTPacket(r *bufio.Reader) (packet, error) {
	header, err := r.ReadByte()
	if err != nil {
		return packet{}, err
	}
	remaining, multiplier := 0, 1
	for {
		value, err := r.ReadByte()
		if err != nil {
			return packet{}, err
		}
		remaining += int(value&0x7f) * multiplier
		multiplier *= 128
		if value&0x80 == 0 {
			break
		}
		if multiplier > 128*128*128*128 {
			return packet{}, errors.New("invalid MQTT remaining length")
		}
	}
	body := make([]byte, remaining)
	if _, err := io.ReadFull(r, body); err != nil {
		return packet{}, err
	}
	return packet{header: header, body: body}, nil
}

func framePacket(header byte, body []byte) []byte {
	out := []byte{header}
	n := len(body)
	for {
		digit := byte(n % 128)
		n /= 128
		if n > 0 {
			digit |= 0x80
		}
		out = append(out, digit)
		if n == 0 {
			break
		}
	}
	return append(out, body...)
}

var packetWriteMu sync.Mutex

func writePacket(conn net.Conn, p packet) bool {
	packetWriteMu.Lock()
	defer packetWriteMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, err := conn.Write(framePacket(p.header, p.body))
	return err == nil
}

func makePublish(topic, payload string, qos byte, retain bool) packet {
	header := byte(3<<4) | qos<<1
	if retain {
		header |= 1
	}
	body := binary.BigEndian.AppendUint16(nil, uint16(len(topic)))
	body = append(body, topic...)
	if qos > 0 {
		body = binary.BigEndian.AppendUint16(body, 1)
	}
	body = append(body, payload...)
	return packet{header: header, body: body}
}

func parseSubscribePacket(body []byte) (uint16, []string) {
	pid := binary.BigEndian.Uint16(body)
	rest := body[2:]
	var topics []string
	for len(rest) >= 3 {
		n := int(binary.BigEndian.Uint16(rest))
		if len(rest) < 2+n+1 {
			break
		}
		topics = append(topics, string(rest[2:2+n]))
		rest = rest[2+n+1:]
	}
	return pid, topics
}

func parsePublishPacket(body []byte, qos byte) (string, string, uint16) {
	n := int(binary.BigEndian.Uint16(body))
	topic := string(body[2 : 2+n])
	rest := body[2+n:]
	var pid uint16
	if qos > 0 {
		pid = binary.BigEndian.Uint16(rest)
		rest = rest[2:]
	}
	return topic, string(rest), pid
}

// Keep context imported here for future broker-loss tests that bound cleanup.
var _ = context.Background
var _ = syscall.SIGTERM
