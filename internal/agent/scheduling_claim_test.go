package agent

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"trace/internal/worker"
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

func uncertainExecResourceReceipt(runID, requestID, callID string, status worker.Status) Action {
	owner := worker.ResourceOwner(runID, requestID, callID)
	finished := time.Now().UTC()
	return Action{
		RequestID: requestID, CallID: callID, Name: "exec", Adapter: "exec", Status: "uncertain",
		StartedAt: finished.Add(-time.Second), FinishedAt: finished,
		ResourceOwner: owner, ResourceRoot: "/fixture/exec", ResourceRootIdentity: "fixture-root", ResourceCleanupStatus: "completed",
		Result: &ToolResult{
			ExitCode: -1, Error: "fixture execution outcome is uncertain",
			WorkerPID: 1234, WorkerStatus: status, WorkerOutcomeUncertain: true, OutcomeUncertain: true,
			WorkerResourceOwner: owner,
		},
	}
}

func TestDispatchFrontierAllowsIndependentWorkAfterExecCleanup(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, fixture := range []struct {
			name              string
			status            worker.Status
			reconciledCleanup bool
		}{
			{name: "memory limit", status: worker.StatusUncertain},
			{name: "timeout", status: worker.StatusTimedOut},
			{name: "reconciled cleanup error retained", status: worker.StatusUncertain, reconciledCleanup: true},
		} {
			t.Run(backend+"/"+fixture.name, func(t *testing.T) {
				a, store := treeCapacityAgent(t, backend, successProvider{})
				t.Cleanup(func() {
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					if err := a.StopWorkers(ctx); err != nil {
						t.Error(err)
					}
				})
				id := createTestRun(t, a)
				if _, err := a.SetPlanCapacity(id, 2); err != nil {
					t.Fatal(err)
				}
				tasks := capacityTasks(2)
				tasks[0].ResourceKeys = []string{"container:first"}
				tasks[1].ResourceKeys = []string{"container:second"}
				if _, err := a.SetPlan(id, tasks); err != nil {
					t.Fatal(err)
				}
				action := uncertainExecResourceReceipt(id, "fixture-request", "fixture-"+fixture.name, fixture.status)
				if fixture.name == "memory limit" {
					action.Result.WorkerResourceLimit = "fixture memory limit"
					action.Result.Diagnostic = &ToolDiagnostic{Code: "exec_resource_limit", Summary: "synthetic memory limit", NextAction: "inspect fixture output"}
				}
				if fixture.name == "timeout" {
					action.Result.Error = "context deadline exceeded"
				}
				if fixture.reconciledCleanup {
					action.ResourceCleanupStatus = "completed"
					action.Result.WorkerCleanupError = "initial process cleanup failed"
				}
				if _, err := store.Update(id, func(s *Snapshot) error {
					s.Actions = append(s.Actions, action)
					return nil
				}); err != nil {
					t.Fatal(err)
				}

				dispatch, err := a.DispatchFrontierResult(context.Background(), id)
				if err != nil || dispatch.State != "dispatched" || len(dispatch.Workers) != 2 || len(dispatch.Blockers) != 0 {
					t.Fatalf("independent frontier remained blocked: %+v %v", dispatch, err)
				}
				if dispatch.Workers[0].TaskID != tasks[0].ID || dispatch.Workers[1].TaskID != tasks[1].ID {
					t.Fatalf("independent tasks did not advance in frontier order: %+v", dispatch.Workers)
				}
				snapshot, err := store.Load(id)
				if err != nil || len(snapshot.Actions) != 1 || valueHash(snapshot.Actions[0]) != valueHash(action) {
					t.Fatalf("unknown original action was changed or replayed: %+v %v", snapshot.Actions, err)
				}
			})
		}
	}
}

func TestDispatchFrontierRetainsUnknownExecAndExternalHolds(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, fixture := range []struct {
			name            string
			mutate          func(*Action)
			duplicate       bool
			conflictingRoot bool
		}{
			{name: "missing result", mutate: func(action *Action) { action.Result = nil }},
			{name: "wrong result owner", mutate: func(action *Action) { action.Result.WorkerResourceOwner = "another-owner" }},
			{name: "changed action owner", mutate: func(action *Action) { action.ResourceOwner = "another-owner" }},
			{name: "missing root identity", mutate: func(action *Action) { action.ResourceRootIdentity = "" }},
			{name: "cleanup status missing", mutate: func(action *Action) { action.ResourceCleanupStatus = "" }},
			{name: "cleanup pending", mutate: func(action *Action) { action.ResourceCleanupStatus = "uncertain" }},
			{name: "cleanup failed", mutate: func(action *Action) { action.Result.WorkerCleanupError = "fixture process remains" }},
			{name: "cleanup error", mutate: func(action *Action) { action.ResourceCleanupError = "fixture cleanup is unknown" }},
			{name: "executor owner changed", mutate: func(action *Action) { action.ExecutorOwnershipError = "fixture executor changed" }},
			{name: "process never started", mutate: func(action *Action) {
				action.Result.WorkerPID = 0
				action.Result.WorkerStatus = worker.StatusNotStarted
			}},
			{name: "process still running", mutate: func(action *Action) { action.Status = "started"; action.Result = nil }},
			{name: "external action", mutate: func(action *Action) { action.Name = "remote-write"; action.Adapter = "mcp" }},
			{name: "duplicate call", duplicate: true},
			{name: "conflicting duplicate root", duplicate: true, conflictingRoot: true},
		} {
			t.Run(backend+"/"+fixture.name, func(t *testing.T) {
				a, store := treeCapacityAgent(t, backend, successProvider{})
				id := createTestRun(t, a)
				if _, err := a.SetPlanCapacity(id, 2); err != nil {
					t.Fatal(err)
				}
				if _, err := a.SetPlan(id, capacityTasks(2)); err != nil {
					t.Fatal(err)
				}
				action := uncertainExecResourceReceipt(id, "fixture-request", "fixture-call", worker.StatusUncertain)
				if fixture.mutate != nil {
					fixture.mutate(&action)
				}
				if _, err := store.Update(id, func(s *Snapshot) error {
					s.Actions = append(s.Actions, action)
					if fixture.duplicate {
						duplicate := action
						if fixture.conflictingRoot {
							duplicate.ResourceRootIdentity = "conflicting-root"
						}
						s.Actions = append(s.Actions, duplicate)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}

				dispatch, err := a.DispatchFrontierResult(context.Background(), id)
				if err != nil || dispatch.State != "blocked" || len(dispatch.Workers) != 0 || len(dispatch.Blockers) != 2 {
					t.Fatalf("unknown execution was admitted: %+v %v", dispatch, err)
				}
				for _, blocker := range dispatch.Blockers {
					if blocker.Kind != "resource_busy" || blocker.WakeOn != "owner_or_cleanup_change" {
						t.Fatalf("unknown execution lost its ownership hold: %+v", blocker)
					}
				}
			})
		}
	}
}

func TestSettledUncertainExecKeepsItsDeclaredResourceConflict(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store := treeCapacityAgent(t, backend, MockProvider{})
			id := createTestRun(t, a)
			tasks := []PlanTask{
				{ID: "finished", Goal: "inspect the first container", ResourceKeys: []string{"container:shared"}},
				{ID: "next", Goal: "inspect the same container", ResourceKeys: []string{"container:shared"}},
			}
			if _, err := a.SetPlan(id, tasks); err != nil {
				t.Fatal(err)
			}
			action := uncertainExecResourceReceipt(id, "fixture-request", "fixture-call", worker.StatusUncertain)
			action.PlanTaskID = tasks[0].ID
			if _, err := store.Update(id, func(s *Snapshot) error {
				s.Plan.Tasks[0].Status = "completed"
				s.Actions = append(s.Actions, action)
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			_, err := store.Update(id, func(s *Snapshot) error {
				return a.taskResourcesLocked(s, s.Plan.Tasks[1])
			})
			var busy *ResourceBusyError
			if !errors.As(err, &busy) || busy.TaskID != tasks[1].ID || busy.OwnerTaskID != id+"/"+tasks[0].ID || busy.Key != tasks[0].ResourceKeys[0] {
				t.Fatalf("uncertain shared-resource effect lost its claim: %v", err)
			}
		})
	}
}
