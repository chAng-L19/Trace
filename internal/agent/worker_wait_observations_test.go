package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func workerWaitBatches(t *testing.T, id string, request ModelRequest) []workerObservationBatch {
	t.Helper()
	_, raw, found := strings.Cut(requestRuntimeObservations(id, request), workerObservationBatchHeader)
	if !found {
		return nil
	}
	var batches []workerObservationBatch
	if err := json.NewDecoder(strings.NewReader(raw)).Decode(&batches); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, batch := range batches {
		n += len(batch.Evidence) + len(batch.Actions)
	}
	if n > workerObservationBatchLimit {
		t.Fatalf("unread page exceeded shared budget: %d", n)
	}
	return batches
}

func saveWorkerWaitFacts(t *testing.T, store *Store, w AgentWorker, labels ...string) {
	t.Helper()
	if _, err := store.Update(w.RunID, func(s *Snapshot) error {
		for _, label := range labels {
			requestID := "request-" + label
			s.Requests = append(s.Requests, ModelRequest{ID: requestID})
			result := ToolResult{Stdout: label}
			raw, err := json.Marshal(result)
			if err != nil {
				return err
			}
			s.Actions = append(s.Actions, Action{RequestID: requestID, CallID: label, Name: "exec", Status: "completed", Result: &result})
			appendToolResult(s, label, string(raw), "runtime_observation")
		}
		s.Run.Status = StatusRunning
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func recordWorkerWaitResponse(t *testing.T, store *Store, id string, request ModelRequest, responseErr string, calls ...ToolCall) {
	t.Helper()
	if _, err := store.Update(id, func(s *Snapshot) error {
		response := ModelResponse{Content: "continue independent work", ToolCalls: calls}
		s.Responses = append(s.Responses, ResponseRecord{RequestID: request.ID, Response: response, Error: responseErr})
		if responseErr == "" {
			s.Messages = append(s.Messages, Message{Role: "assistant", RequestID: request.ID, Content: response.Content, ToolCalls: calls})
		}
		if len(calls) > 0 {
			s.Run.Status = StatusWaitingTool
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerWaitObservationPagesResumeAfterSuccessfulResponse(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, failed := range []string{"unanswered", "provider failed", "context canceled"} {
			t.Run(backend+"/"+failed, func(t *testing.T) {
				a, store, id, workers := workerWaitFixture(t, backend, 1)
				w := workers[0]
				unlock, err := store.AcquireRunLock(w.RunID)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
				labels := make([]string, 2*workerObservationPageSize+3)
				for i := range labels {
					labels[i] = fmt.Sprintf("unique-observation-%02d", i)
				}
				saveWorkerWaitFacts(t, store, w, labels...)
				seen := map[string]int{}
				consume := func(request ModelRequest, from, through int, more bool) {
					t.Helper()
					batches := workerWaitBatches(t, id, request)
					if len(batches) != 1 {
						t.Fatalf("missing unread range: %+v", batches)
					}
					batch := batches[0]
					if batch.RunID != w.RunID || batch.WorkerID != w.ID || batch.From.Evidence != from || batch.From.Actions != from || batch.Through.Evidence != through || batch.Through.Actions != through || batch.More != more {
						t.Fatalf("incorrect unread range: %+v", batch)
					}
					for _, row := range batch.Evidence {
						if row.SourceSequence == 0 || row.ContentHash == "" || row.RequestID == "" || !strings.Contains(row.Summary, row.CallID) {
							t.Fatalf("missing original source: %+v", row)
						}
						seen[row.CallID]++
					}
					for _, row := range batch.Actions {
						if row.Kind != "saved_action_result" || !strings.Contains(row.Summary, row.CallID) {
							t.Fatalf("missing action preview: %+v", row)
						}
						seen["action-"+row.CallID]++
					}
					recordWorkerWaitResponse(t, a.store, id, request, "")
				}
				first, err := a.preparePiRequest(context.Background(), id)
				if err != nil {
					t.Fatal(err)
				}
				consume(first, 0, workerObservationPageSize, true)
				second, err := a.preparePiRequest(context.Background(), id)
				if err != nil {
					t.Fatal(err)
				}
				if failed != "unanswered" {
					recordWorkerWaitResponse(t, store, id, second, failed)
				}
				// New facts after the failed/incomplete page must remain behind its cursor.
				labels = append(labels, "unique-after-failed-page")
				saveWorkerWaitFacts(t, store, w, labels[len(labels)-1])
				reopened, err := NewStore(store.root)
				if err != nil {
					t.Fatal(err)
				}
				defer reopened.Close()
				resumed := *a
				resumed.store = reopened
				a = &resumed
				retry, err := a.preparePiRequest(context.Background(), id)
				if err != nil {
					t.Fatal(err)
				}
				if valueHash(workerWaitBatches(t, id, second)[0].Through) != valueHash(workerWaitBatches(t, id, retry)[0].Through) {
					t.Fatal("failed request consumed its unread page")
				}
				consume(retry, workerObservationPageSize, 2*workerObservationPageSize, true)
				// Finish with the already-owned child lock; the unread tail outlives settlement.
				if _, err := a.runChildOperation(context.Background(), id, w, func(_ *Agent, _ context.Context, runID string) (Snapshot, error) {
					return reopened.Update(runID, func(s *Snapshot) error { s.Run.Status, s.Run.Error = StatusFailed, "fixture finished"; return nil })
				}); err != nil {
					t.Fatal(err)
				}
				tail, err := a.preparePiRequest(context.Background(), id)
				if err != nil {
					t.Fatal(err)
				}
				consume(tail, 2*workerObservationPageSize, len(labels), false)
				for _, label := range labels {
					if seen[label] != 1 || seen["action-"+label] != 1 {
						t.Fatalf("source lost or repeated across consumed pages: %s %+v", label, seen)
					}
				}
				next, err := a.preparePiRequest(context.Background(), id)
				if err != nil {
					t.Fatal(err)
				}
				if len(workerWaitBatches(t, id, next)) != 0 {
					t.Fatal("consumed terminal history repeated")
				}
			})
		}
	}
}

func TestWorkerWaitObservationPageBudgetSharesLiveAndTerminalSources(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, id, workers := workerWaitFixture(t, backend, 4)
			for _, w := range workers {
				unlock, err := store.AcquireRunLock(w.RunID)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
				labels := make([]string, workerObservationPageSize+3)
				for i := range labels {
					labels[i] = fmt.Sprintf("%s-source-%02d", w.ID, i)
				}
				saveWorkerWaitFacts(t, store, w, labels...)
			}
			// Large terminal history is registered first, ahead of three live sources.
			if _, err := a.runChildOperation(context.Background(), id, workers[0], func(_ *Agent, _ context.Context, runID string) (Snapshot, error) {
				return store.Update(runID, func(s *Snapshot) error { s.Run.Status = StatusFailed; return nil })
			}); err != nil {
				t.Fatal(err)
			}
			seen := map[string]int{}
			for page := 0; page < 4; page++ {
				request, err := a.preparePiRequest(context.Background(), id)
				if err != nil {
					t.Fatal(err)
				}
				batches := workerWaitBatches(t, id, request)
				if page == 0 && len(batches) != 4 {
					t.Fatalf("terminal history starved a live source: %+v", batches)
				}
				for _, batch := range batches {
					for _, row := range batch.Evidence {
						seen[row.CallID]++
					}
					for _, row := range batch.Actions {
						seen["action-"+row.CallID]++
					}
					if batch.More != (batch.Through.Evidence < batch.AvailableThrough.Evidence || batch.Through.Actions < batch.AvailableThrough.Actions || len(batch.Through.PendingActions) > 0) {
						t.Fatalf("incorrect intermediate more marker: %+v", batch)
					}
				}
				recordWorkerWaitResponse(t, store, id, request, "")
			}
			for _, w := range workers {
				for i := 0; i < workerObservationPageSize+3; i++ {
					label := fmt.Sprintf("%s-source-%02d", w.ID, i)
					if seen[label] != 1 || seen["action-"+label] != 1 {
						t.Fatalf("shared budget skipped/repeated %s: %+v", label, seen)
					}
				}
			}
		})
	}
}

func TestWorkerWaitObservationPageRetainsPendingActionResult(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, id, workers := workerWaitFixture(t, backend, 1)
			w := workers[0]
			unlock, err := store.AcquireRunLock(w.RunID)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			if _, err := store.Update(w.RunID, func(s *Snapshot) error {
				s.Actions = append(s.Actions, Action{RequestID: "pending-request", CallID: "pending-first", Name: "exec", Status: "started"})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			labels := make([]string, workerObservationPageSize+1)
			for i := range labels {
				labels[i] = fmt.Sprintf("after-pending-%02d", i)
			}
			saveWorkerWaitFacts(t, store, w, labels...)
			first, err := a.preparePiRequest(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			batches := workerWaitBatches(t, id, first)
			if len(batches) != 1 || len(batches[0].Actions) != workerObservationPageSize || len(batches[0].Through.PendingActions) != 1 || batches[0].Through.PendingActions[0] != 1 {
				t.Fatalf("pending call blocked or lost later saved calls: %+v", batches)
			}
			recordWorkerWaitResponse(t, store, id, first, "")
			if _, err := store.Update(w.RunID, func(s *Snapshot) error {
				s.Actions[0].Status = "uncertain"
				s.Actions[0].Result = &ToolResult{Stdout: "unique-late-uncertain-result", OutcomeUncertain: true}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			before, err := store.Load(w.RunID)
			if err != nil {
				t.Fatal(err)
			}
			second, err := a.preparePiRequest(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			batches = workerWaitBatches(t, id, second)
			if len(batches) != 1 || len(batches[0].Actions) != 2 || batches[0].Actions[0].CallID != "pending-first" || !batches[0].Actions[0].OutcomeUncertain || !strings.Contains(batches[0].Actions[0].Summary, "unique-late-uncertain-result") || len(batches[0].Through.PendingActions) != 0 || batches[0].More {
				t.Fatalf("in-place uncertain result or page tail lost: %+v", batches)
			}
			after, err := store.Load(w.RunID)
			if err != nil || valueHash(before) != valueHash(after) {
				t.Fatalf("observation projection changed/replayed source: %v", err)
			}
		})
	}
}

func TestWorkerWaitRecoveredOriginalRequestKeepsQuietUnreadRange(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, id, workers := workerWaitFixture(t, backend, 1)
			w := workers[0]
			unlock, err := store.AcquireRunLock(w.RunID)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			labels := make([]string, workerObservationPageSize+2)
			for i := range labels {
				labels[i] = fmt.Sprintf("before-recovery-%02d", i)
			}
			saveWorkerWaitFacts(t, store, w, labels...)
			request, err := a.preparePiRequest(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			call := ToolCall{ID: "recover-wait", Name: "worker_wait", Arguments: `{"seconds":30}`}
			recordWorkerWaitResponse(t, store, id, request, "", call)
			saveWorkerWaitFacts(t, store, w, "quiet-unique-A", "quiet-unique-B", "quiet-unique-C")
			reopened, err := NewStore(store.root)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			resumed := *a
			resumed.store = reopened
			loop := &piTurns{a: &resumed, id: id}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			turn, err := loop.Recover(ctx)
			if err != nil || turn == nil || len(turn.Calls) != 1 || loop.request.ID != request.ID || valueHash(loop.request.Messages) != valueHash(request.Messages) {
				t.Fatalf("recovered wait changed original request: %+v %v", turn, err)
			}
			done := make(chan error, 1)
			go func() {
				defer close(done)
				outcome, err := loop.Execute(ctx, turn.Calls[0], false, false)
				if err == nil && outcome.IsError {
					err = fmt.Errorf("recovered wait returned error: %s", outcome.Content)
				}
				if err == nil {
					err = loop.Result(ctx, turn.Calls[0], outcome)
				}
				done <- err
			}()
			defer func() { cancel(); <-done }()
			awaitNaturalWaitSubscription(t, ctx, reopened, id, done)
			select {
			case err := <-done:
				t.Fatalf("quiet saved results woke recovered wait: %v", err)
			case <-time.After(50 * time.Millisecond):
			}
			if _, err := resumed.SendWorkerMessageRelated(id, w.ID, "parent", "substantive recovery handoff", "report", ""); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("message did not wake recovered scheduling wait")
			}
			next, err := resumed.preparePiRequest(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			batches := workerWaitBatches(t, id, next)
			if len(batches) != 1 || batches[0].From.Evidence != workerObservationPageSize || len(batches[0].Evidence) != 5 {
				t.Fatalf("recovery skipped original unread range: %+v", batches)
			}
			for _, label := range []string{"quiet-unique-A", "quiet-unique-B", "quiet-unique-C"} {
				found := false
				for _, row := range batches[0].Evidence {
					found = found || strings.Contains(row.Summary, label)
				}
				if !found {
					t.Fatalf("next model view lost %s", label)
				}
			}
		})
	}
}
