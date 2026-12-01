package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestOperatorPauseTakesOverReportPause(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, depth := range []string{"parent", "ancestor"} {
			t.Run(backend+"/"+depth, func(t *testing.T) {
				a, store := treeCapacityAgent(t, backend, MockProvider{})
				root := createTestRun(t, a)
				if _, err := a.SetPlanCapacity(root, 2); err != nil {
					t.Fatal(err)
				}
				if _, err := a.SetPlan(root, capacityTasks(1)); err != nil {
					t.Fatal(err)
				}
				local, w := capacityFixtureChild(t, a, root, "0")
				parent := root
				if depth == "ancestor" {
					parent = w.RunID
					if _, err := local.SetPlan(parent, capacityTasks(1)); err != nil {
						t.Fatal(err)
					}
					_, w = capacityFixtureChild(t, local, parent, "0")
				}
				unlock, err := store.AcquireRunLock(w.RunID)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				entered, done := make(chan struct{}), make(chan error, 1)
				go func() {
					_, err := a.runChildOperation(ctx, parent, w, func(_ *Agent, live context.Context, _ string) (Snapshot, error) {
						close(entered)
						<-live.Done()
						return Snapshot{}, context.Cause(live)
					})
					done <- err
				}()
				defer func() {
					cancel()
					select {
					case <-done:
					case <-time.After(5 * time.Second):
						t.Error("operator-pause test did not drain")
					}
				}()
				select {
				case <-entered:
				case err := <-done:
					t.Fatalf("operation ended before barrier: %v", err)
				case <-time.After(5 * time.Second):
					t.Fatal("worker did not enter")
				}
				if _, err := store.Update(root, func(s *Snapshot) error {
					s.Run.Status = StatusPaused
					s.Run.PauseReason = "child_report_delivery_pending"
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				paused, err := a.Pause(root)
				if err != nil || paused.Run.PauseReason != "operator_pause" {
					t.Fatalf("public pause could not take over delivery pause: %+v %v", paused.Run, err)
				}
				select {
				case err = <-done:
					done <- err
				case <-time.After(5 * time.Second):
					t.Fatal("public pause did not interrupt admitted worker")
				}
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("operator pause lost cancellation: %v", err)
				}
				child, err := store.Load(w.RunID)
				if err != nil {
					t.Fatal(err)
				}
				if child.Run.Status != StatusPaused || child.Run.PauseReason != "parent_pause" || !child.WorkerSettlement.matches(parent, w) {
					t.Fatalf("operator takeover did not persist same visit pause: %+v %+v", child.Run, child.WorkerSettlement)
				}
			})
		}
	}
}
