// Package eventlog writes heatctl's event log: one JSON object per line on a
// writer, from a background goroutine, so that logging never makes control
// wait for the writer (L3).
package eventlog

import (
	"encoding/json"
	"io"
	"sync/atomic"
	"time"
)

// queueSize is how many lines may wait for the writer. When it is full,
// Event drops the line instead of blocking the caller.
const queueSize = 256

// Logger writes event lines to a writer. A nil *Logger does nothing.
type Logger struct {
	w       io.Writer
	queue   chan []byte
	idle    chan struct{} // signalled when the last queued line has been written
	pending atomic.Int64  // lines queued but not yet written
}

// New returns a Logger that writes to w. It starts one goroutine that lives as
// long as the process.
func New(w io.Writer) *Logger {
	if w == nil {
		w = io.Discard
	}
	l := &Logger{
		w:     w,
		queue: make(chan []byte, queueSize),
		idle:  make(chan struct{}, 1),
	}
	go l.run()
	return l
}

// run writes the queued lines in order, one syscall each, until the process
// ends. Write errors are ignored: logging never affects control (L3).
func (l *Logger) run() {
	for line := range l.queue {
		_, _ = l.w.Write(line)
		l.settled()
	}
}

// Event writes one JSON line: {"event":name,"ts":now in UTC, ...fields}. It
// never blocks: a line that cannot be queued right away is dropped.
func (l *Logger) Event(name string, fields map[string]any) {
	if l == nil {
		return
	}
	line, err := marshal(name, time.Now(), fields)
	if err != nil {
		return // the fields cannot be marshalled; nothing to log
	}
	l.pending.Add(1)
	select {
	case l.queue <- line:
	default:
		l.settled() // dropped, the queue is full
	}
}

// Flush waits until every queued line has been written, at most timeout.
func (l *Logger) Flush(timeout time.Duration) {
	if l == nil {
		return
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for l.pending.Load() > 0 {
		select {
		case <-l.idle:
		case <-deadline.C:
			return
		}
	}
}

// settled accounts for one line leaving the queue and wakes Flush when the
// queue runs empty.
func (l *Logger) settled() {
	if l.pending.Add(-1) == 0 {
		select {
		case l.idle <- struct{}{}:
		default: // a Flush is not waiting
		}
	}
}

func marshal(name string, now time.Time, fields map[string]any) ([]byte, error) {
	line := make(map[string]any, len(fields)+2)
	for k, v := range fields {
		line[k] = v
	}
	line["event"] = name
	line["ts"] = now.UTC().Format(time.RFC3339)
	out, err := json.Marshal(line)
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}
