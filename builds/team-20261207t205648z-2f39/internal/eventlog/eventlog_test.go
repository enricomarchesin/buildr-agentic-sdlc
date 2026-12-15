package eventlog

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// writer keeps every line it is given, and can be made to block on its first
// line or to fail every write.
type writer struct {
	mu      sync.Mutex
	got     []string
	entered chan struct{} // closed when the first line reaches Write
	release chan struct{} // closed to let the first Write return
	fail    error
}

func (w *writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	first := len(w.got) == 0
	w.mu.Unlock()
	if first && w.entered != nil {
		close(w.entered)
		<-w.release
	}
	if w.fail != nil {
		return 0, w.fail
	}
	w.mu.Lock()
	w.got = append(w.got, string(p))
	w.mu.Unlock()
	return len(p), nil
}

func (w *writer) lines() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.got)
}

func TestEventWritesOneJSONLine(t *testing.T) {
	w := &writer{}
	log := New(w)
	log.Event("relay_command", map[string]any{"zone": "ground", "on": true})
	log.Flush(time.Second)

	got := w.lines()
	if len(got) != 1 {
		t.Fatalf("got %d lines, want 1: %q", len(got), got)
	}
	var event map[string]any
	if err := json.Unmarshal([]byte(got[0]), &event); err != nil {
		t.Fatalf("line is not JSON: %v (%q)", err, got[0])
	}
	if event["event"] != "relay_command" {
		t.Errorf("event = %v, want relay_command", event["event"])
	}
	if event["zone"] != "ground" || event["on"] != true {
		t.Errorf("fields = %v, want zone ground and on true", event)
	}
	ts, ok := event["ts"].(string)
	if !ok {
		t.Fatalf("ts = %v, want a string", event["ts"])
	}
	stamp, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		t.Fatalf("ts %q is not RFC 3339: %v", ts, err)
	}
	if !strings.HasSuffix(ts, "Z") {
		t.Errorf("ts %q is not in UTC", ts)
	}
	if time.Since(stamp) > time.Minute {
		t.Errorf("ts %q is not now", ts)
	}
}

func TestNilLoggerDoesNothing(t *testing.T) {
	var log *Logger
	log.Event("relay_command", nil) // must not panic
	log.Flush(time.Second)          // must not panic or block
}

func TestWriteErrorsAreIgnored(t *testing.T) {
	w := &writer{fail: errors.New("stdout closed")}
	log := New(w)
	for i := range 10 {
		log.Event("relay_command", map[string]any{"n": i})
	}
	done := make(chan struct{})
	go func() {
		log.Flush(time.Second)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Flush did not return after write errors")
	}
	if got := w.lines(); len(got) != 0 {
		t.Errorf("wrote %d lines although every write fails", len(got))
	}
}

func TestEventNeverBlocksTheCaller(t *testing.T) {
	w := &writer{entered: make(chan struct{}), release: make(chan struct{})}
	log := New(w)
	log.Event("startup", nil)
	<-w.entered // the writer goroutine is stuck on its first line

	done := make(chan struct{})
	go func() {
		for i := range queueSize + 100 {
			log.Event("sensor_stale", map[string]any{"n": i})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Event blocked while stdout was stuck")
	}

	// Lines past the full queue are dropped, never kept forever.
	close(w.release)
	log.Flush(time.Second)
	if got := len(w.lines()); got > queueSize+1 {
		t.Errorf("wrote %d lines, want at most %d", got, queueSize+1)
	}
}

func TestFlushWritesQueuedLines(t *testing.T) {
	w := &writer{}
	log := New(w)
	for _, name := range []string{"startup", "relay_command", "shutdown"} {
		log.Event(name, nil)
	}
	log.Flush(5 * time.Second)

	got := w.lines()
	if len(got) != 3 {
		t.Fatalf("got %d lines after Flush, want 3: %q", len(got), got)
	}
	for i, name := range []string{"startup", "relay_command", "shutdown"} {
		var event struct {
			Event string `json:"event"`
		}
		if err := json.Unmarshal([]byte(got[i]), &event); err != nil {
			t.Fatalf("line %d is not JSON: %v", i, err)
		}
		if event.Event != name {
			t.Errorf("line %d event = %q, want %q", i, event.Event, name)
		}
	}
}

func TestFlushGivesUpAfterTimeout(t *testing.T) {
	w := &writer{entered: make(chan struct{}), release: make(chan struct{})}
	log := New(w)
	log.Event("relay_command", nil)
	<-w.entered

	start := time.Now()
	log.Flush(50 * time.Millisecond)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("Flush took %s, want about 50ms", elapsed)
	}
	close(w.release)
}
