package agent

import (
	"errors"
	"testing"
)

func TestLocalClaimUnknownEffectsBlockEveryKeyShape(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, shape := range []string{"empty", "different", "inherited"} {
			t.Run(backend+"/"+shape, func(t *testing.T) {
				a, store := treeCapacityAgent(t, backend, MockProvider{})
				id := createTestRun(t, a)
				tasks := capacityTasks(1)
				tasks[0].ResourceKeys = []string{"parent"}
				if _, err := a.SetPlan(id, tasks); err != nil {
					t.Fatal(err)
				}
				local, w := capacityFixtureChild(t, a, id, "0")
				candidate := PlanTask{ID: "new-stage", Goal: "inspect next stage"}
				if shape == "different" {
					candidate.ResourceKeys = []string{"different"}
				} else if shape == "inherited" {
					candidate.ResourceKeys = []string{"parent"}
				}
				if _, err := local.SetPlan(w.RunID, []PlanTask{candidate}); err != nil {
					t.Fatal(err)
				}
				if _, err := store.Update(w.RunID, func(s *Snapshot) error {
					s.Actions = append(s.Actions, Action{Name: "exec", Adapter: "exec", Status: "uncertain", CallID: "old-unknown", Arguments: "{}"})
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				_, err := local.ClaimTask(w.RunID, candidate.ID, w.ID, 60)
				var busy *ExecutionIsolationError
				if !errors.As(err, &busy) || busy.Owner != w.RunID {
					t.Fatalf("unknown own effects admitted %s claim: %v", shape, err)
				}
				s, err := store.Load(w.RunID)
				if err != nil {
					t.Fatal(err)
				}
				if s.Plan.Tasks[0].Started || s.Plan.Tasks[0].WorkerID != "" || len(s.Actions) != 1 || s.Actions[0].Status != "uncertain" || s.Actions[0].Result != nil {
					t.Fatal("rejected claim changed pending task or unknown effect")
				}
			})
		}
	}
}
