package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestRecordedReadsNeverRevalidateOrWrite(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, s := treeCapacityAgent(t, backend, MockProvider{})
			id := createTestRun(t, a)
			snap, err := s.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			snap.Evidence = []Evidence{{ID: "invalid", Verification: "verified"}}
			snap.Actions = []Action{{RequestID: "r", CallID: "c", Status: "completed", Result: &ToolResult{Stdout: "saved"}}}
			addEvent(&snap, "action_started", "recorded", map[string]string{"request_id": "r", "call_id": "c"})
			if err = s.saveLocked(snap); err != nil {
				t.Fatal(err)
			}
			original, err := s.loadRawLocked(id)
			if err != nil {
				t.Fatal(err)
			}
			before := valueHash(original)
			s.beforePersist = func(string) { t.Fatal("read tried to persist") }
			defer func() { s.beforePersist = nil }()
			got, err := s.RecordedSnapshot(context.Background(), id, snap.Run.EventSeq)
			if err != nil || len(got.Actions) != 1 || len(got.Events) != 1 || got.Evidence[0].Verification != "verified" {
				t.Fatalf("recorded read: %+v %v", got, err)
			}
			if _, _, err = s.TimelineEvents(context.Background(), id, 5); err != nil {
				t.Fatal(err)
			}
			if _, err = s.RecordedSnapshot(context.Background(), id, 999999); err != nil {
				t.Fatal(err)
			}
			after, err := s.loadRawLocked(id)
			if err != nil {
				t.Fatal(err)
			}
			if valueHash(after) != before {
				t.Fatal("recorded read altered durable state")
			}
		})
	}
}

func TestTimelineWindowPinsConcurrentAppend(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, s := treeCapacityAgent(t, backend, MockProvider{})
			id := createTestRun(t, a)
			events := make([]Event, 1000)
			for i := range events {
				events[i] = Event{Type: "model_stream", Summary: "history", Data: strings.Repeat("x", 1000)}
			}
			if err := s.AppendEvents(id, events); err != nil {
				t.Fatal(err)
			}
			before, err := s.Observe(id)
			if err != nil {
				t.Fatal(err)
			}
			other, err := NewStore(s.root)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			s.beforeRecordedRead = func(string) {
				if err := other.AppendEvents(id, []Event{{Type: "model_stream", Summary: "after-watermark"}}); err != nil {
					t.Fatal(err)
				}
			}
			run, window, err := s.TimelineEvents(context.Background(), id, 5)
			if err != nil || run.EventSeq != before.Run.EventSeq || len(window) != 5 {
				t.Fatalf("watermark changed: %d/%d events=%d err=%v", run.EventSeq, before.Run.EventSeq, len(window), err)
			}
			for _, e := range window {
				if e.Summary == "after-watermark" || e.Sequence <= run.EventSeq-5 || e.Sequence > run.EventSeq {
					t.Fatal("unbounded or uncommitted frame")
				}
			}
			s.beforeRecordedRead = nil
			run, next, err := s.TimelineEvents(context.Background(), id, 1)
			if err != nil || len(next) != 1 || next[0].Summary != "after-watermark" || run.EventSeq != before.Run.EventSeq+1 {
				t.Fatalf("next generation missing: %+v %v", next, err)
			}
		})
	}
}

type cancelRecordedReader struct {
	io.Reader
	cancel context.CancelFunc
	bytes  int
}

func (r *cancelRecordedReader) Read(p []byte) (int, error) {
	if len(p) > 512 {
		p = p[:512]
	}
	n, err := r.Reader.Read(p)
	r.bytes += n
	if r.bytes > 4096 {
		r.cancel()
	}
	return n, err
}
func TestRecordedWindowCancelsColdRead(t *testing.T) {
	raw, err := json.Marshal(Snapshot{Run: Run{ID: "fixture", EventSeq: 100}, Requests: []ModelRequest{{Messages: []Message{{Content: strings.Repeat("large history ", 100000)}}}}, Events: []Event{{Sequence: 100, Summary: "tail"}}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	source := &cancelRecordedReader{Reader: strings.NewReader(string(raw)), cancel: cancel}
	_, err = recordedJSON(ctx, source, 0, 5, false, 100)
	if !errors.Is(err, context.Canceled) || source.bytes > 8192 {
		t.Fatalf("cold read did not cancel: bytes=%d err=%v", source.bytes, err)
	}
}
