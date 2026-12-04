package agent

import (
	"context"
	"strconv"
	"testing"
	"time"
)

func TestWorkerWaitReturnsOnDispatchContractChange(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, change := range []string{"capacity", "frontier", "priority", "resource"} {
			t.Run(backend+"/"+change, func(t *testing.T) {
				a, store, id, workers := workerWaitFixture(t, backend, 1)
				unlock, err := store.AcquireRunLock(workers[0].RunID)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
				if _, err := a.UpdatePlan(id, []PlanTask{{ID: "pending", Goal: "independent work"}}, "append"); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
				defer cancel()
				done := make(chan error, 1)
				reason := ""
				go func() { _, err := a.waitWorkers(ctx, id, 30, &reason); done <- err; close(done) }()
				defer func() { cancel(); <-done }()
				awaitNaturalWaitSubscription(t, ctx, store, id, done)
				// Repeat the committed edit if it races the wait's initial Observe.
				ticker := time.NewTicker(20 * time.Millisecond)
				defer ticker.Stop()
				for i := 0; ; i++ {
					if _, err := store.Update(id, func(s *Snapshot) error {
						task, err := planTask(s, "pending")
						if err != nil {
							return err
						}
						switch change {
						case "capacity":
							s.Plan.Capacity = 2 + i%2
						case "frontier":
							s.Plan.Tasks = append(s.Plan.Tasks, PlanTask{ID: "new-" + strconv.Itoa(i), Goal: "new work", Status: "pending"})
							refreshFrontier(&s.Plan)
						case "priority":
							task.Priority = i + 1
						case "resource":
							task.ResourceKeys = []string{strconv.Itoa(i)}
						}
						addEvent(s, "plan_updated", "dispatch contract changed", nil)
						return nil
					}); err != nil {
						t.Fatal(err)
					}
					select {
					case err := <-done:
						if err != nil || reason != "state_changed" {
							t.Fatalf("wait did not observe %s: %s %v", change, reason, err)
						}
						return
					case <-ctx.Done():
						t.Fatal("committed dispatch contract did not wake explicit worker_wait")
					case <-ticker.C:
					}
				}
			})
		}
	}
}

func TestSchedulingPlanFingerprintIgnoresLeaseAndReasoning(t *testing.T) {
	plan := PlanState{Capacity: 2, Tasks: []PlanTask{{ID: "task", Status: "running"}}}
	before := schedulingPlanFingerprint(plan)
	plan.ReasonedThrough = 12
	plan.Tasks[0].LeaseUntil = time.Now().Add(time.Hour)
	if got := schedulingPlanFingerprint(plan); got != before {
		t.Fatal("lease heartbeat or reasoning cursor changed dispatch contract")
	}
	if plan.Tasks[0].LeaseUntil.IsZero() {
		t.Fatal("fingerprint mutated original task")
	}
}
