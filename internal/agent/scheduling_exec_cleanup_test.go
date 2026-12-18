//go:build linux

package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"trace/internal/worker"
)

func TestExecCleanupReceiptRequiresMatchingTerminalWorker(t *testing.T) {
	t.Setenv("TRACE_EXEC_RESOURCE_MODE", worker.ResourceModeCgroup)
	// A temporary directory cannot confirm cleanup when recovery rechecks the root.
	t.Setenv("TRACE_EXEC_CGROUP_ROOT", t.TempDir())
	for _, tc := range []struct {
		name   string
		mutate func(*ToolResult)
		want   string
	}{
		{name: "clean", want: "completed"},
		{name: "cleanup failed", mutate: func(r *ToolResult) { r.WorkerCleanupError = "process remains" }, want: "uncertain"},
		{name: "wrong owner", mutate: func(r *ToolResult) { r.WorkerResourceOwner = "other" }},
		{name: "missing status", mutate: func(r *ToolResult) { r.WorkerStatus = "" }},
		{name: "missing PID", mutate: func(r *ToolResult) { r.WorkerPID = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestAgent(t, MockProvider{})
			id := createTestRun(t, a)
			call := ToolCall{ID: "call", Name: "exec", Arguments: `{"command":"fixture"}`}
			pending := responsibilityPending(t, a, id, call)
			receipt := uncertainExecResourceReceipt(id, currentRequestID(&pending), call.ID, worker.StatusUncertain)
			if tc.mutate != nil {
				tc.mutate(receipt.Result)
			}
			s, err := a.executeActionWithResourceIdentity(context.Background(), id, call.ID, "exec", nil,
				func() ToolResult { return *receipt.Result }, func(string) (string, error) { return receipt.ResourceRootIdentity, nil })
			if err != nil || len(s.Actions) != 1 || s.Actions[0].Status != "uncertain" || s.Actions[0].ResourceCleanupStatus != tc.want {
				t.Fatalf("want uncertain outcome with cleanup %q, got %+v: %v", tc.want, s.Actions, err)
			}
		})
	}
}

// Sapper 7b75e6f1 test_pick_claim_skips_another_workers_lease and Cairn
// 8e7e0ea6 test_local_process_times_out_and_kills_within_grace: distinguish
// a finished process from its unknown effects when admitting unrelated work.
func TestDispatchFrontierAfterExecCleanup(t *testing.T) {
	for _, tc := range []struct {
		name, backend string
		fixtureOOM    bool
		processOOM    bool
	}{
		{name: "timeout", backend: "json"},
		{name: "oom_receipt_and_timeout", backend: "sqlite", fixtureOOM: true},
		{name: "cgroup_oom_and_timeout", backend: "sqlite", processOOM: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := os.Getenv("TRACE_TEST_CGROUP_ROOT")
			if root == "" {
				t.Skip("requires an isolated delegated cgroup via TRACE_TEST_CGROUP_ROOT")
			}
			t.Setenv("TRACE_EXEC_RESOURCE_MODE", worker.ResourceModeCgroup)
			t.Setenv("TRACE_EXEC_CGROUP_ROOT", root)
			a, store := responsibilityAgent(t, tc.backend, successProvider{})
			run, err := a.Create("dispatch independent work after exec cleanup")
			if err != nil {
				t.Fatal(err)
			}
			id := run.Run.ID
			task := PlanTask{ID: "next", Goal: "inspect a separate object", ResourceKeys: []string{"container:next"}}
			if _, err := a.SetPlan(id, []PlanTask{task}); err != nil {
				t.Fatal(err)
			}

			var receipts []Action
			wantLaunches := "T"
			if tc.fixtureOOM {
				oom := uncertainExecResourceReceipt(id, "previous-request", "oom", worker.StatusUncertain)
				oom.Result.WorkerResourceLimit = "memory.events:oom_kill 1"
				if _, err := store.Update(id, func(s *Snapshot) error {
					s.Actions = append(s.Actions, oom)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				receipts = append(receipts, oom)
			}
			if tc.processOOM {
				// Same bounded 384 MiB as worker.TestResourceFixture's memory case.
				call := ToolCall{ID: "oom", Name: "exec", Arguments: `{"command":"printf O >> launches; exec python3 -IS -c 'bytearray([1]) * (384 << 20)'"}`}
				oom := runUncertainExec(t, a, id, root, call, worker.StatusUncertain)
				if !strings.Contains(oom.Result.WorkerResourceLimit, "memory.events:oom") {
					t.Fatalf("missing cgroup OOM event: %+v", oom.Result)
				}
				receipts = append(receipts, oom)
				wantLaunches = "OT"
			}
			call := ToolCall{ID: "timeout", Name: "exec", Arguments: `{"command":"printf T >> launches; exec /bin/sleep 30","timeout_seconds":1}`}
			timeout := runUncertainExec(t, a, id, root, call, worker.StatusTimedOut)
			if !timeout.Result.Interrupted || timeout.TimeoutSeconds != 1 {
				t.Fatalf("missing exec timeout: %+v", timeout)
			}
			receipts = append(receipts, timeout)
			wantReceipts := valueHash(receipts)

			a, store = reopenCapacityAgent(t, store)
			before, err := store.Load(id)
			if err != nil || len(pendingToolCalls(&before)) != 0 || valueHash(before.Actions) != wantReceipts {
				t.Fatalf("lost exec receipts on reload: %+v %v", before.Actions, err)
			}

			dispatch, err := a.DispatchFrontierResult(context.Background(), id)
			if stopErr := a.StopWorkers(context.Background()); stopErr != nil {
				t.Error(stopErr)
			}
			if err != nil || dispatch.State != "dispatched" || len(dispatch.Blockers) != 0 || len(dispatch.Workers) != 1 || dispatch.Workers[0].TaskID != task.ID {
				t.Fatalf("independent task did not dispatch: %+v %v", dispatch, err)
			}
			after, err := store.Load(id)
			if err != nil || len(pendingToolCalls(&after)) != 0 || valueHash(after.Actions) != wantReceipts {
				t.Fatalf("dispatch changed or requeued uncertain exec: %+v %v", after.Actions, err)
			}
			marker, err := store.runFilePath(id, "launches")
			if err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(marker); err != nil || string(got) != wantLaunches {
				t.Fatalf("exec launches = %q, want %q: %v", got, wantLaunches, err)
			}
		})
	}
}

func runUncertainExec(t *testing.T, a *Agent, id, root string, call ToolCall, status worker.Status) Action {
	t.Helper()
	pending := responsibilityPending(t, a, id, call)
	s, err := a.executePendingTool(context.Background(), id, call)
	if err != nil || len(s.Actions) != len(pending.Actions)+1 || len(pendingToolCalls(&s)) != 0 {
		t.Fatalf("exec %s did not settle: %+v %v", call.ID, s.Actions, err)
	}
	action := s.Actions[len(pending.Actions)]
	result := action.Result
	requestID := currentRequestID(&pending)
	owner := worker.ResourceOwner(id, requestID, call.ID)
	if action.RequestID != requestID || action.CallID != call.ID || action.Name != call.Name || action.Adapter != "exec" {
		t.Fatalf("wrong exec identity for %s/%s: %+v", requestID, call.ID, action)
	}
	if action.ResourceCleanupStatus != "completed" || action.ResourceCleanupError != "" {
		t.Fatalf("unconfirmed %s resource cleanup: status=%q error=%q", call.ID, action.ResourceCleanupStatus, action.ResourceCleanupError)
	}
	if action.Status != "uncertain" || action.FinishedAt.IsZero() || action.ResourceRoot != root || action.ResourceRootIdentity == "" ||
		action.ResourceOwner != owner || result == nil || result.WorkerResourceOwner != owner || result.WorkerPID <= 0 ||
		result.WorkerStatus != status || !result.WorkerOutcomeUncertain || !result.OutcomeUncertain || result.WorkerCleanupError != "" {
		t.Fatalf("invalid %s receipt: %+v result=%+v", call.ID, action, result)
	}
	if err := toolCleanupError(s); err != nil {
		t.Fatal(err)
	}
	if execRecoveryPIDAlive(result.WorkerPID) {
		t.Fatalf("exec %s still running: pid=%d", call.ID, result.WorkerPID)
	}
	if root != worker.ProcessGroupResourceRoot {
		if _, err := os.Stat(filepath.Join(root, owner)); !os.IsNotExist(err) {
			t.Fatalf("exec cgroup %s not removed: %v", owner, err)
		}
	}
	return action
}
