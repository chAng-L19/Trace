package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Persist control directly: calling Pause would also interrupt descendants and
// could hide a watcher which never checks a stopped ancestor.
func TestActiveWorkerObservesOperatorStopAtEveryDepth(t *testing.T) {
	for _, depth := range []string{"parent", "ancestor"} {
		for _, status := range []Status{StatusPaused, StatusCancelled} {
			t.Run(depth+"/"+string(status), func(t *testing.T) {
				a, store, root, w := settlementFixture(t)
				parent := root
				if depth == "ancestor" {
					parent = w.RunID
					w = nestedSettlementWorker(t, a, store, parent)
				}
				unlock, err := store.AcquireRunLock(w.RunID)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
				ctx, cancel := context.WithCancel(context.Background())
				entered, done := make(chan struct{}), make(chan struct{})
				var runErr error
				go func() {
					defer close(done)
					_, runErr = a.runChildOperation(ctx, parent, w, func(_ *Agent, live context.Context, _ string) (Snapshot, error) {
						close(entered)
						<-live.Done()
						return Snapshot{}, context.Cause(live)
					})
				}()
				defer func() {
					cancel()
					select {
					case <-done:
					case <-time.After(5 * time.Second):
						t.Error("worker did not drain after test cancellation")
					}
				}()
				select {
				case <-entered:
				case <-done:
					t.Fatalf("operation exited before admission barrier: %v", runErr)
				case <-time.After(5 * time.Second):
					t.Fatal("operation never entered")
				}
				_, err = store.Update(root, func(s *Snapshot) error {
					s.Run.Status = status
					if status == StatusPaused {
						s.Run.PauseReason = "operator_pause"
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Fatal("worker missed persisted operator control")
				}
				if !errors.Is(runErr, context.Canceled) || !strings.Contains(runErr.Error(), "parent or ancestor stopped") {
					t.Fatalf("expected watcher cancellation, got %v", runErr)
				}
				child, err := store.Load(w.RunID)
				if err != nil {
					t.Fatal(err)
				}
				if !child.WorkerSettlement.matches(parent, w) {
					t.Fatal("stop settled a different visit")
				}
				if depth == "parent" && status == StatusPaused && (child.Run.Status != StatusPaused || child.Run.PauseReason != "parent_pause") {
					t.Fatalf("operator pause provenance lost: %+v", child.Run)
				}
			})
		}
	}
}

func TestReportPauseDeniesNewWorkerDispatchAtEveryDepth(t *testing.T) {
	for _, depth := range []string{"parent", "ancestor"} {
		t.Run(depth, func(t *testing.T) {
			a, store, root, middle := settlementFixture(t)
			if _, err := a.SetPlanCapacity(root, 2); err != nil {
				t.Fatal(err)
			}
			if _, err := a.SetPlan(middle.RunID, []PlanTask{{ID: "unclaimed", Goal: "summarize a local note"}}); err != nil {
				t.Fatal(err)
			}
			paused := root
			if depth == "parent" {
				paused = middle.RunID
			}
			if _, err := store.Update(paused, func(s *Snapshot) error {
				s.Run.Status, s.Run.PauseReason = StatusPaused, "child_report_delivery_pending"
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			before, err := store.Load(middle.RunID)
			if err != nil {
				t.Fatal(err)
			}
			w, err := a.DispatchTask(context.Background(), middle.RunID, "unclaimed")
			if err == nil {
				t.Fatal("new worker admitted during report pause", w)
			}
			want := "parent run is stopped"
			if depth == "ancestor" {
				want = "worker ancestor " + root + " is stopped"
			}
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("different gate rejected an otherwise ready task: %v", err)
			}
			after, err := store.Load(middle.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if len(after.Workers) != len(before.Workers) || valueHash(after.Plan.Tasks) != valueHash(before.Plan.Tasks) {
				t.Fatal("rejection changed the worker or task reservation")
			}
		})
	}
}
