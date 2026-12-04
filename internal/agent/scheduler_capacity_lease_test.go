package agent

import (
	"testing"
	"time"
)

func TestTreeWorkerCapacityDeduplicatesLiveIdentityAfterLeaseDelay(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store := treeCapacityAgent(t, backend, MockProvider{})
			root := createTestRun(t, a)
			if _, err := a.SetPlan(root, capacityTasks(2)); err != nil {
				t.Fatal(err)
			}
			if _, err := a.SetPlanCapacity(root, 2); err != nil {
				t.Fatal(err)
			}
			local, w := capacityFixtureChild(t, a, root, "0")
			if _, err := a.SetPlan(w.RunID, capacityTasks(1)); err != nil {
				t.Fatal(err)
			}
			if _, err := local.ClaimTask(w.RunID, "0", w.ID, 3600); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Update(root, func(s *Snapshot) error { s.Plan.Tasks[0].LeaseUntil = time.Now().Add(-time.Hour); return nil }); err != nil {
				t.Fatal(err)
			}
			state, err := a.WorkerCapacity(root)
			if err != nil || state.Active != 1 {
				t.Fatalf("one executor counted more than once after heartbeat delay: %+v %v", state, err)
			}
			if _, err := a.ClaimTask(root, "1", "independent", 3600); err != nil {
				t.Fatalf("real spare slot blocked: %v", err)
			}
			if _, err := store.Update(root, func(s *Snapshot) error { s.Workers[0].Visit++; return nil }); err != nil {
				t.Fatal(err)
			}
			state, err = a.WorkerCapacity(root)
			if err != nil || state.Active != 3 {
				t.Fatalf("unproven stale visit borrowed a current slot: %+v %v", state, err)
			}
		})
	}
}
