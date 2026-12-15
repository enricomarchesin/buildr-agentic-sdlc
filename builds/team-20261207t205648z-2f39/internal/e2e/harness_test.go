package e2e

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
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

// heatctlBin is the heatctl binary built once for every test.
var heatctlBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "heatctl-e2e-bin")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	heatctlBin = filepath.Join(dir, "heatctl")
	build := exec.Command("go", "build", "-o", heatctlBin, "heatctl/cmd/heatctl")
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "build heatctl:", err)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// fastControl is a control section with timings in seconds, so that every
// behaviour of SPEC section 6 shows within a few seconds.
const fastControl = `
control:
  cycle_interval: 1s
  stale_after: 1m
  min_switch_interval: 1s
  relay_lease: 3s
  startup_grace: 30s
  confirm_timeout: 1s
`

// house returns a configuration for the broker: control is a control
// section, zones the zones section, both YAML.
func house(b *broker, unit, control, zones string) string {
	return fmt.Sprintf("unit: %s\nmqtt:\n  broker: %s\n%s\n%s", unit, b.URL(), control, zones)
}

// oneRoom is one zone "ground" with relay shelly-relay switch 0 and one room
// "living" with one Zigbee sensor "living" and the given target.
func oneRoom(target string) string {
	return `
zones:
  - id: ground
    relay: { device: shelly-relay, switch: 0 }
    rooms:
      - id: living
        target: ` + target + `
        sensors:
          - { zigbee: living }
`
}

const livingTopic = "zigbee2mqtt/living"

// zigbee is a Zigbee2MQTT payload with a temperature in °C.
func zigbee(celsius float64) string {
	return fmt.Sprintf(`{"temperature":%g,"humidity":48.2,"battery":95,"linkquality":120}`, celsius)
}

// relay is a fake Shelly switch channel. It answers commands as SPEC
// section 5 says: a status on every change of output and on status_update,
// none for a command that changes nothing, and an "on,<seconds>" that turns
// itself off when the seconds are up unless renewed.
type relay struct {
	b      *broker
	device string

	mu       sync.Mutex
	on       bool
	timer    *time.Timer
	mute     int // commands to ignore, as if lost
	commands []string
	changes  []change
}

type change struct {
	on bool
	at time.Time
}

func newRelay(b *broker, device string) *relay {
	r := &relay{b: b, device: device}
	b.mu.Lock()
	prev := b.onPublish
	b.onPublish = func(topic string, payload []byte) {
		if prev != nil {
			prev(topic, payload)
		}
		if topic == device+"/command/switch:0" {
			r.command(string(payload))
		}
	}
	b.mu.Unlock()
	b.Publish(device+"/online", "true", true)
	return r
}

func (r *relay) command(payload string) {
	r.mu.Lock()
	r.commands = append(r.commands, payload)
	if r.mute > 0 {
		r.mute--
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	switch {
	case payload == "status_update":
		r.publishStatus()
	case payload == "off":
		r.set(false, 0)
	case payload == "on":
		r.set(true, 0)
	case strings.HasPrefix(payload, "on,"):
		secs, err := strconv.ParseFloat(strings.TrimPrefix(payload, "on,"), 64)
		if err != nil {
			return
		}
		r.set(true, time.Duration(secs*float64(time.Second)))
	}
}

// set changes the output; a positive after turns it off after that long.
func (r *relay) set(on bool, after time.Duration) {
	r.mu.Lock()
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	if after > 0 {
		r.timer = time.AfterFunc(after, func() { r.set(false, 0) })
	}
	changed := r.on != on
	if changed {
		r.on = on
		r.changes = append(r.changes, change{on: on, at: time.Now()})
	}
	r.mu.Unlock()
	if changed {
		r.publishStatus()
	}
}

func (r *relay) publishStatus() {
	r.mu.Lock()
	on := r.on
	r.mu.Unlock()
	r.b.Publish(r.device+"/status/switch:0",
		fmt.Sprintf(`{"id":0,"source":"mqtt","output":%t,"temperature":{"tC":41.2,"tF":106.2}}`, on), false)
}

func (r *relay) isOn() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.on
}

// sent is a copy of every command the relay received.
func (r *relay) sent() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.commands...)
}

func (r *relay) history() []change {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]change(nil), r.changes...)
}

// proc is one running heatctl.
type proc struct {
	t       *testing.T
	cmd     *exec.Cmd
	dir     string // the runtime directory, holding only the socket
	socket  string
	started time.Time

	mu     sync.Mutex
	events []map[string]any
	done   chan struct{}
	err    error // the exit error, once done is closed
}

type runOpts struct {
	closedStdout bool // run with standard output a pipe nobody reads
}

// startHeatctl writes the configuration and starts heatctl run on it.
func startHeatctl(t *testing.T, cfg string, opts runOpts) *proc {
	t.Helper()
	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	// A short path: unix socket paths are limited to about 100 bytes.
	dir, err := os.MkdirTemp("", "hc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	p := &proc{t: t, dir: dir, socket: filepath.Join(dir, "heatctl.sock"), done: make(chan struct{})}
	p.cmd = exec.Command(heatctlBin, "run", "-config", cfgPath, "-socket", p.socket)
	p.cmd.Stderr = os.Stderr

	var stdout io.ReadCloser
	var unread *os.File
	if opts.closedStdout {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		r.Close() // every write to stdout fails with EPIPE
		p.cmd.Stdout = w
		unread = w
	} else {
		stdout, err = p.cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
	}
	p.started = time.Now()
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if unread != nil {
		unread.Close()
	}
	go func() {
		if stdout != nil {
			sc := bufio.NewScanner(stdout)
			sc.Buffer(make([]byte, 1<<20), 1<<20)
			for sc.Scan() {
				var ev map[string]any
				if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
					ev = map[string]any{"event": "not_json", "line": sc.Text()}
				}
				p.mu.Lock()
				p.events = append(p.events, ev)
				p.mu.Unlock()
			}
		}
		p.err = p.cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		if t.Failed() {
			for _, ev := range p.all() {
				line, _ := json.Marshal(ev)
				t.Logf("heatctl: %s", line)
			}
		}
		select {
		case <-p.done:
		default:
			p.cmd.Process.Kill()
			<-p.done
		}
	})
	return p
}

// waitSubscribed waits until heatctl subscribed to topic on the broker.
func waitSubscribed(t *testing.T, b *broker, topic string) {
	t.Helper()
	eventually(t, 10*time.Second, func() bool { return b.Subscribed(topic) }, "subscribed to "+topic)
}

func (p *proc) all() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]map[string]any(nil), p.events...)
}

// named returns the events with the given name.
func (p *proc) named(name string) []map[string]any {
	var out []map[string]any
	for _, ev := range p.all() {
		if ev["event"] == name {
			out = append(out, ev)
		}
	}
	return out
}

// waitCycle waits for a control_cycle event for which match holds, and
// returns the first one.
func (p *proc) waitCycle(timeout time.Duration, match func(ev map[string]any) bool) map[string]any {
	p.t.Helper()
	var found map[string]any
	eventually(p.t, timeout, func() bool {
		for _, ev := range p.named("control_cycle") {
			if match(ev) {
				found = ev
				return true
			}
		}
		return false
	}, "a matching control_cycle event")
	return found
}

// signal sends sig and waits for the exit, at most timeout. It returns the
// exit error.
func (p *proc) signal(sig syscall.Signal, timeout time.Duration) error {
	p.t.Helper()
	if err := p.cmd.Process.Signal(sig); err != nil {
		p.t.Fatal(err)
	}
	select {
	case <-p.done:
		return p.err
	case <-time.After(timeout):
		p.t.Fatalf("heatctl did not exit within %s of %s", timeout, sig)
		return nil
	}
}

// status runs heatctl status against the process and returns its output and
// exit code.
func (p *proc) status() (string, int) {
	p.t.Helper()
	return runStatus(p.t, p.socket)
}

func runStatus(t *testing.T, socket string) (string, int) {
	t.Helper()
	out, err := exec.Command(heatctlBin, "status", "-socket", socket).CombinedOutput()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return string(out), ee.ExitCode()
		}
		t.Fatal(err)
	}
	return string(out), 0
}

// zone returns the zone with the id from a control_cycle event.
func zone(ev map[string]any, id string) map[string]any {
	return find(ev["zones"], id)
}

// room returns the room with the id from a control_cycle event.
func room(ev map[string]any, id string) map[string]any {
	return find(ev["rooms"], id)
}

func find(list any, id string) map[string]any {
	items, _ := list.([]any)
	for _, it := range items {
		if m, ok := it.(map[string]any); ok && m["id"] == id {
			return m
		}
	}
	return nil
}

func eventually(t *testing.T, timeout time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", timeout, what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// never fails if cond holds at any time during d.
func never(t *testing.T, d time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			t.Fatalf("unexpected: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
