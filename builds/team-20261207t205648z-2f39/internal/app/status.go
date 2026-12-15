package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"heatctl/internal/control"
)

// DefaultSocketPath is where the controller serves status when no -socket
// path is given.
const DefaultSocketPath = "/run/heatctl/heatctl.sock"

// Status socket timings.
const (
	dialTimeout  = 2 * time.Second // one connection attempt
	writeTimeout = 5 * time.Second // one status response
	readTimeout  = 5 * time.Second // waiting for the whole response
)

// latestSnapshot is the last control cycle's snapshot, written by the run
// loop and read by the status server from another goroutine. Before the
// first cycle it is the zero Snapshot, with Started false.
type latestSnapshot struct {
	snap atomic.Pointer[control.Snapshot]
}

func (l *latestSnapshot) get() control.Snapshot {
	if s := l.snap.Load(); s != nil {
		return *s
	}
	return control.Snapshot{}
}

func (l *latestSnapshot) set(s control.Snapshot) {
	l.snap.Store(&s)
}

// statusServer serves the latest snapshot on a unix socket: every connection
// gets the snapshot as one JSON line, then is closed (X1 status).
type statusServer struct {
	path string
	ln   net.Listener

	closeOnce sync.Once
}

// serveStatus listens on a unix socket at path and answers every connection
// with snap as one JSON line. A stale socket file from an earlier run is
// removed first; the socket file is the only file heatctl creates (C7,
// F6.AC5). The directory of path must exist.
func serveStatus(path string, snap func() control.Snapshot) (*statusServer, error) {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("remove stale status socket: %w", err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen on status socket %s: %w", path, err)
	}
	s := &statusServer{path: path, ln: ln}
	go s.serve(snap)
	return s, nil
}

// serve answers connections until Close.
func (s *statusServer) serve(snap func() control.Snapshot) {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return // Close closed the listener
		}
		go func() {
			defer conn.Close()
			_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
			data, err := json.Marshal(snap())
			if err != nil {
				return
			}
			_, _ = conn.Write(append(data, '\n'))
		}()
	}
}

// Close stops the server. The socket file is removed by Run at shutdown,
// after the relays are off.
func (s *statusServer) Close() {
	s.closeOnce.Do(func() { s.ln.Close() })
}

// ReadStatus asks the running controller for its latest snapshot. It fails
// when no controller is listening on socketPath (F7.AC2).
func ReadStatus(socketPath string) (control.Snapshot, error) {
	conn, err := net.DialTimeout("unix", socketPath, dialTimeout)
	if err != nil {
		return control.Snapshot{}, err
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(readTimeout)); err != nil {
		return control.Snapshot{}, err
	}
	data, err := io.ReadAll(conn)
	if err != nil {
		return control.Snapshot{}, fmt.Errorf("read status: %w", err)
	}
	var snap control.Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return control.Snapshot{}, fmt.Errorf("read status: %w", err)
	}
	return snap, nil
}

// FormatStatus renders a snapshot for the status command (X1, F7.AC1): one
// line per zone with its desired and reported relay state and whether it is
// degraded, one line per room with its temperature, target and demand.
func FormatStatus(snap control.Snapshot) string {
	if !snap.Started {
		return "the controller is running, but the first control cycle has not completed yet\n"
	}
	var b strings.Builder
	for _, z := range snap.Zones {
		fmt.Fprintf(&b, "zone %s: desired=%s reported=%s degraded=%t\n",
			z.ID, z.Desired, z.Reported, z.Degraded)
	}
	for _, r := range snap.Rooms {
		fmt.Fprintf(&b, "room %s: temperature=%s target=%s demand=%t\n",
			r.ID, formatTemperature(r.Temperature, snap.Unit),
			formatTemperature(r.Target, snap.Unit), r.Demand)
	}
	return b.String()
}

// formatTemperature is one temperature with its unit, or "none" when there
// is no value.
func formatTemperature(v *float64, unit string) string {
	if v == nil {
		return "none"
	}
	return fmt.Sprintf("%g %s", *v, unit)
}
