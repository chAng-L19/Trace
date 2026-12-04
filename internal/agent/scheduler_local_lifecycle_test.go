package agent

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestLocalWorkerLeaseDelayedClaimAndResume(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, operation := range []string{"claim", "resume_paused", "resume_failed"} {
			for _, proof := range []string{"active", "unbound", "cancelled", "idle", "stale"} {
				t.Run(backend+"/"+operation+"/"+proof, func(t *testing.T) {
					a, store := treeCapacityAgent(t, backend, MockProvider{})
					root := createTestRun(t, a)
					if _, err := a.SetPlan(root, capacityTasks(1)); err != nil {
						t.Fatal(err)
					}
					local, w := capacityFixtureChild(t, a, root, "0")
					releaseRun := func() {}
					defer func() { releaseRun() }()
					if _, err := a.SetPlan(w.RunID, capacityTasks(1)); err != nil {
						t.Fatal(err)
					}
					if operation != "claim" {
						if _, err := local.ClaimTask(w.RunID, "0", w.ID, 30); err != nil {
							t.Fatal(err)
						}
						if err := settlementOperation(t, a, store, root, w, func(s *Snapshot) { s.Run.Status = StatusPaused; s.Run.PauseReason = "parent_pause" }); err != nil {
							t.Fatal(err)
						}
						snap, err := store.Load(w.RunID)
						if err != nil {
							t.Fatal(err)
						}
						unlock, err := store.AcquireRunLock(w.RunID)
						if err != nil {
							t.Fatal(err)
						}
						releaseRun = sync.OnceFunc(unlock)
						_, release, next, err := a.prepareWorkerResume(context.Background(), snap)
						if err != nil {
							t.Fatal(err)
						}
						if release != nil {
							defer release()
						}
						w = next
						local.workerVisit = w.Visit
						if operation == "resume_failed" {
							if _, err := store.Update(w.RunID, func(s *Snapshot) error { s.Run.Status = StatusFailed; return nil }); err != nil {
								t.Fatal(err)
							}
						}
					} else if proof != "idle" {
						unlock, err := store.AcquireRunLock(w.RunID)
						if err != nil {
							t.Fatal(err)
						}
						releaseRun = sync.OnceFunc(unlock)
					}
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					if proof != "unbound" {
						local.bindExecutorLifecycle(ctx, root, w)
					}
					if proof == "cancelled" {
						cancel()
					}
					if proof == "idle" {
						releaseRun()
					}
					if _, err := store.Update(root, func(s *Snapshot) error {
						s.Plan.Tasks[0].LeaseUntil = time.Now().Add(-time.Minute)
						if proof == "stale" {
							s.Workers[0].Visit++
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
					before, err := store.Load(w.RunID)
					if err != nil {
						t.Fatal(err)
					}
					if operation == "claim" {
						_, err = local.ClaimTask(w.RunID, "0", w.ID, 30)
					} else {
						err = local.resumeLocalTaskVisit(w.RunID, w)
					}
					if proof == "active" && err != nil {
						t.Fatalf("current locked lifecycle rejected delayed heartbeat: %v", err)
					}
					if proof != "active" && err == nil {
						t.Fatal("missing current lifecycle proof admitted execution")
					}
					after, loadErr := store.Load(w.RunID)
					if loadErr != nil {
						t.Fatal(loadErr)
					}
					if valueHash(before.Actions) != valueHash(after.Actions) || len(before.Requests) != len(after.Requests) {
						t.Fatal("claim or identity handoff replayed an action")
					}
					if err != nil && valueHash(before.Plan) != valueHash(after.Plan) {
						t.Fatal("rejected lifecycle mutated local plan")
					}
					if operation != "claim" && proof == "active" && after.Plan.Tasks[0].LocalWorkerVisit != w.Visit {
						t.Fatal("resume did not attach current visit")
					}
				})
			}
		}
	}
}
