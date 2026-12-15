package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"heatctl/internal/app"
	"heatctl/internal/config"
)

// validConfig is a minimal valid configuration; its broker does not exist,
// so nothing in the tests connects anywhere.
const validConfig = `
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

func configFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// safeBuffer is a bytes.Buffer that is safe for the test goroutine to read
// while a command writes to it.
type safeBuffer struct {
	mu sync.Mutex
	b  strings.Builder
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

func TestVersion(t *testing.T) {
	var stdout, stderr safeBuffer
	if code := execute([]string{"version"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit code %d, want %d", code, exitOK)
	}
	if got := strings.TrimSpace(stdout.String()); got != version {
		t.Fatalf("version printed %q, want %q", got, version)
	}
}

func TestNoArgsAndUnknownCommand(t *testing.T) {
	var stdout, stderr safeBuffer
	if code := execute(nil, &stdout, &stderr); code != exitUsage {
		t.Fatalf("no args: exit code %d, want %d", code, exitUsage)
	}
	if code := execute([]string{"frobnicate"}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("unknown command: exit code %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr.String(), "usage:") {
		t.Fatalf("no usage printed:\n%s", stderr.String())
	}
}

// F1.AC1: a valid configuration passes validate with exit 0.
func TestValidateValidConfig(t *testing.T) {
	path := configFile(t, validConfig)
	var stdout, stderr safeBuffer
	if code := execute([]string{"validate", "-config", path}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit code %d, want %d; stderr: %s", code, exitOK, stderr.String())
	}
}

// F1.AC2: a broken configuration makes validate exit non-zero and name the
// offending key (X1).
func TestValidateInvalidConfig(t *testing.T) {
	path := configFile(t, "unit: K\nmqtt: { broker: tcp://x:1883 }\nzones: []\n")
	var stdout, stderr safeBuffer
	code := execute([]string{"validate", "-config", path}, &stdout, &stderr)
	if code == exitOK {
		t.Fatalf("exit code %d, want non-zero", code)
	}
	if !strings.Contains(stderr.String(), "unit") {
		t.Fatalf("stderr does not name the offending key:\n%s", stderr.String())
	}
}

func TestValidateMissingConfigFlag(t *testing.T) {
	var stdout, stderr safeBuffer
	if code := execute([]string{"validate"}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("exit code %d, want %d", code, exitUsage)
	}
}

// X2: run with an invalid configuration prints the errors and exits non-zero
// without connecting to the broker. If it connected, it would hang, and the
// test would fail on the timeout instead.
func TestRunInvalidConfig(t *testing.T) {
	path := configFile(t, "unit: C\nmqtt: {}\nzones: []\n")
	var stdout, stderr safeBuffer
	code := execute([]string{"run", "-config", path}, &stdout, &stderr)
	if code != exitUsage {
		t.Fatalf("exit code %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr.String(), "mqtt.broker") {
		t.Fatalf("stderr does not name the offending key:\n%s", stderr.String())
	}
}

// F7.AC2: status with no controller running says so and exits non-zero.
func TestStatusNoController(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "heatctl.sock")
	var stdout, stderr safeBuffer
	code := execute([]string{"status", "-socket", socket}, &stdout, &stderr)
	if code != exitError {
		t.Fatalf("exit code %d, want %d", code, exitError)
	}
	if !strings.Contains(stderr.String(), "no controller is running") {
		t.Fatalf("stderr does not say that no controller is running:\n%s", stderr.String())
	}
}

// F7.AC1: status shows the running controller, one line per zone and room.
func TestStatusWhileRunning(t *testing.T) {
	path := configFile(t, validConfig)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "heatctl.sock")

	ctx, cancel := context.WithCancel(context.Background())
	var runOut safeBuffer
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx, cfg, socket, &runOut) }()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status socket %s never appeared", socket)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// The first control cycle runs once the 1 s startup grace is over; poll
	// status until it shows the zones and rooms of that cycle (F7.AC1).
	deadline = time.Now().Add(5 * time.Second)
	for {
		var stdout, stderr safeBuffer
		code := execute([]string{"status", "-socket", socket}, &stdout, &stderr)
		out := stdout.String()
		if code == exitOK && strings.Contains(out, "zone ground") && strings.Contains(out, "room living") {
			cancel()
			<-done
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("status never showed zones or rooms (last exit code %d):\n%s", code, out)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
