package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"heatctl/internal/config"
	"heatctl/internal/control"
)

// testConfig is a minimal valid configuration with fast timings, so the run
// loop tests can wait seconds, not minutes.
const testConfig = `
unit: C
mqtt:
  broker: tcp://127.0.0.1:1
control:
  cycle_interval: 1s
  relay_lease: 5s
  startup_grace: 1s
zones:
  - id: ground
    relay: { device: shelly-1, switch: 0 }
    rooms:
      - id: living
        target: 21
`

func testConfigFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(testConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// safeBuffer is a bytes.Buffer that is safe for the test goroutine to read
// while the run loop writes to it.
type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (sb *safeBuffer) Write(p []byte) (int, error) {
	sb.mu.Lock()
	defer sb.mu.Unlock()
	return sb.b.Write(p)
}

func (sb *safeBuffer) String() string {
	sb.mu.Lock()
	defer sb.mu.Unlock()
	return sb.b.String()
}

func sampleSnapshot() control.Snapshot {
	temp := 20.25
	target := 21.0
	return control.Snapshot{
		Time:    time.Now().UTC().Truncate(time.Second),
		Unit:    "C",
		Started: true,
		Rooms: []control.RoomState{{
			ID: "living", Readings: []float64{20.25}, Temperature: &temp, Target: &target, Demand: true,
		}},
		Zones: []control.ZoneState{{ID: "ground", Desired: "on", Reported: "on"}},
	}
}

// The status protocol: the server writes the snapshot as one JSON line and
// closes the connection, the client reads it back whole.
func TestStatusRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "heatctl.sock")
	want := sampleSnapshot()
	server, err := serveStatus(path, func() control.Snapshot { return want })
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	defer os.Remove(path)

	got, err := ReadStatus(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Started != true || got.Unit != "C" || len(got.Rooms) != 1 || len(got.Zones) != 1 {
		t.Fatalf("ReadStatus = %+v, want the served snapshot", got)
	}
	if got.Rooms[0].ID != "living" || *got.Rooms[0].Temperature != 20.25 || !got.Rooms[0].Demand {
		t.Fatalf("room = %+v", got.Rooms[0])
	}
	if got.Zones[0].ID != "ground" || got.Zones[0].Desired != "on" || got.Zones[0].Reported != "on" {
		t.Fatalf("zone = %+v", got.Zones[0])
	}
}

// The server always serves the latest snapshot, not the one at its start.
func TestStatusServesLatestSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "heatctl.sock")
	var latest latestSnapshot
	server, err := serveStatus(path, latest.get)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	defer os.Remove(path)

	// Before the first cycle: running, but not started.
	got, err := ReadStatus(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Started {
		t.Fatalf("before the first cycle, Started = %t, want false", got.Started)
	}
	if out := FormatStatus(got); !strings.Contains(out, "first control cycle") {
		t.Fatalf("FormatStatus before the first cycle = %q", out)
	}

	latest.set(sampleSnapshot())
	got, err = ReadStatus(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Started || got.Zones[0].ID != "ground" {
		t.Fatalf("after the first cycle, ReadStatus = %+v", got)
	}
}

// With no controller listening, the client fails (F7.AC2).
func TestStatusNoController(t *testing.T) {
	path := filepath.Join(t.TempDir(), "heatctl.sock")
	if _, err := ReadStatus(path); err == nil {
		t.Fatal("ReadStatus on a path with no listener succeeded, want an error")
	}
}

// A stale socket file from an earlier run is removed at start.
func TestStatusReplacesStaleSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "heatctl.sock")
	if err := os.WriteFile(path, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := sampleSnapshot()
	server, err := serveStatus(path, func() control.Snapshot { return want })
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	defer os.Remove(path)

	got, err := ReadStatus(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Zones[0].ID != "ground" {
		t.Fatalf("ReadStatus = %+v, want the served snapshot", got)
	}
}

// The wire format is one JSON object with the fields of the L1 snapshot.
func TestStatusWireFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "heatctl.sock")
	want := sampleSnapshot()
	server, err := serveStatus(path, func() control.Snapshot { return want })
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	defer os.Remove(path)

	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var line []byte
	buf := make([]byte, 4096)
	for {
		n, err := conn.Read(buf)
		line = append(line, buf[:n]...)
		if err != nil {
			break
		}
	}
	if len(line) == 0 || line[len(line)-1] != '\n' {
		t.Fatalf("status response is not one line: %q", line)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(line[:len(line)-1], &fields); err != nil {
		t.Fatalf("status response is not a JSON object: %v", err)
	}
	for _, key := range []string{"ts", "unit", "started", "rooms", "zones"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("status response has no %q field: %s", key, line)
		}
	}
}

func TestFormatStatus(t *testing.T) {
	out := FormatStatus(sampleSnapshot())
	for _, want := range []string{
		"zone ground: desired=on reported=on degraded=false",
		"room living: temperature=20.25 C target=21 C demand=true",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("FormatStatus is missing %q, got:\n%s", want, out)
		}
	}
}

// The run loop serves status while it runs, and stops cleanly when its
// context is done: nil error, socket removed, startup and shutdown logged.
func TestRunServesStatusAndStops(t *testing.T) {
	cfgPath := testConfigFile(t)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(t.TempDir(), "heatctl.sock")

	ctx, cancel := context.WithCancel(context.Background())
	stdout := &safeBuffer{}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, socketPath, stdout) }()

	// Wait until the status socket is up.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(socketPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status socket %s never appeared", socketPath)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// status works while the controller runs (its first cycle needs the
	// startup grace, so it has not completed yet).
	snap, err := ReadStatus(socketPath)
	if err != nil {
		t.Fatalf("ReadStatus while running: %v", err)
	}
	if snap.Started {
		t.Fatalf("Started = true before the startup grace is over")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not stop within 10 s after its context was done")
	}

	if _, err := os.Stat(socketPath); !os.IsNotExist(err) {
		t.Fatalf("status socket %s still exists after stop", socketPath)
	}
	out := stdout.String()
	if !strings.Contains(out, `"event":"startup"`) {
		t.Fatalf("log has no startup event:\n%s", out)
	}
	if !strings.Contains(out, `"event":"shutdown"`) {
		t.Fatalf("log has no shutdown event:\n%s", out)
	}
}

// Every control cycle writes exactly one control_cycle line with the L1
// fields (F8.AC1): here, after the startup grace, with no readings and no
// broker.
func TestRunWritesControlCycle(t *testing.T) {
	cfgPath := testConfigFile(t)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(t.TempDir(), "heatctl.sock")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stdout := &safeBuffer{}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, socketPath, stdout) }()

	// The startup grace is 1 s; the first cycle follows on the next second
	// tick. Give it room, then stop.
	time.Sleep(3 * time.Second)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not stop within 10 s after its context was done")
	}

	out := stdout.String()
	cycles := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, `"event":"control_cycle"`) {
			cycles++
			for _, want := range []string{`"schema":1`, `"unit":"C"`, `"rooms":`, `"zones":`, `"ts":`} {
				if !strings.Contains(line, want) {
					t.Fatalf("control_cycle line is missing %s: %s", want, line)
				}
			}
		}
	}
	if cycles == 0 {
		t.Fatalf("no control_cycle line in the log:\n%s", out)
	}
}
