package logging

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// recWriter records every Write call; it is safe for concurrent use.
type recWriter struct {
	mu    sync.Mutex
	lines []string
	err   error
}

func (w *recWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return 0, w.err
	}
	w.lines = append(w.lines, string(p))
	return len(p), nil
}

func (w *recWriter) got() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.lines...)
}

// blockingWriter never completes a Write, simulating a stalled stdout.
type blockingWriter struct{}

func (blockingWriter) Write(p []byte) (int, error) {
	<-make(chan struct{}) // never
	return 0, nil
}

func TestEventWritesOneJSONLine(t *testing.T) {
	var w recWriter
	l := New(&w)

	l.Event("control_cycle", map[string]any{"unit": "C", "zones": []any{}})
	l.Close(context.Background())

	lines := w.got()
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1: %v", len(lines), lines)
	}
	line := lines[0]
	if !strings.HasSuffix(line, "\n") {
		t.Errorf("line must end with a newline: %q", line)
	}
	if strings.Contains(strings.TrimSuffix(line, "\n"), "\n") {
		t.Errorf("line must be a single line: %q", line)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(line), &obj); err != nil {
		t.Fatalf("line is not one JSON object: %v (%q)", err, line)
	}
	if obj["event"] != "control_cycle" {
		t.Errorf("event = %v, want control_cycle", obj["event"])
	}
	if obj["unit"] != "C" {
		t.Errorf("unit = %v, want C", obj["unit"])
	}
	ts, ok := obj["ts"].(string)
	if !ok {
		t.Fatalf("ts missing or not a string: %v", obj["ts"])
	}
	parsed, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		t.Errorf("ts %q is not RFC 3339: %v", ts, err)
	} else if parsed.UTC().Format(time.RFC3339) != ts {
		t.Errorf("ts %q is not in UTC", ts)
	}
}

func TestEventKeepsGivenTS(t *testing.T) {
	var w recWriter
	l := New(&w)

	l.Event("relay_command", map[string]any{"ts": "2026-11-01T06:30:00Z", "zone": "ground"})
	l.Close(context.Background())

	lines := w.got()
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1", len(lines))
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &obj); err != nil {
		t.Fatal(err)
	}
	if obj["ts"] != "2026-11-01T06:30:00Z" {
		t.Errorf("ts = %v, want the caller's value", obj["ts"])
	}
}

func TestEventDoesNotMutateCallerFields(t *testing.T) {
	var w recWriter
	l := New(&w)
	defer l.Close(context.Background())

	fields := map[string]any{"zone": "ground"}
	l.Event("relay_command", fields)
	if _, ok := fields["event"]; ok {
		t.Error("Event must not add \"event\" to the caller's map")
	}
	if _, ok := fields["ts"]; ok {
		t.Error("Event must not add \"ts\" to the caller's map")
	}
}

func TestOrderAndCompleteness(t *testing.T) {
	var w recWriter
	l := New(&w)
	const n = 200
	for i := 0; i < n; i++ {
		l.Event("tick", map[string]any{"i": i})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	l.Close(ctx)

	lines := w.got()
	if len(lines) != n {
		t.Fatalf("got %d lines, want %d", len(lines), n)
	}
	for i, line := range lines {
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("line %d is not JSON: %v", i, err)
		}
		if obj["i"] != float64(i) {
			t.Errorf("line %d out of order: i = %v", i, obj["i"])
		}
	}
}

func TestBlockedWriterNeverBlocksControl(t *testing.T) {
	// L3/F8.AC2: a stdout that cannot be written must not stop control.
	l := New(blockingWriter{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 5*queueSize; i++ { // far more than the queue holds
			l.Event("tick", map[string]any{"i": i})
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Event blocked on a stalled writer")
	}
	// Close must return even though the writer goroutine is stuck forever.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	l.Close(ctx)
}

func TestErroringWriterIsIgnored(t *testing.T) {
	w := &recWriter{err: errors.New("input/output error")} // e.g. closed stdout
	l := New(w)
	for i := 0; i < 100; i++ {
		l.Event("tick", nil)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	l.Close(ctx) // must not hang or panic on write errors
}

func TestClosedFileDescriptor(t *testing.T) {
	// A real closed stdout: writes fail fast with EPIPE/EBADF and must not
	// affect the caller or Close.
	path := filepath.Join(t.TempDir(), "out")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	l := New(f)
	l.Event("before_close", map[string]any{"zone": "ground"})
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		l.Event("after_close", nil)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	l.Close(ctx)
}

func TestCloseFlushesQueuedEvents(t *testing.T) {
	var buf bytes.Buffer
	l := New(&buf)
	const n = 50
	for i := 0; i < n; i++ {
		l.Event("tick", map[string]any{"i": i})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	l.Close(ctx)

	scanner := bufio.NewScanner(&buf)
	count := 0
	for scanner.Scan() {
		count++
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if count != n {
		t.Errorf("Close flushed %d lines, want %d", count, n)
	}
	// The underlying writer must still be usable: Close never closes it.
	if _, err := buf.WriteString("x"); err != nil {
		t.Errorf("underlying writer closed by Close: %v", err)
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	var w recWriter
	l := New(&w)
	l.Event("tick", nil)
	ctx := context.Background()
	l.Close(ctx)
	l.Close(ctx) // must not panic or block
}

func TestConcurrentEvents(t *testing.T) {
	// Run with -race: Event and Close from several goroutines.
	var w recWriter
	l := New(&w)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				l.Event("tick", map[string]any{"g": g, "i": i})
			}
		}()
	}
	wg.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	l.Close(ctx)
	if len(w.got()) == 0 {
		t.Error("no events written")
	}
}

func TestUnmarshalableFieldsAreDropped(t *testing.T) {
	var w recWriter
	l := New(&w)

	// NaN cannot be marshaled; the event is dropped rather than crashing or
	// blocking, and following events still work.
	l.Event("bad", map[string]any{"v": math.NaN()})
	l.Event("good", map[string]any{"v": 1})
	l.Close(context.Background())

	lines := w.got()
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1: %v", len(lines), lines)
	}
}

func TestSinkInterface(t *testing.T) {
	var s Sink = New(io.Discard)
	s.Event("x", nil)
}

func TestNilFields(t *testing.T) {
	var w recWriter
	l := New(&w)
	l.Event("ping", nil)
	l.Close(context.Background())
	lines := w.got()
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1", len(lines))
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &obj); err != nil {
		t.Fatal(err)
	}
	if obj["event"] != "ping" {
		t.Errorf("event = %v", obj["event"])
	}
	if _, ok := obj["ts"].(string); !ok {
		t.Errorf("ts missing: %v", obj)
	}
}
