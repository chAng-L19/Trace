package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func workerWaitFixture(t *testing.T, backend string, count int) (*Agent, *Store, string, []AgentWorker) {
	t.Helper()
	a, store := treeCapacityAgent(t, backend, MockProvider{})
	id := createTestRun(t, a)
	if _, err := a.SetPlanCapacity(id, count); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SetPlan(id, capacityTasks(count)); err != nil {
		t.Fatal(err)
	}
	workers := make([]AgentWorker, 0, count)
	for i := 0; i < count; i++ {
		_, w := capacityFixtureChild(t, a, id, fmt.Sprint(i))
		workers = append(workers, w)
	}
	return a, store, id, workers
}

func TestWorkerWaitContinuesSelectedFrontierAfterSlotRelease(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, id, workers := workerWaitFixture(t, backend, 1)
			if _, err := a.UpdatePlan(id, []PlanTask{{ID: "next", Goal: "review appendix"}}, "append"); err != nil {
				t.Fatal(err)
			}
			if err := a.setContinuedDispatch(context.Background(), id, "next", true); err != nil {
				t.Fatal(err)
			}
			if err := settlementOperation(t, a, store, id, workers[0], func(child *Snapshot) {
				child.Run.Status = StatusCompleted
			}); err != nil {
				t.Fatal(err)
			}
			_, err := a.waitWorkerEvents(context.Background(), id, 15, nil, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			parent, err := store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			task, err := planTask(&parent, "next")
			if err != nil || !task.Started || task.ChildRunID == "" {
				t.Fatalf("saved continuous selection did not use the released slot: %+v %v", task, err)
			}
			if _, err := waitAllTestWorkers(a, context.Background(), id, 5); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWorkerWaitIgnoresOrdinaryActivity(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, mode := range []string{"tool", "natural"} {
			t.Run(backend+"/"+mode, func(t *testing.T) {
				a, store, id, workers := workerWaitFixture(t, backend, 1)
				w := workers[0]
				unlock, err := store.AcquireRunLock(w.RunID)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
				request, err := a.preparePiRequest(context.Background(), id)
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				ctx = workerObservationContext(ctx, id, request)
				baseline := ctx.Value(workerObservationBaselineKey{}).(workerObservationBaseline)
				before := baseline.wakeups[w.ID]
				writeResult := func(callID string) {
					t.Helper()
					if _, err := store.Update(w.RunID, func(s *Snapshot) error {
						requestID := "request-" + callID
						call := ToolCall{ID: callID, Name: "exec", Arguments: "{}"}
						s.Requests = append(s.Requests, ModelRequest{ID: requestID})
						s.Responses = append(s.Responses, ResponseRecord{RequestID: requestID, Response: ModelResponse{ToolCalls: []ToolCall{call}}})
						result := ToolResult{Stdout: callID}
						raw, err := json.Marshal(result)
						if err != nil {
							return err
						}
						s.Actions = append(s.Actions, Action{RequestID: requestID, CallID: callID, Name: call.Name, Arguments: call.Arguments, Status: "completed", Result: &result})
						appendToolResult(s, callID, string(raw), "executed")
						s.Run.Status = StatusRunning
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				}
				// Ordinary results saved during model inference also stay queued.
				writeResult("during-model")
				var reason string
				done := make(chan error, 1)
				go func() {
					if mode == "natural" {
						done <- a.waitPiWorkers(ctx, id)
					} else {
						_, err := a.waitWorkers(ctx, id, 30, &reason)
						done <- err
					}
					close(done)
				}()
				defer func() { cancel(); <-done }()
				awaitNaturalWaitSubscription(t, ctx, store, id, done)
				for _, callID := range []string{"during-wait-one", "during-wait-two", "during-wait-three"} {
					writeResult(callID)
				}
				// Cross the existing two-second cross-process observation fallback.
				select {
				case err := <-done:
					t.Fatalf("ordinary activity woke %s wait: reason=%s err=%v", mode, reason, err)
				case <-time.After(2500 * time.Millisecond):
				}
				if _, err := a.SendWorkerMessageRelated(id, w.ID, "parent", "substantive handoff", "report", ""); err != nil {
					t.Fatal(err)
				}
				select {
				case err := <-done:
					if err != nil || mode == "tool" && reason != "state_changed" {
						t.Fatalf("durable message did not wake promptly: %s %v", reason, err)
					}
				case <-time.After(time.Second):
					t.Fatal("durable message waited for the polling fallback")
				}
				if baseline.wakeups[w.ID] != before {
					t.Fatal("wait mutated the archived request baseline")
				}
				next, err := a.preparePiRequest(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				for _, callID := range []string{"during-model", "during-wait-one", "during-wait-two", "during-wait-three"} {
					if !strings.Contains(requestRuntimeObservations(id, next), callID) {
						t.Fatalf("quiet activity disappeared from the next model request: %s", callID)
					}
				}
				child, err := store.Load(w.RunID)
				if err != nil || len(child.Evidence) != 4 || len(child.Actions) != 4 || child.Evidence[3].Verification != "verified" {
					t.Fatalf("waiting changed or replayed saved activity: %+v %v", child.Actions, err)
				}
			})
		}
	}
}

func TestWorkerWaitSeesMilestonesSavedDuringModel(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, milestone := range []string{"checkpoint", "finding_update", "check_update", "uncertain_action"} {
			t.Run(backend+"/"+milestone, func(t *testing.T) {
				a, store, id, workers := workerWaitFixture(t, backend, 1)
				w := workers[0]
				unlock, err := store.AcquireRunLock(w.RunID)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
				if _, err := store.Update(w.RunID, func(s *Snapshot) error {
					s.Findings = []Finding{{ID: "finding", Status: "candidate"}}
					s.Checks = []VerificationCheck{{RequirementID: "requirement", Status: "pending"}}
					appendToolResult(s, "existing", "original observation", "executed")
					s.Run.Status = StatusRunning
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				request, err := a.preparePiRequest(context.Background(), id)
				if err != nil {
					t.Fatal(err)
				}
				child, err := store.Update(w.RunID, func(s *Snapshot) error {
					switch milestone {
					case "checkpoint":
						s.WorkerCheckpoint = &WorkerCheckpoint{WorkerHandoff: WorkerHandoff{Progress: "new handoff", NextAction: "continue original execution"}}
					case "finding_update":
						s.Findings[0].Impact = "confirmed impact"
					case "check_update":
						s.Checks[0].EvidenceIDs = []string{"new-source"}
					case "uncertain_action":
						s.Actions = append(s.Actions, Action{CallID: "unknown", Name: "exec", Status: "uncertain", Result: &ToolResult{Stdout: "saved unknown outcome", OutcomeUncertain: true}})
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				before := valueHash(child)
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				ctx = workerObservationContext(ctx, id, request)
				for _, mode := range []string{"tool", "natural"} {
					if mode == "natural" {
						if err := a.waitPiWorkers(ctx, id); err != nil {
							t.Fatalf("natural wait missed %s: %v", milestone, err)
						}
						continue
					}
					var reason string
					if _, err := a.waitWorkers(ctx, id, 5, &reason); err != nil || reason != "state_changed" {
						t.Fatalf("tool wait missed %s: %s %v", milestone, reason, err)
					}
				}
				after, err := store.Load(w.RunID)
				if err != nil || valueHash(after) != before {
					t.Fatalf("wait altered or replayed original milestone: %v", err)
				}
			})
		}
	}
}

func TestWorkerWaitCompletionWakesAndReleasesSlot(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, timing := range []string{"during_model", "during_wait"} {
			t.Run(backend+"/"+timing, func(t *testing.T) {
				a, store, id, workers := workerWaitFixture(t, backend, 2)
				unlock, err := store.AcquireRunLock(workers[1].RunID)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
				if _, err := a.UpdatePlan(id, []PlanTask{{ID: "replacement", Goal: "use the settled slot", ReportPolicy: "on_request"}}, "append"); err != nil {
					t.Fatal(err)
				}
				childUnlock, err := store.AcquireRunLock(workers[0].RunID)
				if err != nil {
					t.Fatal(err)
				}
				lifecycleCtx, stopLifecycle := context.WithCancel(context.Background())
				release, entered := make(chan struct{}), make(chan struct{})
				settled := make(chan error, 1)
				go func() {
					defer close(settled)
					defer childUnlock()
					_, err := a.runChildOperation(lifecycleCtx, id, workers[0], func(_ *Agent, ctx context.Context, runID string) (Snapshot, error) {
						close(entered)
						select {
						case <-release:
							return store.Update(runID, func(s *Snapshot) error {
								s.Run.Status, s.Run.Error = StatusFailed, "worker failed"
								addEvent(s, "run_failed", s.Run.Error, nil)
								return nil
							})
						case <-ctx.Done():
							return Snapshot{}, ctx.Err()
						}
					})
					settled <- err
				}()
				defer func() { stopLifecycle(); <-settled }()
				select {
				case <-entered:
				case err := <-settled:
					t.Fatalf("worker lifecycle did not enter: %v", err)
				case <-time.After(5 * time.Second):
					t.Fatal("worker lifecycle never entered")
				}
				request, err := a.preparePiRequest(context.Background(), id)
				if err != nil {
					t.Fatal(err)
				}
				finish := func() {
					t.Helper()
					close(release)
					select {
					case err := <-settled:
						if err != nil {
							t.Fatal(err)
						}
					case <-time.After(5 * time.Second):
						t.Fatal("active worker never settled")
					}
				}
				if timing == "during_model" {
					finish()
					// The outcome must remain observable even after inbox delivery.
					if err := a.DeliverWorkerMessages(id); err != nil {
						t.Fatal(err)
					}
				}
				ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
				defer cancel()
				ctx = workerObservationContext(ctx, id, request)
				var reason string
				done := make(chan error, 1)
				go func() { _, err := a.waitWorkers(ctx, id, 30, &reason); done <- err; close(done) }()
				defer func() { cancel(); <-done }()
				if timing == "during_wait" {
					// The child lifecycle already subscribes to its parent. Wait for
					// the additional scheduling subscriber owned by worker_wait.
					ticker := time.NewTicker(time.Millisecond)
					defer ticker.Stop()
					for {
						store.eventViewMu.Lock()
						entry := store.scheduling[id]
						waiting := entry != nil && len(entry.readers) >= 2
						store.eventViewMu.Unlock()
						if waiting {
							break
						}
						select {
						case err := <-done:
							t.Fatalf("wait ended before child completion: %v", err)
						case <-ctx.Done():
							t.Fatal("worker wait never subscribed")
						case <-ticker.C:
						}
					}
					finish()
				}
				select {
				case err := <-done:
					if err != nil || reason != "state_changed" {
						t.Fatalf("completion was not delivered: %s %v", reason, err)
					}
				case <-time.After(time.Second):
					t.Fatal("worker failure stayed behind the wait")
				}
				capacity, err := a.WorkerCapacity(id)
				if err != nil || capacity.Active != 1 || capacity.Capacity != 2 {
					t.Fatalf("settlement did not release the real tree slot: %+v %v", capacity, err)
				}
				provider := &blockingProvider{entered: make(chan struct{}, 1), release: make(chan struct{})}
				a.provider = provider
				defer func() {
					close(provider.release)
					if err := a.StopWorkers(context.Background()); err != nil && !errors.Is(err, context.Canceled) {
						t.Error(err)
					}
				}()
				replacement, err := a.DispatchTask(ctx, id, "replacement")
				if err != nil || replacement.RunID == workers[0].RunID {
					t.Fatalf("replacement did not use the released slot: %+v %v", replacement, err)
				}
				select {
				case <-provider.entered:
				case <-ctx.Done():
					t.Fatal("replacement worker never reached its model")
				}
			})
		}
	}
}
