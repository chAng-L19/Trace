package agent

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestWorkerWaitReturnsWhenAnotherBranchChangesRootCapacity(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, depth := range []string{"child", "grandchild"} {
			for _, change := range []string{"capacity", "sibling_finished"} {
				t.Run(backend+"/"+depth+"/"+change, func(t *testing.T) {
					a, store := treeCapacityAgent(t, backend, MockProvider{})
					root := createTestRun(t, a)
					if _, err := a.SetPlan(root, capacityTasks(2)); err != nil {
						t.Fatal(err)
					}
					capacity := 4
					if depth == "grandchild" {
						capacity++
					}
					if _, err := a.SetPlanCapacity(root, capacity); err != nil {
						t.Fatal(err)
					}
					_, left := capacityFixtureChild(t, a, root, "0")
					_, right := capacityFixtureChild(t, a, root, "1")
					if _, err := a.SetPlan(left.RunID, capacityTasks(2)); err != nil {
						t.Fatal(err)
					}
					_, own := capacityFixtureChild(t, a, left.RunID, "1")
					waitID := left.RunID
					if depth == "grandchild" {
						waitID = own.RunID
						if _, err := a.SetPlan(waitID, capacityTasks(2)); err != nil {
							t.Fatal(err)
						}
						_, own = capacityFixtureChild(t, a, waitID, "0")
					}
					if _, err := a.SetPlan(right.RunID, capacityTasks(1)); err != nil {
						t.Fatal(err)
					}
					_, sibling := capacityFixtureChild(t, a, right.RunID, "0")
					unlock, err := store.AcquireRunLock(own.RunID)
					if err != nil {
						t.Fatal(err)
					}
					defer unlock()
					before, err := a.WorkerCapacity(waitID)
					if err != nil || before.Active != capacity {
						t.Fatalf("fixture is not globally saturated: %+v %v", before, err)
					}
					ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
					defer cancel()
					done := make(chan error, 1)
					reason := ""
					go func() { _, err := a.waitWorkers(ctx, waitID, 30, &reason); done <- err; close(done) }()
					defer func() { cancel(); <-done }()
					awaitNaturalWaitSubscription(t, ctx, store, waitID, done)
					switch change {
					case "capacity":
						if _, err := a.SetPlanCapacity(root, capacity+1); err != nil {
							t.Fatal(err)
						}
					case "sibling_finished":
						if err := settlementOperation(t, a, store, right.RunID, sibling, func(s *Snapshot) { s.Run.Status = StatusCompleted }); err != nil {
							t.Fatal(err)
						}
					}
					select {
					case err := <-done:
						if err != nil || reason != "state_changed" {
							t.Fatalf("root capacity change did not wake nested waiter: %s %v", reason, err)
						}
					case <-time.After(5 * time.Second):
						t.Fatal("nested waiter ignored free capacity in another branch")
					}
					current, err := store.Load(waitID)
					if err != nil || len(current.Workers) != 1 || current.Workers[0].Status != "running" {
						t.Fatalf("capacity observation settled or dispatched unrelated work: %+v %v", current.Workers, err)
					}
				})
			}
		}
	}
}

func TestWorkerWaitRetainedCapacityLimitDoesNotStopScheduling(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store := treeCapacityAgent(t, backend, MockProvider{})
			root := createTestRun(t, a)
			if _, err := a.SetPlan(root, capacityTasks(2)); err != nil {
				t.Fatal(err)
			}
			if _, err := a.SetPlanCapacity(root, 3); err != nil {
				t.Fatal(err)
			}
			_, left := capacityFixtureChild(t, a, root, "0")
			_, history := capacityFixtureChild(t, a, root, "1")
			if err := settlementOperation(t, a, store, root, history, func(s *Snapshot) { s.Run.Status = StatusCompleted }); err != nil {
				t.Fatal(err)
			}
			if _, err := a.SetPlan(left.RunID, capacityTasks(2)); err != nil {
				t.Fatal(err)
			}
			_, own := capacityFixtureChild(t, a, left.RunID, "1")
			unlock, err := store.AcquireRunLock(own.RunID)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			count := activityProjectionMaxBytes/(2*int(reflect.TypeOf(Action{}).Size())) + 1
			if _, err := store.Update(history.RunID, func(s *Snapshot) error {
				s.Actions = make([]Action, count)
				for i := range s.Actions {
					s.Actions[i] = Action{Adapter: "exec", Status: "completed", Result: &ToolResult{}}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := a.WorkerCapacityContext(context.Background(), left.RunID); !errors.Is(err, errActivityTooLarge) {
				t.Fatalf("fixture did not exceed display projection limit: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
			defer cancel()
			done := make(chan error, 1)
			reason := ""
			go func() { _, err := a.waitWorkers(ctx, left.RunID, 240, &reason); done <- err; close(done) }()
			defer func() { cancel(); <-done }()
			awaitNaturalWaitSubscription(t, ctx, store, left.RunID, done)
			if _, err := a.SetPlanCapacity(root, 4); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil || reason != "state_changed" {
					t.Fatalf("display limit stopped scheduling wait: %s %v", reason, err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			current, err := store.Load(left.RunID)
			if err != nil || len(current.Workers) != 1 || current.Workers[0].Status != "running" {
				t.Fatalf("read-only fallback changed active worker: %+v %v", current.Workers, err)
			}
			cancel()
			if _, err := a.waitWorkers(ctx, left.RunID, 240, nil); !errors.Is(err, context.Canceled) {
				t.Fatalf("capacity fallback hid cancellation: %v", err)
			}
		})
	}
}

func TestWorkerWaitCapacityContentionKeepsEventLoopResponsive(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store := treeCapacityAgent(t, backend, MockProvider{})
			id := createTestRun(t, a)
			unlock, err := store.acquireStoreLock()
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			state, ready, err := a.tryWorkerWaitCapacity(ctx, id)
			if err != nil || ready || state.RootRunID != "" {
				t.Fatalf("busy capacity read blocked or invented state: %+v %t %v", state, ready, err)
			}
			unlock()
			state, ready, err = a.tryWorkerWaitCapacity(ctx, id)
			if err != nil || !ready || state.RootRunID != id || state.Active != 0 {
				t.Fatalf("released capacity did not become readable: %+v %t %v", state, ready, err)
			}
			cancel()
			if _, ready, err := a.tryWorkerWaitCapacity(ctx, id); ready || !errors.Is(err, context.Canceled) {
				t.Fatalf("supplementary read hid cancellation: %t %v", ready, err)
			}
		})
	}
}
