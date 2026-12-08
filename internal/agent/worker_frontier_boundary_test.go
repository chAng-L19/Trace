package agent

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestContinuedDispatchToolReturnStopsPreparation(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store := treeCapacityAgent(t, backend, successProvider{})
			id := createTestRun(t, a)
			if _, err := a.SetPlan(id, []PlanTask{{ID: "first", Goal: "index a document"}, {ID: "second", Goal: "index another document"}}); err != nil {
				t.Fatal(err)
			}
			if err := a.setContinuedDispatch(context.Background(), id, "", true); err != nil {
				t.Fatal(err)
			}
			call := ToolCall{ID: "inflight", Name: ownershipMCPTool(t, a), Arguments: "{}"}
			responsibilityPending(t, a, id, call)
			var source continuedToolSource
			if _, err := store.Update(id, func(s *Snapshot) error {
				owners, err := a.executorOwnershipLocked(s, false)
				if err != nil {
					return err
				}
				source = continuedToolSource{RequestID: currentRequestID(s), CallID: call.ID, StartedAt: time.Now().UTC(), Owners: owners}
				s.Actions = append(s.Actions, Action{RequestID: source.RequestID, CallID: call.ID, Name: call.Name, Adapter: "mcp", Status: "started", StartedAt: source.StartedAt})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			unlock, err := store.AcquireRunLock(id)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctx = context.WithValue(ctx, continuedToolKey{}, source)
			prepared, release := make(chan struct{}), make(chan struct{})
			var once, preparedOnce sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			store.beforePersist = func(runID string) {
				if runID != id {
					preparedOnce.Do(func() { close(prepared); <-release })
				}
			}
			done := make(chan error, 1)
			go func() { _, err := a.dispatchSelectedFrontier(ctx, context.Background(), id, true); done <- err }()
			select {
			case <-prepared:
			case <-time.After(5 * time.Second):
				t.Fatal("child preparation not reached")
			}
			// This is the same boundary used when the foreground tool returns, before
			// its normal or uncertain result is archived. The Store writer is held in
			// child creation, before registration has reached its Store transaction.
			cancel()
			unblock()
			select {
			case err = <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("preparation did not stop: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("dispatch did not join")
			}
			store.beforePersist = nil
			snap, err := store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			if len(snap.Workers) != 0 {
				t.Fatal("tool return published a prepared worker")
			}
			for _, event := range snap.Events {
				if event.Type == "worker_started" {
					t.Fatal("worker started after tool return")
				}
			}
			second, _ := planTask(&snap, "second")
			if second.Started || second.WorkerID != "" || second.ChildRunID != "" {
				t.Fatal("next candidate claimed after tool return")
			}
			first, _ := planTask(&snap, "first")
			if first.DispatchPhase != "" || first.WorkerID != "" || first.Status != "pending" {
				t.Fatalf("preparation not recoverably aborted: %+v", first)
			}
		})
	}
}

func TestContinuedDispatchRechecksLiveToolOwner(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, change := range []string{"expired", "renewed", "changed-owner"} {
			t.Run(backend+"/"+change, func(t *testing.T) {
				a, store := treeCapacityAgent(t, backend, successProvider{})
				id := createTestRun(t, a)
				if _, err := a.SetPlan(id, []PlanTask{{ID: "local", Goal: "independent local operation"}, {ID: "next", Goal: "child operation"}}); err != nil {
					t.Fatal(err)
				}
				var source continuedToolSource
				if _, err := store.Update(id, func(s *Snapshot) error {
					s.Run.Status = StatusWaitingTool
					task := &s.Plan.Tasks[0]
					task.Status = "running"
					task.WorkerID = "local-owner"
					task.LocalExecution = true
					task.LeaseUntil = time.Now().Add(time.Minute)
					owners, err := a.executorOwnershipLocked(s, false)
					if err != nil {
						return err
					}
					source = continuedToolSource{RequestID: "request", CallID: "call", StartedAt: time.Now().UTC(), Owners: owners}
					s.Actions = []Action{{RequestID: source.RequestID, CallID: source.CallID, StartedAt: source.StartedAt, Name: "remote-tool", Adapter: "mcp", Status: "started"}}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				ctx := context.WithValue(context.Background(), continuedToolKey{}, source)
				_, err := store.Update(id, func(s *Snapshot) error {
					switch change {
					case "expired":
						s.Plan.Tasks[0].LeaseUntil = time.Now().Add(-time.Minute)
					case "renewed":
						s.Plan.Tasks[0].LeaseUntil = time.Now().Add(time.Hour)
					case "changed-owner":
						s.Plan.Tasks[0].WorkerID = "another-owner"
					}
					return a.claimResourcesLocked(ctx, s, s.Plan.Tasks[1], false, true)
				})
				if change == "renewed" {
					if err != nil {
						t.Fatalf("valid renewal revoked the live executor: %v", err)
					}
				} else {
					var isolated *ExecutionIsolationError
					if !errors.As(err, &isolated) {
						t.Fatalf("changed ownership admitted: %v", err)
					}
				}
			})
		}
	}
}

func TestNoContinuedIntentDoesNotSubscribeDuringTool(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store := treeCapacityAgent(t, backend, MockProvider{})
			id := createTestRun(t, a)
			call := ToolCall{ID: "plain", Name: ownershipMCPTool(t, a), Arguments: "{}"}
			responsibilityPending(t, a, id, call)
			snap, err := a.executeAction(context.Background(), id, call.ID, "mcp", nil, func() ToolResult {
				store.eventViewMu.Lock()
				subscribed := len(store.scheduling) > 0
				store.eventViewMu.Unlock()
				if subscribed {
					t.Error("default tool subscribed to optional continued dispatch")
				}
				return ToolResult{Stdout: "original receipt"}
			})
			if err != nil || len(snap.Actions) != 1 || snap.Actions[0].Result == nil || snap.Actions[0].Result.Stdout != "original receipt" {
				t.Fatalf("default tool changed: %v", err)
			}
		})
	}
}
