package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// validConfig is a complete, valid configuration for the CLI tests.
const validConfig = `unit: C

mqtt:
  broker: tcp://127.0.0.1:1883

zones:
  - id: ground
    relay:
      device: shelly1
      switch: 0
    rooms:
      - id: living
        target: 21.0
        sensors:
          - { zigbee: living }
`

// writeConfig puts content in a file under dir and returns its path.
func writeConfig(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// runCLI runs one invocation in-process and returns its streams and status.
func runCLI(t *testing.T, argv ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(argv, &out, &errOut)
	return out.String(), errOut.String(), code
}

func TestVersion(t *testing.T) {
	stdout, stderr, code := runCLI(t, "version")
	if code != 0 || stdout != "heatctl "+version+"\n" || stderr != "" {
		t.Errorf("version: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestValidateValidIsSilent(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir, "heat.yaml", validConfig)
	stdout, stderr, code := runCLI(t, "validate", "--config", path)
	if code != 0 || stdout != "" || stderr != "" {
		t.Errorf("validate valid: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestValidateReportsEveryErrorWithKeyPath(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir, "heat.yaml", `unit: C

mqtt: {}

control:
  colour: red

zones:
  - id: ground
    relay:
      device: shelly1
      switch: 0
    rooms:
      - id: living
        target: 30
        sensors:
          - { zigbee: living }
`)
	stdout, stderr, code := runCLI(t, "validate", "--config", path)
	if code == 0 {
		t.Fatal("validate accepted an invalid configuration")
	}
	if stdout != "" {
		t.Errorf("validate wrote to stdout: %q", stdout)
	}
	// Every error is one line "<path>: <full-key-path>: <explanation>".
	want := []string{
		path + ": mqtt.broker: required",
		path + ": control.colour: unknown key",
		path + ": zones[0].rooms[0].target: 30 must be between",
	}
	for _, w := range want {
		if !strings.Contains(stderr, w) {
			t.Errorf("stderr missing %q; got:\n%s", w, stderr)
		}
	}
	for _, line := range strings.Split(strings.TrimSuffix(stderr, "\n"), "\n") {
		if !strings.HasPrefix(line, path+": ") {
			t.Errorf("stderr line without the file path: %q", line)
		}
	}
}

func TestValidateMissingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "absent.yaml")
	stdout, stderr, code := runCLI(t, "validate", "--config", path)
	if code == 0 || stdout != "" {
		t.Errorf("validate missing file: code=%d stdout=%q", code, stdout)
	}
	// "<path>: <I/O error>" form, once.
	if !strings.HasPrefix(stderr, path+": ") || strings.Count(stderr, path) > 1 {
		t.Errorf("stderr is not one '<path>: <I/O error>' line: %q", stderr)
	}
	if !strings.Contains(stderr, "no such file or directory") {
		t.Errorf("stderr does not explain the failure: %q", stderr)
	}
}

func TestValidateWithoutConfigFlag(t *testing.T) {
	stdout, stderr, code := runCLI(t, "validate")
	if code == 0 || stdout != "" || !strings.Contains(stderr, "--config is required") {
		t.Errorf("validate without --config: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestNoOperationPrintsUsage(t *testing.T) {
	stdout, stderr, code := runCLI(t)
	if code == 0 || stdout != "" || !strings.Contains(stderr, "usage:") {
		t.Errorf("no operation: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestUnknownOperation(t *testing.T) {
	stdout, stderr, code := runCLI(t, "frobnicate")
	if code == 0 || stdout != "" || !strings.Contains(stderr, "unknown operation") {
		t.Errorf("unknown operation: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestStatusWithoutController(t *testing.T) {
	dir := t.TempDir()
	stdout, stderr, code := runCLI(t, "status", "--runtime-dir", dir)
	if code == 0 {
		t.Error("status succeeded with no controller running")
	}
	if stdout != "" {
		t.Errorf("status wrote to stdout: %q", stdout)
	}
	// F7.AC2 and the CLI contract: the required prefix, the socket path and
	// the cause, all on stderr.
	if !strings.HasPrefix(stderr, "heatctl status: no controller is running or responding") {
		t.Errorf("stderr does not start with the required text: %q", stderr)
	}
	if !strings.Contains(stderr, filepath.Join(dir, "heatctl-0.sock")) &&
		!strings.Contains(stderr, "heatctl-") {
		t.Errorf("stderr does not name the socket: %q", stderr)
	}
	if !strings.Contains(stderr, "no such file or directory") {
		t.Errorf("stderr does not carry the cause: %q", stderr)
	}
}

func TestRunInvalidConfigNeverReachesRuntime(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir, "heat.yaml", "unit: X\nzones: []\n")
	stdout, stderr, code := runCLI(t, "run", "--config", path, "--runtime-dir", filepath.Join(dir, "runtime"))
	if code == 0 {
		t.Error("run accepted an invalid configuration")
	}
	if stdout != "" {
		t.Errorf("run wrote runtime output to stdout: %q", stdout)
	}
	if !strings.Contains(stderr, path+": unit:") {
		t.Errorf("stderr does not carry the configuration error: %q", stderr)
	}
	// The runtime directory was never used: no socket, nothing else.
	entries, err := os.ReadDir(filepath.Join(dir, "runtime"))
	if err == nil && len(entries) != 0 {
		t.Errorf("run created files before validating: %v", entries)
	}
}

func TestRunSocketSetupFailure(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir, "heat.yaml", validConfig)
	// A regular file at the socket path makes setup fail before the broker.
	blocker := filepath.Join(dir, "runtime")
	if err := os.Mkdir(blocker, 0o755); err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(blocker, "heatctl-"+itoa(os.Getuid())+".sock")
	if err := os.WriteFile(sockPath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := runCLI(t, "run", "--config", path, "--runtime-dir", blocker)
	if code == 0 {
		t.Error("run succeeded with an unusable status socket path")
	}
	if stdout != "" {
		t.Errorf("run wrote runtime output to stdout: %q", stdout)
	}
	if !strings.Contains(stderr, "heatctl run:") || !strings.Contains(stderr, "not a socket") {
		t.Errorf("stderr does not carry the socket diagnostic: %q", stderr)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var buf []byte
	for i > 0 {
		buf = append([]byte{byte('0' + i%10)}, buf...)
		i /= 10
	}
	return string(buf)
}
