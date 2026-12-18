package agent

import (
	"context"
	"testing"
	"time"
)

func TestContinuedDispatchSkipsClaimsWhenRootSlotsAreOccupied(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, id, _ := workerWaitFixture(t, backend, 1)
			if _, err := a.UpdatePlan(id, []PlanTask{{ID: "next", Goal: "review appendix"}}, "append"); err != nil {
				t.Fatal(err)
			}
			if err := a.setContinuedDispatch(context.Background(), id, "next", true); err != nil {
				t.Fatal(err)
			}
			snapshot, err := store.Observe(id)
			if err != nil {
				t.Fatal(err)
			}
			result, err := a.dispatchObservedFrontier(context.Background(), context.Background(), context.Background(), snapshot, true)
			if err != nil || len(result.Workers) != 0 || len(result.Blockers) != 1 || result.Blockers[0].Kind != "deferred_capacity" {
				t.Fatalf("occupied root slot triggered another admission scan: %+v %v", result, err)
			}
			task, err := planTask(&Snapshot{Plan: snapshot.Plan}, "next")
			if err != nil || task.Started || task.WorkerID != "" || task.ChildRunID != "" {
				t.Fatalf("pending work acquired an owner: %+v %v", task, err)
			}
		})
	}
}

func TestContinuedDispatchBlockersFollowSelection(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, scope := range []string{"selected", "whole-plan", "real-dependency", "unselected-progress"} {
			t.Run(backend+"/"+scope, func(t *testing.T) {
				a, store := treeCapacityAgent(t, backend, successProvider{})
				id := createTestRun(t, a)
				tasks := []PlanTask{{ID: "selected", Goal: "review minutes"}, {ID: "other", Goal: "review appendix", Dependencies: []string{"dependency"}}, {ID: "dependency", Goal: "index appendix"}}
				if scope == "real-dependency" {
					tasks[0].Dependencies = []string{"dependency"}
				}
				if _, err := a.SetPlan(id, tasks); err != nil {
					t.Fatal(err)
				}
				if err := a.setContinuedDispatch(context.Background(), id, "selected", true); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					if err := a.StopWorkers(ctx); err != nil {
						t.Error(err)
					}
				})
				if scope == "unselected-progress" {
					if _, err := store.Update(id, func(s *Snapshot) error {
						s.Plan.ContinuousDispatch = nil
						s.Plan.WorkProgress = []WorkProgress{{WorkReference: WorkReference{TaskID: "other", ItemID: "appendix"}, Status: "pending"}}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				}
				result, err := a.dispatchSelectedFrontier(context.Background(), context.Background(), id, scope != "whole-plan")
				if err != nil {
					t.Fatal(err)
				}
				other, selected := false, false
				for _, blocker := range result.Blockers {
					other = other || blocker.TaskID == "other"
					selected = selected || blocker.TaskID == "selected"
				}
				switch scope {
				case "selected":
					if len(result.Workers) != 1 || result.Workers[0].TaskID != "selected" || other {
						t.Fatalf("unselected blocker leaked: %+v", result)
					}
				case "whole-plan":
					if !other {
						t.Fatal("whole-plan dependency diagnostic disappeared")
					}
				case "real-dependency":
					if !selected || other {
						t.Fatalf("selected dependency diagnostic incorrect: %+v", result)
					}
				case "unselected-progress":
					if result.State != "no_ready_tasks" || len(result.Blockers) != 0 {
						t.Fatalf("unselected progress changed receipt: %+v", result)
					}
				}
			})
		}
	}
}
