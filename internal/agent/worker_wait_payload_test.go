package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestWorkerWaitReceiptBoundsAndPreservesLedgers(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, id, workers := workerWaitFixture(t, backend, 3)
			for _, w := range workers {
				unlock, err := store.AcquireRunLock(w.RunID)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
			}
			request, err := a.preparePiRequest(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range workers {
				if _, err := store.Update(w.RunID, func(s *Snapshot) error {
					text := strings.Repeat("原始工具观察", 200)
					appendToolResult(s, "payload-"+w.ID, text, "runtime_observation")
					s.Actions = append(s.Actions, Action{CallID: "payload-" + w.ID, Status: "completed", Result: &ToolResult{Stdout: text}})
					s.WorkerCheckpoint = &WorkerCheckpoint{Summary: text, WorkerHandoff: WorkerHandoff{Progress: text, NextAction: text, EvidenceIDs: []string{"one", "two", "three", "four"}}}
					s.Run.Status = StatusRunning
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			history := make([]AgentWorker, 32)
			for i := range history {
				key := fmt.Sprintf("history-%d", i)
				child := createTestRun(t, a)
				if _, err := store.Update(child, func(s *Snapshot) error {
					s.Run.ParentRunID, s.Run.ParentTaskID, s.Run.Status = id, key, StatusCompleted
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				history[i] = AgentWorker{ID: key, TaskID: key, RunID: child, Status: "completed", CleanupStatus: "completed", Error: strings.Repeat("old worker body", 40)}
			}
			if _, err := store.Update(id, func(s *Snapshot) error {
				for _, w := range history {
					s.Plan.Tasks = append(s.Plan.Tasks, PlanTask{ID: w.TaskID, Goal: strings.Repeat("old plan body", 40), Status: "completed"})
					s.Workers = append(s.Workers, w)
					s.WorkerMessages = append(s.WorkerMessages, WorkerMessage{ID: w.ID, Content: strings.Repeat("old message body", 40), Delivered: true})
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := a.SendWorkerMessageRelated(id, workers[0].ID, "parent", strings.Repeat("new handoff", 1000), "report", ""); err != nil {
				t.Fatal(err)
			}
			before, err := store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			ctx := workerObservationContext(context.Background(), id, request)
			value, err := a.builtin(ctx, id, ToolCall{Name: "worker_wait", Arguments: `{"seconds":5}`})
			if err != nil {
				t.Fatal(err)
			}
			view := value.(map[string]any)
			for _, key := range []string{"plan", "worker_activity", "help_requests", "capacity", "occupied", "free"} {
				if _, ok := view[key]; ok {
					t.Fatalf("wait repeated a broad or ambiguous projection: %s", key)
				}
			}
			raw, err := json.Marshal(value)
			if err != nil || len(raw) > 8192 || strings.Contains(string(raw), "old plan body") || strings.Contains(string(raw), "old worker body") || strings.Contains(string(raw), "old message body") {
				t.Fatalf("wait payload was not bounded to current work: bytes=%d err=%v", len(raw), err)
			}
			rows := view["saved_observations"].([]WorkerObservation)
			if len(rows) != 3 || len(view["workers"].([]workerWaitWorker)) != 3 || view["running_children"] != 3 || view["worker_total"] != 35 {
				t.Fatalf("wait lost current scheduling facts: %+v", view)
			}
			for _, row := range rows {
				if row.LatestEvidence == nil || row.LatestEvidence.CallID != "payload-"+row.WorkerID || !row.LatestEvidence.Truncated || len(row.LatestEvidence.Summary) > 160 || row.LatestAction != nil || row.Checkpoint == nil || !row.Checkpoint.Truncated {
					t.Fatalf("brief observation lost source or truncation information: %+v", row)
				}
			}
			after, err := store.Load(id)
			if err != nil || valueHash(before) != valueHash(after) {
				t.Fatalf("wait summary mutated the parent ledger: %v", err)
			}
			full, err := a.runningWorkerObservations(ctx, id)
			if err != nil || len(full) != 3 || (len(full[0].LatestEvidence.Summary) <= 160 || len(full[0].LatestEvidence.Summary) > 1024) || full[0].LatestAction == nil || len(full[0].Checkpoint.EvidenceIDs) != 4 {
				t.Fatalf("brief wait summary changed the model observation projection: %+v %v", full, err)
			}
			next, err := a.preparePiRequest(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			current, err := store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			view, err = a.compactWorkerWait(workerObservationContext(context.Background(), id, next), current, "timeout")
			if err != nil || len(view["saved_observations"].([]WorkerObservation)) != 0 || len(view["messages"].([]workerWaitMessage)) != 0 || len(view["workers"].([]workerWaitWorker)) != 3 {
				t.Fatalf("already supplied observations/history were echoed: %+v %v", view, err)
			}
		})
	}
}
