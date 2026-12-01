package agent

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestRootClaimFencesSettlementAndReceipt(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, change := range []string{"renew", "replace owner", "expire"} {
			t.Run(backend+"/"+change, func(t *testing.T) {
				a, store := treeCapacityAgent(t, backend, MockProvider{})
				id := createTestRun(t, a)
				if _, err := a.SetPlan(id, capacityTasks(1)); err != nil {
					t.Fatal(err)
				}
				if _, err := a.ClaimTask(id, "0", "original", 60); err != nil {
					t.Fatal(err)
				}
				call := ToolCall{ID: "observe", Name: "read", Arguments: `{"path":"fixture"}`}
				responsibilityPending(t, a, id, call)
				s, err := a.executeAction(context.Background(), id, call.ID, "builtin", nil, func() ToolResult {
					_, err := a.CompleteTask(id, "0", "original", "completed", nil)
					var busy *ExecutionIsolationError
					if !errors.As(err, &busy) || busy.Owner != id+"/0" {
						t.Fatalf("settlement during action: %v", err)
					}
					switch change {
					case "renew":
						_, err = a.ClaimTask(id, "0", "original", 3600)
					case "expire":
						_, err = store.Update(id, func(s *Snapshot) error { s.Plan.Tasks[0].LeaseUntil = time.Now().Add(-time.Minute); return nil })
					case "replace owner":
						// Simulate out-of-band owner replacement behind the API's settlement fence.
						_, err = store.Update(id, func(s *Snapshot) error { s.Plan.Tasks[0].WorkerID = "replacement"; return nil })
					}
					if err != nil {
						t.Fatal(err)
					}
					return ToolResult{Stdout: "original receipt"}
				})
				if err != nil {
					t.Fatal(err)
				}
				if len(s.Actions) != 1 {
					t.Fatalf("actions: %+v", s.Actions)
				}
				action := s.Actions[0]
				if action.PlanTaskID != "0" || action.Arguments != call.Arguments || action.Result == nil || action.Result.Stdout != "original receipt" {
					t.Fatalf("lost original binding or receipt: %+v", action)
				}
				if change == "renew" {
					if action.Status != "completed" || action.Result.OutcomeUncertain {
						t.Fatalf("renewal revoked owner: %+v", action)
					}
					if _, err := a.CompleteTask(id, "0", "original", "completed", nil); err != nil {
						t.Fatal(err)
					}
				} else {
					if action.Status != "uncertain" || !action.Result.OutcomeUncertain || action.ExecutorOwnershipError == "" {
						t.Fatalf("accepted former owner's receipt: %+v", action)
					}
					if change == "replace owner" {
						_, err := a.CompleteTask(id, "0", "replacement", "completed", nil)
						var busy *ExecutionIsolationError
						if !errors.As(err, &busy) || busy.Owner != id+"/0" {
							t.Fatalf("replacement settled unknown effects: %v", err)
						}
					}
				}
			})
		}
	}
}

func TestLocalClaimInheritsOnlyCurrentDirectOwner(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, state := range []string{"same visit", "sibling", "stale visit", "unknown effect"} {
			t.Run(backend+"/"+state, func(t *testing.T) {
				a, store := treeCapacityAgent(t, backend, MockProvider{})
				id := createTestRun(t, a)
				tasks := capacityTasks(2)
				tasks[0].ResourceKeys = []string{"parent-key"}
				tasks[1].ResourceKeys = []string{"sibling-key"}
				capacity := 1
				if state == "sibling" {
					capacity = 2
				}
				if _, err := a.SetPlanCapacity(id, capacity); err != nil {
					t.Fatal(err)
				}
				if _, err := a.SetPlan(id, tasks); err != nil {
					t.Fatal(err)
				}
				local, w := capacityFixtureChild(t, a, id, "0")
				childTask := PlanTask{ID: "stage", Goal: "inspect the same object", ResourceKeys: []string{"parent-key"}}
				if state == "sibling" {
					capacityFixtureChild(t, a, id, "1")
					childTask.ResourceKeys = append(childTask.ResourceKeys, "sibling-key")
				}
				if _, err := local.SetPlan(w.RunID, []PlanTask{childTask}); err != nil {
					t.Fatal(err)
				}
				switch state {
				case "stale visit":
					if _, err := store.Update(id, func(s *Snapshot) error { s.Workers[0].Visit++; return nil }); err != nil {
						t.Fatal(err)
					}
				case "unknown effect":
					if _, err := store.Update(w.RunID, func(s *Snapshot) error {
						s.Actions = append(s.Actions, Action{Name: "external", Adapter: "mcp", Status: "uncertain"})
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				}
				snap, err := local.ClaimTask(w.RunID, "stage", w.ID, 60)
				switch state {
				case "same visit":
					if err != nil {
						t.Fatal(err)
					}
					got := snap.Plan.Tasks[0]
					if !got.LocalExecution || got.LocalWorkerVisit != w.Visit || got.WorkerID != w.ID || got.ChildRunID != "" || len(snap.Workers) != 0 {
						t.Fatalf("did not reuse the direct owner: %+v", got)
					}
					occupancy, err := a.WorkerCapacity(id)
					if err != nil || occupancy.Active != 1 {
						t.Fatalf("extra slot: %+v %v", occupancy, err)
					}
				case "sibling":
					var busy *ResourceBusyError
					if !errors.As(err, &busy) || busy.OwnerTaskID != id+"/1" || busy.Key != "sibling-key" {
						t.Fatalf("expected sibling conflict, got %v", err)
					}
				case "unknown effect":
					var busy *ExecutionIsolationError
					if !errors.As(err, &busy) || busy.Owner != w.RunID {
						t.Fatalf("expected unresolved effect, got %v", err)
					}
				case "stale visit":
					if err == nil {
						t.Fatal("stale visit inherited a resource")
					}
				}
				if state != "same visit" {
					source, err := store.Load(w.RunID)
					if err != nil || source.Plan.Tasks[0].Started || len(source.Workers) != 0 {
						t.Fatalf("blocked claim changed tasks: %+v %v", source.Plan, err)
					}
				}
			})
		}
	}
}

func TestBlockedDispatchLeavesNoChildLock(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store := treeCapacityAgent(t, backend, MockProvider{})
			id := createTestRun(t, a)
			if _, err := a.SetPlanCapacity(id, 1); err != nil {
				t.Fatal(err)
			}
			if _, err := a.SetPlan(id, capacityTasks(2)); err != nil {
				t.Fatal(err)
			}
			if _, err := a.ClaimTask(id, "0", "occupied", 3600); err != nil {
				t.Fatal(err)
			}
			release, err := store.AcquireRunLock(id)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			locks := func() []string {
				t.Helper()
				names, err := filepath.Glob(filepath.Join(store.root, "*.lock"))
				if err != nil {
					t.Fatal(err)
				}
				return names
			}
			before := locks()
			for i := 0; i < 3; i++ {
				if _, err := a.DispatchTask(context.Background(), id, "1"); !errors.Is(err, errWorkerCapacity) {
					t.Fatalf("want capacity blocker, got %v", err)
				}
			}
			if after := locks(); !slices.Equal(before, after) {
				t.Fatalf("blocked dispatch created locks: before=%v after=%v", before, after)
			}
			if unlock, err := store.AcquireRunLock(id); !errors.Is(err, ErrRunLockBusy) {
				if unlock != nil {
					unlock()
				}
				t.Fatalf("published identity lost exclusivity: %v", err)
			}
		})
	}
}

func TestUnresolvedClaimControlUsesRegisteredAdapter(t *testing.T) {
	a, _ := newTestAgent(t, MockProvider{})
	action := Action{Name: "task_claim", Adapter: "builtin", Status: "started"}
	if a.registry.unresolvedExecution(action) {
		t.Fatal("claim blocked its own reservation")
	}
	action.ExecutorOwnershipError = "unresolved hold"
	if !a.registry.unresolvedExecution(action) {
		t.Fatal("control name waived recorded hold")
	}
	action.ExecutorOwnershipError = ""
	action.Adapter = "mcp"
	if !a.registry.unresolvedExecution(action) {
		t.Fatal("external action inherited builtin exemption")
	}
	action.Adapter = "builtin"
	a.registry.tools[action.Name] = RegisteredTool{Adapter: "mcp"}
	if !a.registry.unresolvedExecution(action) {
		t.Fatal("stale adapter identity waived the fence")
	}
}
