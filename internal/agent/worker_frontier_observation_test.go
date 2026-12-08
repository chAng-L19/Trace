package agent

import (
	"context"
	"testing"
)

// A committed completion is observable while an exec Action is open. It is
// not permission to start unselected work. Only the process adapter is stubbed.
func TestExecSettlementNotificationIsNotDispatchAuthority(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, id, workers := workerWaitFixture(t, backend, 1)
			if _, err := a.UpdatePlan(id, []PlanTask{{ID: "unselected", Goal: "index a document"}}, "append"); err != nil {
				t.Fatal(err)
			}
			call := ToolCall{ID: "local-index", Name: "exec", Arguments: `{"command":"fixture"}`}
			responsibilityPending(t, a, id, call)
			assertUnclaimed := func(s *Snapshot) {
				t.Helper()
				task, err := planTask(s, "unselected")
				if err != nil {
					t.Fatal(err)
				}
				if len(s.Workers) != 1 || task.Status != "pending" || task.WorkerID != "" || task.ChildRunID != "" {
					t.Fatalf("unselected work acquired an owner: %+v, workers=%d", task, len(s.Workers))
				}
			}
			s, err := a.executeActionWithResourceIdentity(context.Background(), id, call.ID, "exec", nil, func() ToolResult {
				changed, stop := store.SubscribeScheduling(id)
				defer stop()
				if err := settlementOperation(t, a, store, id, workers[0], func(child *Snapshot) { child.Run.Status = StatusCompleted }); err != nil {
					t.Fatal(err)
				}
				select {
				case <-changed:
				default:
					t.Fatal("no committed scheduling notification")
				}
				mid, err := store.Load(id)
				if err != nil {
					t.Fatal(err)
				}
				assertUnclaimed(&mid)
				if len(mid.Actions) != 1 || mid.Actions[0].CallID != call.ID || mid.Actions[0].Status != "started" || mid.Actions[0].Result != nil {
					t.Fatal("root Action was not in flight at settlement")
				}
				if len(mid.ChildReports) != 1 || mid.ChildReports[0].WorkerID != workers[0].ID || mid.ChildReports[0].Visit != workers[0].Visit || mid.ChildReports[0].CleanupStatus != "completed" {
					t.Fatalf("missing settled visit: %+v", mid.ChildReports)
				}
				capacity, err := a.WorkerCapacity(id)
				if err != nil || capacity.Active != 0 || capacity.Capacity != 1 {
					t.Fatalf("capacity after settlement: %+v, %v", capacity, err)
				}
				return ToolResult{Stdout: "index done"}
			}, func(string) (string, error) { return "test-resource", nil })
			if err != nil {
				t.Fatal(err)
			}
			assertUnclaimed(&s)
			if len(s.Actions) != 1 || s.Actions[0].CallID != call.ID || s.Actions[0].Status != "completed" || s.Actions[0].Result == nil || s.Actions[0].Result.Stdout != "index done" {
				t.Fatal("root Action lost or duplicated after settlement")
			}
		})
	}
}
