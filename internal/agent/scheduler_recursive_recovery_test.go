package agent

import (
	"testing"
	"time"
)

func TestSchedulerRecursiveRecoveryDoesNotBorrowItsOwnRunLock(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			provider := &scriptedProvider{}
			a, store := treeCapacityAgent(t, backend, provider)
			root := createTestRun(t, a)
			if _, err := a.SetPlan(root, []PlanTask{{ID: "work", Goal: "retain unknown execution"}}); err != nil {
				t.Fatal(err)
			}
			local, w := capacityFixtureChild(t, a, root, "work")
			if _, err := a.SetPlan(w.RunID, []PlanTask{{ID: "local", Goal: "work in the current visit"}}); err != nil {
				t.Fatal(err)
			}
			if _, err := local.ClaimTask(w.RunID, "local", w.ID, 30); err != nil {
				t.Fatal(err)
			}
			parent, err := store.Update(root, func(s *Snapshot) error {
				s.Plan.Tasks[0].LeaseUntil = time.Now().UTC().Add(-time.Minute)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			before, err := store.Update(w.RunID, func(s *Snapshot) error {
				s.Plan.Tasks[0].LeaseUntil = time.Now().UTC().Add(-time.Minute)
				s.Actions = append(s.Actions, Action{RequestID: "historical", CallID: "unknown", Name: "exec", Adapter: "exec", Arguments: "{}", Status: "uncertain", ResourceCleanupStatus: "completed"})
				s.WorkerSettlement = &WorkerSettlement{ParentRunID: root, TaskID: w.TaskID, WorkerID: w.ID, RunID: w.RunID, Visit: w.Visit, CleanupStatus: "completed", CleanupVersion: 1, DescendantSettlementPending: true, ObservedAt: time.Now().UTC()}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, matches := localWorkerIdentity(&parent, &before, w.ID, w.Visit); !matches {
				t.Fatal("fixture lost the current running worker identity")
			}
			unlock, err := store.AcquireRunLock(w.RunID)
			if err != nil {
				t.Fatalf("fixture has a live executor instead of an idle recovery candidate: %v", err)
			}
			unlock()
			for pass := 0; pass < 2; pass++ {
				recovered, err := a.RecoverWorkers(root)
				if err != nil {
					t.Fatalf("recursive recovery pass %d: %v", pass, err)
				}
				child, err := store.Load(w.RunID)
				if err != nil {
					t.Fatal(err)
				}
				task := child.Plan.Tasks[0]
				if task.Status != "uncertain" || !task.LocalExecution || task.WorkerID != w.ID || task.LocalWorkerVisit != w.Visit || task.ChildRunID != "" {
					t.Fatalf("recovery's own lock preserved running local work or changed its owner: %+v", task)
				}
				if recovered.Plan.Tasks[0].Status != "uncertain" || recovered.Workers[0].Status != "uncertain" || recovered.Workers[0].CleanupStatus != "completed" || recovered.Workers[0].Visit != w.Visit || occupiedWorkerSlots(&recovered) != 1 || hasString(recovered.Plan.Frontier, "work") {
					t.Fatalf("recursive recovery promoted unknown execution or released its reservation: %+v %+v", recovered.Plan, recovered.Workers)
				}
				if valueHash(child.Actions) != valueHash(before.Actions) || valueHash(child.Requests) != valueHash(before.Requests) || valueHash(child.Responses) != valueHash(before.Responses) || valueHash(child.Evidence) != valueHash(before.Evidence) || len(provider.requests) != 0 || !child.WorkerSettlement.matches(root, w) || child.WorkerSettlement.CleanupStatus != "completed" {
					t.Fatal("recovery replayed unknown work, invented results or changed the cleanup receipt identity")
				}
				expired := 0
				for _, event := range child.Events {
					if event.Type == "worker_lease_expired" {
						expired++
					}
				}
				if expired != 1 {
					t.Fatalf("recursive recovery did not persist exactly one local expiry: %d", expired)
				}
			}
		})
	}
}
