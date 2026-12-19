// The status socket: a Unix stream socket server that answers one JSON
// snapshot per connection, and the client the `status` operation uses.
//
// The socket is the runtime's only write to the filesystem (C7). The server
// creates no directory, binds nothing else, removes its socket file on exit
// only if it is still the same inode this run bound, and isolates every
// connection with a finite deadline and a buffered snapshot handoff, so a
// client that connects and stops reading can never block control.
package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"heatctl/internal/control"
	"heatctl/internal/relay"
)

const (
	// statusDialTimeout bounds the client's connect.
	statusDialTimeout = 2 * time.Second
	// statusReadTimeout bounds the client's wait for the snapshot.
	statusReadTimeout = 5 * time.Second
	// statusServeTimeout bounds one server-side connection: the handler's
	// wait for the event loop's snapshot and the write itself.
	statusServeTimeout = 10 * time.Second
)

// statusRequest is one status connection's handoff to the event loop. The
// reply channel is buffered, so the loop never blocks on a slow client.
type statusRequest struct {
	reply chan []byte
}

// statusServer is the running `run` controller's status endpoint.
type statusServer struct {
	ln       net.Listener
	path     string
	bound    os.FileInfo // identity of the socket file this run bound
	requests chan statusRequest
	done     chan struct{}
	once     sync.Once
}

// listenStatus binds the status socket in runtimeDir (empty means the OS
// temp directory), creating the file with mode 0600. It fails when the path
// holds an active controller, a non-socket file or anything it cannot
// confirm is safe to replace; only a confirmed stale socket is removed.
func listenStatus(runtimeDir string) (*statusServer, error) {
	dir := runtimeDir
	if dir == "" {
		dir = os.TempDir()
	}
	path := filepath.Join(dir, fmt.Sprintf("heatctl-%d.sock", os.Getuid()))
	if err := clearStaleSocket(path); err != nil {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("status socket %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, fmt.Errorf("status socket %s: %w", path, err)
	}
	bound, err := os.Lstat(path)
	if err != nil {
		ln.Close()
		return nil, fmt.Errorf("status socket %s: %w", path, err)
	}
	// Close removes the path only after the inode check below. Go's default
	// UnixListener close would otherwise unlink a replacement path too.
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	s := &statusServer{
		ln:       ln,
		path:     path,
		bound:    bound,
		requests: make(chan statusRequest, 8),
		done:     make(chan struct{}),
	}
	go s.accept()
	return s, nil
}

// clearStaleSocket makes path safe to bind. An active socket means a
// controller is already running; a socket no one listens on is stale and
// may be removed. Any other file — regular, symlink, device — is never
// touched, and an uncertain probe result is an error, not a removal.
func clearStaleSocket(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("status socket %s: %w", path, err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("status socket %s: the path exists but is not a socket; refusing to use it", path)
	}
	conn, dialErr := net.DialTimeout("unix", path, statusDialTimeout)
	if dialErr == nil {
		conn.Close()
		return fmt.Errorf("status socket %s: a controller is already running there", path)
	}
	if !errors.Is(dialErr, syscall.ECONNREFUSED) {
		return fmt.Errorf("status socket %s: cannot tell whether a controller is using it: %w", path, dialErr)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("status socket %s: removing the stale socket failed: %w", path, err)
	}
	return nil
}

// accept serves connections until the server is closed.
func (s *statusServer) accept() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.serve(conn)
	}
}

// serve answers one connection with a single JSON snapshot and closes it.
// The connection deadline and the buffered reply handoff bound everything:
// a client that never reads cannot hold the server or the event loop.
func (s *statusServer) serve(conn net.Conn) {
	defer conn.Close()
	deadline := time.Now().Add(statusServeTimeout)
	_ = conn.SetDeadline(deadline)
	req := statusRequest{reply: make(chan []byte, 1)}
	select {
	case s.requests <- req:
	case <-s.done:
		return
	}
	select {
	case data := <-req.reply:
		_, _ = conn.Write(data)
	case <-time.After(time.Until(deadline)):
	case <-s.done:
	}
}

// Close stops the server. The socket file is removed only when it is still
// the same inode this run bound, so a path that was replaced in the meantime
// is never deleted. Automatic UnixListener unlinking is disabled when bound.
func (s *statusServer) Close() {
	s.once.Do(func() {
		close(s.done)
		if fi, err := os.Lstat(s.path); err == nil && os.SameFile(s.bound, fi) {
			_ = os.Remove(s.path)
		}
		_ = s.ln.Close()
	})
}

// statusReport is the JSON one `status` prints: the unit, then every zone
// and every room in configuration order.
type statusReport struct {
	Unit  string       `json:"unit"`
	Zones []zoneStatus `json:"zones"`
	Rooms []roomStatus `json:"rooms"`
}

// zoneStatus is one zone's line: desired and reported relay state and
// whether the zone is degraded (no temperature, or the relay is offline).
type zoneStatus struct {
	ID       string `json:"id"`
	Desired  string `json:"desired"`
	Reported string `json:"reported"`
	Degraded bool   `json:"degraded"`
}

// roomStatus is one room's line. Temperature and target are JSON null when
// the room has none.
type roomStatus struct {
	ID          string   `json:"id"`
	Temperature *float64 `json:"temperature"`
	Target      *float64 `json:"target"`
	Demand      bool     `json:"demand"`
}

// statusSnapshot builds the JSON picture for one `status` query: the current
// readings, targets and demand (View changes no stored state), and each
// relay's desired, reported and availability state.
func (c *Controller) statusSnapshot(engine *control.Engine, mgr *relay.Manager, now time.Time) statusReport {
	snap := engine.View(now)
	rep := statusReport{Unit: string(snap.Unit)}
	for i, z := range snap.Zones {
		st := mgr.State(c.cfg.Zones[i].Relay)
		rep.Zones = append(rep.Zones, zoneStatus{
			ID:       z.ID,
			Desired:  st.Desired,
			Reported: st.Reported,
			Degraded: !z.HasTemperature || st.Availability == relay.AvailabilityOffline,
		})
	}
	for _, r := range snap.Rooms {
		rep.Rooms = append(rep.Rooms, roomStatus{
			ID:          r.ID,
			Temperature: r.Temperature,
			Target:      r.Target,
			Demand:      r.Demand,
		})
	}
	return rep
}

func marshalStatus(rep statusReport) ([]byte, error) {
	data, err := json.Marshal(rep)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// QueryStatus reads one status snapshot from the controller running in
// runtimeDir (empty means the OS temp directory). It creates and removes
// nothing and has finite dial and read deadlines. The returned bytes are
// exactly what the controller sent, validated as one JSON object with the
// status schema.
func QueryStatus(runtimeDir string) ([]byte, error) {
	dir := runtimeDir
	if dir == "" {
		dir = os.TempDir()
	}
	path := filepath.Join(dir, fmt.Sprintf("heatctl-%d.sock", os.Getuid()))
	conn, err := net.DialTimeout("unix", path, statusDialTimeout)
	if err != nil {
		// The net error already repeats the socket path; keep the cause only.
		return nil, fmt.Errorf("%w (socket %s)", dialCause(err), path)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(statusReadTimeout)); err != nil {
		return nil, fmt.Errorf("%w (socket %s)", err, path)
	}
	data, err := io.ReadAll(conn)
	if err != nil {
		return nil, fmt.Errorf("%w (socket %s)", err, path)
	}
	if err := validateStatus(data); err != nil {
		return nil, fmt.Errorf("%w (socket %s)", err, path)
	}
	return data, nil
}

// dialCause reduces a failed dial to its underlying cause (for example
// "connection refused"), because the net error already names the socket.
func dialCause(err error) error {
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		return op.Err
	}
	return err
}

// validateStatus checks that data is one JSON object with the fields the
// status schema requires.
func validateStatus(data []byte) error {
	var rep struct {
		Unit  *string       `json:"unit"`
		Zones *[]zoneStatus `json:"zones"`
		Rooms *[]roomStatus `json:"rooms"`
	}
	if err := json.Unmarshal(data, &rep); err != nil {
		return fmt.Errorf("invalid status response: %w", err)
	}
	if rep.Unit == nil || rep.Zones == nil || rep.Rooms == nil {
		return errors.New("invalid status response: unit, zones and rooms are required")
	}
	return nil
}
