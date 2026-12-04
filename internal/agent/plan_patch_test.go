package agent

import (
	"context"
	"reflect"
	"testing"
)

func TestModelPlanSparsePatchPreservesTaskContract(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store := treeCapacityAgent(t, backend, MockProvider{})
			id := createTestRun(t, a)
			original := PlanTask{ID: "inspect", Goal: "inspect the current object", Priority: 2,
				ResourceKeys: []string{"object-one"}, CompletionCriteria: "report observed facts",
				EstimatedSeconds: 120, ExpectedProgress: "save findings", ExpectedArtifacts: []string{"notes.md"},
				Requirements: []VerificationRequirement{{ID: "old", Description: "old check", Category: "goal", ToolID: "exec",
					ArgumentsHash: promptHash("old probe"), RequireReview: true, Predicate: EvidencePredicate{Kind: "contains", Value: "OLD"}}}}
			if _, err := a.SetPlan(id, []PlanTask{original}); err != nil {
				t.Fatal(err)
			}
			patch := func(arguments string) error {
				_, err := a.builtin(context.Background(), id, ToolCall{Name: "plan", Arguments: arguments})
				return err
			}
			if err := patch(`{"mode":"patch","tasks":[{"id":"inspect","priority":9}]}`); err != nil {
				t.Fatal(err)
			}
			saved, err := store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			expected := original
			expected.Priority, expected.Status = 9, "pending"
			if !reflect.DeepEqual(saved.Plan.Tasks[0], expected) {
				t.Fatalf("sparse patch changed omitted fields: %+v", saved.Plan.Tasks[0])
			}
			if err := patch(`{"mode":"patch","tasks":[{"id":"inspect","priority":0,"resource_keys":[]}]}`); err != nil {
				t.Fatal(err)
			}
			saved, err = store.Load(id)
			if err != nil || saved.Plan.Tasks[0].Priority != 0 || len(saved.Plan.Tasks[0].ResourceKeys) != 0 || saved.Plan.Tasks[0].CompletionCriteria != original.CompletionCriteria {
				t.Fatalf("explicit zero/empty values were not applied: %+v %v", saved.Plan, err)
			}
			if err := patch(`{"mode":"patch","tasks":[{"id":"inspect","requirements":[{"id":"new","description":"new check","category":"goal","predicate":{"kind":"contains","value":"NEW"}}]}]}`); err != nil {
				t.Fatal(err)
			}
			saved, err = store.Load(id)
			if err != nil || len(saved.Plan.Tasks[0].Requirements) != 1 {
				t.Fatalf("replacement requirements: %+v %v", saved.Plan, err)
			}
			requirement := saved.Plan.Tasks[0].Requirements[0]
			if requirement.ID != "new" || requirement.ToolID != "" || requirement.ArgumentsHash != "" || requirement.RequireReview {
				t.Fatalf("new array inherited old requirement fields: %+v", requirement)
			}
			before := saved.Plan
			for _, arguments := range []string{
				`{"mode":"patch","tasks":[{"id":"inspect","goal":""}]}`,
				`{"mode":"patch","tasks":[{"id":"new","priority":4}]}`,
				`{"mode":"replace","tasks":[{"id":"inspect","priority":4}]}`,
				`{"mode":"patch","tasks":[{"id":"inspect","priority":"4"}]}`,
			} {
				if err := patch(arguments); err == nil {
					t.Fatalf("accepted invalid plan update: %s", arguments)
				}
				after, err := store.Load(id)
				if err != nil || !reflect.DeepEqual(before, after.Plan) {
					t.Fatalf("rejected update changed the plan: %+v %v", after.Plan, err)
				}
			}
			if _, err := a.ClaimTask(id, "inspect", "owner", 30); err != nil {
				t.Fatal(err)
			}
			active, err := store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			for _, arguments := range []string{
				`{"mode":"patch","tasks":[{"id":"inspect","goal":"change started work"}]}`,
				`{"mode":"patch","tasks":[{"id":"inspect","requirements":[{"id":"different","description":"changed","category":"goal","predicate":{"kind":"contains","value":"OTHER"}}]}]}`,
			} {
				if err := patch(arguments); err == nil {
					t.Fatal("patch changed an active task contract")
				}
				after, err := store.Load(id)
				if err != nil || !reflect.DeepEqual(active.Plan, after.Plan) {
					t.Fatalf("rejected active patch mutated nested fields: %+v %v", after.Plan, err)
				}
			}
		})
	}
}
