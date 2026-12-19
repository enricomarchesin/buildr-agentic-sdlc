package app

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"heatctl/internal/config"
)

// statusPath is the socket path the runtime uses in a directory.
func statusPath(t *testing.T, dir string) string {
	t.Helper()
	return filepath.Join(dir, "heatctl-"+strconv.Itoa(os.Getuid())+".sock")
}

// makeStaleSocket leaves a socket file behind with no listener, the way a
// SIGKILLed controller does.
func makeStaleSocket(t *testing.T, path string) {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: path}); err != nil {
		syscall.Close(fd)
		t.Fatal(err)
	}
	if err := syscall.Listen(fd, 1); err != nil {
		syscall.Close(fd)
		t.Fatal(err)
	}
	// Close without unlinking: the file stays, nothing listens on it.
	syscall.Close(fd)
}

// TestStaleSocketIsReplaced: a confirmed stale socket is removed and the run
// proceeds; the file is gone again after a clean exit.
func TestStaleSocketIsReplaced(t *testing.T) {
	dir := t.TempDir()
	path := statusPath(t, dir)
	makeStaleSocket(t, path)

	sink := newLineSink()
	r := startControllerInDir(t, testConfig(), sink, dir)
	r.waitStarted(t)
	r.stopAndWait(t)

	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("socket file %s still exists after exit: %v", path, err)
	}
}

// TestActiveSocketFailsRun: an active socket means a controller is already
// running; the new run fails before the broker is touched.
func TestActiveSocketFailsRun(t *testing.T) {
	dir := t.TempDir()
	path := statusPath(t, dir)
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	err = runInDirExpectError(t, testConfig(), dir)
	if err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("want an 'already running' error, got %v", err)
	}
}

// TestNonSocketFileFailsRun: a regular file at the path is never removed.
func TestNonSocketFileFailsRun(t *testing.T) {
	dir := t.TempDir()
	path := statusPath(t, dir)
	if err := os.WriteFile(path, []byte("not a socket"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := runInDirExpectError(t, testConfig(), dir)
	if err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("want a 'not a socket' error, got %v", err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Errorf("the regular file at the socket path was removed: %v", err)
	}
}

// TestSymlinkFailsRun: a symlink at the path is never followed or removed.
func TestSymlinkFailsRun(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := statusPath(t, dir)
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	err := runInDirExpectError(t, testConfig(), dir)
	if err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("want a 'not a socket' error, got %v", err)
	}
	if _, err := os.Lstat(target); err != nil {
		t.Errorf("the symlink target was touched: %v", err)
	}
}

func TestCloseDoesNotRemoveReplacementFile(t *testing.T) {
	dir := t.TempDir()
	path := statusPath(t, dir)
	srv, err := listenStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.Close()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "replacement" {
		t.Fatalf("Close removed or changed replacement path: data=%q err=%v", data, err)
	}
}

// TestQueryStatusWithoutController: the status client fails cleanly when no
// controller runs (F7.AC2).
func TestQueryStatusWithoutController(t *testing.T) {
	dir := t.TempDir()
	_, err := QueryStatus(dir)
	if err == nil {
		t.Fatal("QueryStatus succeeded with no controller running")
	}
	if !strings.Contains(err.Error(), statusPath(t, dir)) {
		t.Errorf("error does not name the socket path: %v", err)
	}
}

// TestSlowClientIsolation: a client that connects and never reads cannot
// block the event loop or another status query.
func TestSlowClientIsolation(t *testing.T) {
	sink := newLineSink()
	r := startControllerInDir(t, testConfig(), sink, t.TempDir())
	r.waitStarted(t)

	slow, err := net.Dial("unix", r.path)
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Close() // connected, never reads

	// Control keeps working and another status query still answers.
	rep := r.queryStatus(t)
	if len(rep.Zones) != 2 || len(rep.Rooms) != 3 {
		t.Fatalf("unexpected status snapshot: %+v", rep)
	}
}

// TestStatusSnapshotSchema: the snapshot carries the X1 fields for every
// zone and room, with the configured unit.
func TestStatusSnapshotSchema(t *testing.T) {
	cfg := testConfig()
	sink := newLineSink()
	r := startController(t, cfg, sink)
	r.waitStarted(t)

	living := cfg.Zones[0].Rooms[0].Sensors[0]
	bedroom := cfg.Zones[1].Rooms[0].Sensors[0]
	r.sendConnected(t)
	r.send(t, reading(living, 20.4))
	r.send(t, reading(bedroom, 18.5))
	r.sink.waitForEvents(t, "control_cycle", 1)

	// Wait until the first cycle was applied before querying.
	deadline := time.Now().Add(3 * time.Second)
	for r.queryStatus(t).Zones[0].Desired == "unknown" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	rep := r.queryStatus(t)
	if rep.Unit != "C" {
		t.Errorf("unit: want C, got %q", rep.Unit)
	}
	if len(rep.Zones) != 2 || rep.Zones[0].ID != "ground" || rep.Zones[1].ID != "upstairs" {
		t.Fatalf("zones out of configuration order: %+v", rep.Zones)
	}
	if rep.Zones[0].Desired != "on" || rep.Zones[0].Reported != "unknown" || rep.Zones[0].Degraded {
		t.Errorf("ground: %+v", rep.Zones[0])
	}
	if len(rep.Rooms) != 3 {
		t.Fatalf("rooms out of configuration order: %+v", rep.Rooms)
	}
	livingRoom := rep.Rooms[0]
	if livingRoom.ID != "living" || livingRoom.Temperature == nil || *livingRoom.Temperature != 20.4 ||
		livingRoom.Target == nil || *livingRoom.Target != 21.0 || !livingRoom.Demand {
		t.Errorf("living: %+v", livingRoom)
	}
	hallway := rep.Rooms[1]
	if hallway.ID != "hallway" || hallway.Temperature != nil || hallway.Target != nil || hallway.Demand {
		t.Errorf("hallway: %+v", hallway)
	}
}

// startControllerInDir runs a controller bound to an explicit directory.
func startControllerInDir(t *testing.T, cfg config.Config, sink *lineSink, dir string) *runner {
	t.Helper()
	r := &runner{
		broker:   newFakeBroker(),
		sink:     sink,
		dir:      dir,
		path:     statusPath(t, dir),
		stop:     make(chan os.Signal, 1),
		done:     make(chan error, 1),
		returned: make(chan struct{}),
	}
	r.ctrl = New(cfg, sink, Options{RuntimeDir: dir})
	go func() {
		_, err := r.ctrl.Run(context.Background(), r.stop, r.broker)
		r.done <- err
		close(r.returned)
	}()
	t.Cleanup(func() {
		select {
		case <-r.returned:
		default:
			r.stop <- os.Interrupt
			select {
			case <-r.returned:
			case <-time.After(6 * time.Second):
				t.Fatal("controller did not stop")
			}
		}
	})
	return r
}

// runInDirExpectError starts a controller in dir and returns the setup
// error, failing if the run does not error or the broker is touched.
func runInDirExpectError(t *testing.T, cfg config.Config, dir string) error {
	t.Helper()
	broker := newFakeBroker()
	ctrl := New(cfg, newLineSink(), Options{RuntimeDir: dir})
	stop := make(chan os.Signal, 1)
	done := make(chan error, 1)
	go func() {
		_, err := ctrl.Run(context.Background(), stop, broker)
		done <- err
	}()
	var err error
	select {
	case err = <-done:
	case <-time.After(6 * time.Second):
		stop <- os.Interrupt
		t.Fatal("controller did not return")
	}
	if err == nil {
		stop <- os.Interrupt
		<-done
		t.Fatal("controller run did not fail")
	}
	broker.mu.Lock()
	runs := broker.runs
	broker.mu.Unlock()
	if runs != 0 {
		t.Errorf("the broker was started despite the setup error")
	}
	return err
}
