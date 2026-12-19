// Package logging provides heatctl's JSON-lines sink: one JSON object per
// line on standard output, written without ever affecting control (SPEC.md
// L3, L4).
//
// Event marshals one object and enqueues the immutable line without waiting
// for the writer. A single writer goroutine and a bounded queue preserve
// order; if the writer stalls or the queue fills, events are dropped rather
// than blocking control, and write errors are discarded. Thus a closed or
// blocked standard output cannot stop or change control.
package logging

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"time"
)

// Sink receives structured events. Every event is emitted as one JSON object
// per line with an "event" field and an RFC 3339 UTC "ts" field (supplied
// automatically when the fields do not carry one).
type Sink interface {
	Event(event string, fields map[string]any)
}

// queueSize bounds the pending events. When it is full, Event drops the
// event instead of blocking the caller.
const queueSize = 1024

// Logger is a concurrency-safe Sink writing JSON lines to one io.Writer.
type Logger struct {
	w    io.Writer
	ch   chan []byte
	stop chan struct{}
	done chan struct{}
	once sync.Once
}

var _ Sink = (*Logger)(nil)

// New starts a Logger writing to w. The writer is never closed by this
// package; callers keep it alive for the Logger's lifetime.
func New(w io.Writer) *Logger {
	l := &Logger{
		w:    w,
		ch:   make(chan []byte, queueSize),
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	go l.run()
	return l
}

// Event emits one event. It never blocks on the writer: the line is marshaled
// here and enqueued without waiting. If the queue is full or the line cannot
// be marshaled, the event is dropped. A caller-supplied "ts" field is kept;
// otherwise one is added in RFC 3339 UTC. The caller's fields map is not
// modified.
func (l *Logger) Event(event string, fields map[string]any) {
	line := make(map[string]any, len(fields)+2)
	for k, val := range fields {
		line[k] = val
	}
	line["event"] = event
	if _, ok := line["ts"]; !ok {
		line["ts"] = time.Now().UTC().Format(time.RFC3339)
	}
	data, err := json.Marshal(line)
	if err != nil {
		return // an unmarshalable value cannot become a line; drop it
	}
	data = append(data, '\n')
	select {
	case l.ch <- data:
	default: // queue full: drop rather than block control (L3)
	}
}

// run is the single writer goroutine: it preserves order, discards write
// errors and, after Close, drains what is already queued and stops.
func (l *Logger) run() {
	defer close(l.done)
	for {
		select {
		case line := <-l.ch:
			_, _ = l.w.Write(line)
		case <-l.stop:
			for {
				select {
				case line := <-l.ch:
					_, _ = l.w.Write(line)
				default:
					return
				}
			}
		}
	}
}

// Close drains the queued events and stops the writer goroutine, waiting at
// most until ctx expires. It never closes the underlying writer, and it
// returns even if the writer is blocked forever. Close is idempotent.
func (l *Logger) Close(ctx context.Context) {
	l.once.Do(func() { close(l.stop) })
	select {
	case <-l.done:
	case <-ctx.Done():
	}
}
