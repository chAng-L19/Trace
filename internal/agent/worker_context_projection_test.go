package agent

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestWorkerContextSourceProjectionKeepsExecutionLedger(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			store, snap := provenanceHistoryFixture(t, backend)
			a := &Agent{store: store}
			call := ToolCall{ID: "call", Name: "read", Arguments: "{}"}
			action := Action{RequestID: "first", CallID: call.ID, Name: call.Name, Arguments: call.Arguments}
			full, err := store.Update(snap.Run.ID, func(s *Snapshot) error {
				s.Actions = []Action{action}
				response := ModelResponse{Content: "answer", Thinking: "reasoning", ToolCalls: []ToolCall{call}}
				s.Responses = []ResponseRecord{
					{RequestID: "first", Response: response, CreatedAt: s.Run.CreatedAt},
					{RequestID: "second", Response: response, Error: "interrupted"},
				}
				addEvent(s, "model_stream", "source event", "full payload")
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}

			samples := func() map[string]int64 {
				counts := make(map[string]int64)
				for _, stage := range store.StoreDiagnostics().Stages {
					counts[stage.Stage] = stage.Samples
				}
				return counts
			}
			before := samples()
			store.afterUpdatePrefetch = func() { t.Error("worker source hydrated the full JSON root via Load") }
			got, err := a.loadWorkerContextSource(snap.Run.ID)
			store.afterUpdatePrefetch = nil
			if err != nil {
				t.Fatal(err)
			}
			after := samples()
			for _, stage := range []string{"load_verify", "source_verify"} {
				if delta := after[stage] - before[stage]; delta != 1 {
					t.Fatalf("%s samples increased by %d, want 1", stage, delta)
				}
			}
			if !reflect.DeepEqual(got.Messages, full.Messages) || !reflect.DeepEqual(got.Events, full.Events) || !reflect.DeepEqual(got.Actions, full.Actions) {
				t.Fatal("worker source lost top-level messages, events or actions")
			}
			wantRequests := []ModelRequest{{ID: "first", Purpose: "execute"}, {ID: "second", Purpose: "execute"}}
			wantResponses := []ResponseRecord{
				{RequestID: "first", Response: ModelResponse{ToolCalls: []ToolCall{call}}, CreatedAt: full.Run.CreatedAt},
				{RequestID: "second", Response: ModelResponse{ToolCalls: []ToolCall{call}}, Error: "interrupted"},
			}
			if !reflect.DeepEqual(got.Requests, wantRequests) || !reflect.DeepEqual(got.Responses, wantResponses) {
				t.Fatal("worker source retained provider payloads or lost response ownership")
			}
			if !actionMatchesResponse(&got, action) {
				t.Fatal("recorded tool call no longer matches its action")
			}
			action.RequestID = "second"
			if actionMatchesResponse(&got, action) {
				t.Fatal("errored response admitted a tool call")
			}
		})
	}
}

func TestWorkerContextSourceProjectionRechecksCAS(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			store, snap := provenanceHistoryFixture(t, backend)
			a := &Agent{store: store}
			if _, err := a.loadWorkerContextSource(snap.Run.ID); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(store.root, "request_messages", snap.Run.ID)
			files, err := os.ReadDir(dir)
			if err != nil || len(files) != 1 {
				t.Fatalf("expected one shared message, got %d: %v", len(files), err)
			}
			path := filepath.Join(dir, files[0].Name())
			raw := migrationFile(t, path)
			changed := bytes.Replace(raw, []byte("original"), []byte("tampered"), 1)
			if bytes.Equal(raw, changed) || len(raw) != len(changed) {
				t.Fatal("expected a same-size change to the archived message")
			}
			if err := os.WriteFile(path, changed, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := a.loadWorkerContextSource(snap.Run.ID); err == nil {
				t.Fatal("next worker projection trusted changed CAS bytes")
			}
		})
	}
}

func TestWorkerContextSourceProjectionCommitsRevocation(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			store, snap := provenanceHistoryFixture(t, backend)
			a := &Agent{store: store}
			// Seed stale verification without letting Update revoke it first.
			snap.Plan.Tasks = []PlanTask{{ID: "proof", Status: "verified", SuccessContains: "missing", EvidenceIDs: []string{"absent"}}}
			unlock, err := store.acquireStoreLock()
			if err != nil {
				t.Fatal(err)
			}
			err = store.savePreparedLocked(snap)
			unlock()
			if err != nil {
				t.Fatal(err)
			}
			got, err := a.loadWorkerContextSource(snap.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Plan.Tasks) != 1 || got.Plan.Tasks[0].Status != "completed" || len(got.Requests) != 2 || got.Requests[0].Messages != nil {
				t.Fatal("worker projection retained stale verification or full reload history")
			}

			// A public Load could repair a missing commit and mask the regression.
			unlock, err = store.acquireStoreLock()
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			stored, err := store.loadRawLocked(snap.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(stored.Plan.Tasks) != 1 || stored.Plan.Tasks[0].Status != "completed" || len(stored.Events) != 1 || stored.Events[0].Type != "verification_invalidated" {
				t.Fatal("worker source did not persist the revocation exactly once")
			}
			if !reflect.DeepEqual(stored.Requests, snap.Requests) || !reflect.DeepEqual(stored.Messages, snap.Messages) {
				t.Fatal("worker source persisted a trimmed archive during revocation")
			}
		})
	}
}
