package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
	"trace/internal/agentloop"
)

func awaitContinuedTask(t *testing.T, s *Store, id, taskID string) Snapshot {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		v, err := s.Load(id)
		if err != nil {
			t.Fatal(err)
		}
		task, err := planTask(&v, taskID)
		if err != nil {
			t.Fatal(err)
		}
		if task.ChildRunID != "" && task.DispatchPhase == "" {
			return v
		}
		time.Sleep(5 * time.Millisecond)
	}
	v, err := s.Load(id)
	t.Fatalf("selected task did not start during root tool execution: plan=%+v workers=%+v tail=%+v err=%v", v.Plan, v.Workers, v.Events[max(0, len(v.Events)-12):], err)
	return Snapshot{}
}

func TestContinuedDispatchDuringExec(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, id, workers := workerWaitFixture(t, backend, 1)
			t.Cleanup(func() {
				cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := a.StopWorkers(cleanup); err != nil {
					t.Error(err)
				}
			})
			a.provider = successProvider{}
			if _, err := a.UpdatePlan(id, []PlanTask{{ID: "next", Goal: "index document receipts"}}, "append"); err != nil {
				t.Fatal(err)
			}
			if err := a.setContinuedDispatch(context.Background(), id, "", true); err != nil {
				t.Fatal(err)
			}
			// Appending later work must not broaden the saved selection.
			if _, err := a.UpdatePlan(id, []PlanTask{{ID: "unselected", Goal: "another document"}}, "append"); err != nil {
				t.Fatal(err)
			}
			base := t.TempDir()
			entered, release := filepath.Join(base, "entered"), filepath.Join(base, "release")
			args, _ := json.Marshal(map[string]any{"command": "printf ready > '" + entered + "'; while [ ! -e '" + release + "' ]; do sleep .01; done; printf root-output"})
			call := ToolCall{ID: "root-exec", Name: "exec", Arguments: string(args)}
			responsibilityPending(t, a, id, call)
			// Run normally holds this lock throughout the model/tool loop.
			unlock, err := store.AcquireRunLock(id)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			// Real dispatch reserves the child lock before the parent tool starts
			// and retains it through cleanup and parent settlement publication.
			unlockChild, err := store.AcquireRunLock(workers[0].RunID)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if unlockChild != nil {
					unlockChild()
				}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			loop := &piTurns{a: a, id: id}
			done := make(chan error, 1)
			go func() {
				_, _, err := loop.execute(ctx, agentloop.Call{ID: call.ID, Name: call.Name, Arguments: call.Arguments}, false, false)
				done <- err
			}()
			defer func() {
				os.WriteFile(release, []byte("stop"), 0600)
				cancel()
				select {
				case exitErr := <-done:
					t.Logf("root execution settled during cleanup: %v", exitErr)
				case <-time.After(3 * time.Second):
				}
			}()
			waitForFile(t, entered)
			// Exercise a checkpoint at a fixed interleaving, not just whichever
			// polling iteration happens to run under -race.
			if err := a.reconcileWorkerSettlements(id); err != nil {
				t.Fatal(err)
			}
			if release, err := store.AcquireRunLock(workers[0].RunID); !errors.Is(err, ErrRunLockBusy) {
				if release != nil {
					release()
				}
				t.Fatalf("checkpoint displaced the foreground child owner: %v", err)
			}
			_, err = a.runChildOperation(ctx, id, workers[0], func(_ *Agent, _ context.Context, runID string) (Snapshot, error) {
				return store.Update(runID, func(s *Snapshot) error { s.Run.Status = StatusCompleted; return nil })
			})
			unlockChild()
			unlockChild = nil
			if err != nil {
				t.Fatal(err)
			}
			v := awaitContinuedTask(t, store, id, "next")
			if len(v.Actions) != 1 || v.Actions[0].Status != "started" || v.Actions[0].Result != nil {
				t.Fatal("root tool was interrupted or replayed")
			}
			task, _ := planTask(&v, "unselected")
			if task.Status != "pending" || task.ChildRunID != "" {
				t.Fatal("new task was implicitly selected")
			}
			for i := 0; i < 4; i++ {
				if err := store.AppendEvents(id, []Event{{Type: "worker_capacity_updated", Summary: "duplicate wake"}}); err != nil {
					t.Fatal(err)
				}
			}
			// Explicit and continued dispatch meet the same atomic claim.
			if _, err := a.DispatchTask(ctx, id, "next"); err == nil {
				t.Fatal("duplicate dispatch created a second owner")
			} else {
				var changed *schedulingCandidateChangedError
				if !errors.As(err, &changed) {
					t.Fatal(err)
				}
			}
			v, err = store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			starts := 0
			for _, e := range v.Events {
				if e.Type == "worker_started" {
					starts++
				}
			}
			if starts != 1 || len(v.Workers) != 2 {
				t.Fatalf("starts=%d workers=%d", starts, len(v.Workers))
			}
			if err = os.WriteFile(release, []byte("done"), 0600); err != nil {
				t.Fatal(err)
			}
			select {
			case err = <-done:
				if err != nil {
					t.Fatal(err)
				}
				done <- nil
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			v, err = store.Load(id)
			if err != nil || len(v.Actions) != 1 || v.Actions[0].Result == nil || v.Actions[0].Result.Stdout != "root-output" {
				t.Fatal("root result missing", err)
			}
		})
	}
}

func TestContinuedDispatchRevocationAndTerminalStates(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, state := range []string{"revoked", "paused", "cancelled", "uncertain"} {
			t.Run(backend+"/"+state, func(t *testing.T) {
				a, s := treeCapacityAgent(t, backend, successProvider{})
				id := createTestRun(t, a)
				if _, err := a.SetPlan(id, []PlanTask{{ID: "selected", Goal: "index document"}}); err != nil {
					t.Fatal(err)
				}
				if _, err := s.Update(id, func(v *Snapshot) error { v.Run.Status = StatusRunning; return nil }); err != nil {
					t.Fatal(err)
				}
				if err := a.setContinuedDispatch(context.Background(), id, "selected", true); err != nil {
					t.Fatal(err)
				}
				reopened, err := NewStore(s.root)
				if err != nil {
					t.Fatal(err)
				}
				defer reopened.Close()
				v, err := reopened.Observe(id)
				if err != nil || len(v.Plan.ContinuousDispatch) != 1 {
					t.Fatal("intent not durable", err)
				}
				if state == "revoked" {
					if err = a.setContinuedDispatch(context.Background(), id, "", false); err != nil {
						t.Fatal(err)
					}
				} else {
					_, err = s.Update(id, func(v *Snapshot) error {
						switch state {
						case "paused":
							v.Run.Status = StatusPaused
						case "cancelled":
							v.Run.Status = StatusCancelled
						case "uncertain":
							v.Plan.Tasks[0].Status = "uncertain"
							refreshFrontier(&v.Plan)
						}
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
				}
				stop, err := a.startContinuedDispatch(context.Background(), id)
				if err != nil {
					t.Fatal(err)
				}
				if stop != nil {
					if err = stop(); err != nil {
						t.Fatal(err)
					}
				}
				v2, err := s.Load(id)
				if err != nil || len(v2.Workers) != 0 || v2.Plan.Tasks[0].ChildRunID != "" {
					t.Fatal("terminal/unselected task launched", err)
				}
				if state == "revoked" {
					ctx := context.WithValue(context.Background(), continuedDispatchKey{}, true)
					if _, err = a.claimTaskWithChild(ctx, id, "selected", "late-owner", 30, "late-child", s.Update); err == nil {
						t.Fatal("revoked selection admitted")
					}
				}
			})
		}
	}
}

func TestContinuedDispatchRetainsUnknownEffects(t *testing.T) {
	a, store := newTestAgent(t, successProvider{})
	id := createTestRun(t, a)
	if _, err := a.SetPlan(id, []PlanTask{{ID: "next", Goal: "index document"}}); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().UTC()
	for _, state := range []string{"no-live-source", "uncertain", "cleanup", "wrong-request", "wrong-start", "result-ready", "local-claim"} {
		t.Run(state, func(t *testing.T) {
			ctx := context.Background()
			source := continuedToolSource{RequestID: "r", CallID: "c", StartedAt: stamp}
			action := Action{RequestID: "r", CallID: "c", Name: "exec", Adapter: "exec", Status: "started", StartedAt: stamp}
			child := state != "local-claim"
			switch state {
			case "uncertain":
				action.Status = "uncertain"
			case "cleanup":
				action.ResourceCleanupStatus = "uncertain"
				action.ResourceCleanupError = "pending cleanup"
			case "wrong-request":
				source.RequestID = "different"
			case "wrong-start":
				source.StartedAt = stamp.Add(-time.Second)
			case "result-ready":
				action.Status = "result_ready"
			}
			if state != "no-live-source" {
				ctx = context.WithValue(ctx, continuedToolKey{}, source)
			}
			_, err := store.Update(id, func(v *Snapshot) error {
				v.Actions = []Action{action}
				return a.claimResourcesLocked(ctx, v, v.Plan.Tasks[0], false, child)
			})
			var isolated *ExecutionIsolationError
			if !errors.As(err, &isolated) {
				t.Fatalf("unknown effect admitted for %s: %v", state, err)
			}
		})
	}
}
