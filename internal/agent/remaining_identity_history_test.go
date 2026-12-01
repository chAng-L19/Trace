package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChildRemainingIdentityStaysStableWhenChildAddsCollidingID(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store := treeCapacityAgent(t, backend, MockProvider{})
			id := createTestRun(t, a)
			item := finiteWork("x")
			item.Goal = "verify A"
			if _, err := a.SetPlan(id, []PlanTask{{ID: "stage", Goal: "stage", WorkItems: []WorkItem{item}}}); err != nil {
				t.Fatal(err)
			}
			child := Snapshot{Run: Run{ID: "C", ParentTaskID: "stage"}, Result: Result{Remaining: []RemainingWork{{ID: "x", Goal: "verify B", NextAction: "inspect B"}}}}
			if _, err := store.Update(id, func(s *Snapshot) error {
				if !mergeRemainingWork(&s.Plan.Tasks[0], &child) {
					t.Fatal("first obligation not merged")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			reopened, err := NewStore(store.root)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			child.Result.Remaining = append(child.Result.Remaining, RemainingWork{ID: "C/x", Goal: "verify D", NextAction: "inspect D"})
			s, err := reopened.Update(id, func(s *Snapshot) error {
				if !mergeRemainingWork(&s.Plan.Tasks[0], &child) {
					t.Fatal("new child declaration not received")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]RemainingWork{}
			for _, remaining := range s.Plan.Tasks[0].Remaining {
				got[remaining.ID] = remaining
			}
			if len(got) != 2 || got["C/x"].Goal != "verify B" || got["C/C/x"].Goal != "verify D" || got["C/x"].SourceRunID != "C" || got["C/x"].SourceItemID != "x" {
				t.Fatalf("previously issued continuation identity moved: %+v", got)
			}
			if _, err := reopened.Update(id, func(s *Snapshot) error {
				if mergeRemainingWork(&s.Plan.Tasks[0], &child) {
					t.Fatal("repeated merge duplicated obligations")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			for _, original := range child.Result.Remaining {
				if original.SourceRunID != "" || original.SourceItemID != "" {
					t.Fatal("receiving projection rewrote raw child declaration")
				}
			}
		})
	}
}

func TestChildRemainingSameGoalKeepsDistinctSourceAndLegacyID(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, legacy := range []bool{false, true} {
			name := "source_fields"
			if legacy {
				name = "legacy"
			}
			t.Run(backend+"/"+name, func(t *testing.T) {
				a, store := treeCapacityAgent(t, backend, MockProvider{})
				id := createTestRun(t, a)
				item := finiteWork("x")
				item.Goal = "verify A"
				if _, err := a.SetPlan(id, []PlanTask{{ID: "stage", Goal: "stage", WorkItems: []WorkItem{item}}}); err != nil {
					t.Fatal(err)
				}
				child := Snapshot{Run: Run{ID: "C", ParentTaskID: "stage"}, Result: Result{Remaining: []RemainingWork{{ID: "x", Goal: "verify B", NextAction: "inspect B"}}}}
				if _, err := store.Update(id, func(s *Snapshot) error {
					mergeRemainingWork(&s.Plan.Tasks[0], &child)
					if legacy {
						s.Plan.Tasks[0].Remaining[0].SourceRunID = ""
						s.Plan.Tasks[0].Remaining[0].SourceItemID = ""
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				reopened, err := NewStore(store.root)
				if err != nil {
					t.Fatal(err)
				}
				defer reopened.Close()
				child.Result.Remaining = append(child.Result.Remaining, RemainingWork{ID: "C/x", Goal: "verify B", NextAction: "inspect B again"})
				s, err := reopened.Update(id, func(s *Snapshot) error {
					if !mergeRemainingWork(&s.Plan.Tasks[0], &child) {
						t.Fatal("distinct same-goal declaration lost")
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				got := map[string]RemainingWork{}
				for _, remaining := range s.Plan.Tasks[0].Remaining {
					got[remaining.ID] = remaining
				}
				first, second := got["C/x"], got["C/C/x"]
				wantRun, wantItem := "C", "x"
				if legacy {
					wantRun, wantItem = "", ""
				}
				if len(got) != 2 || first.SourceRunID != wantRun || first.SourceItemID != wantItem || first.NextAction != "inspect B" || second.SourceRunID != "C" || second.SourceItemID != "C/x" || second.NextAction != "inspect B again" {
					t.Fatalf("source identity or issued ID was lost: %+v", got)
				}
				if _, err := reopened.Update(id, func(s *Snapshot) error {
					if mergeRemainingWork(&s.Plan.Tasks[0], &child) {
						t.Fatal("repeat created new obligations")
					}
					_, reason := inheritedRemainingWork(s.Plan.Tasks[0], &child, child.Result.Remaining[0])
					if reason == "" {
						t.Fatal("stable identity lost its conflict explanation")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				for _, original := range child.Result.Remaining {
					if original.SourceRunID != "" || original.SourceItemID != "" {
						t.Fatal("raw child declaration was rewritten")
					}
				}
			})
		}
	}
}

// Persist the child and its settled visit before the parent references it.
// Only the legacy parent source fields are missing; source validation stays on.
func persistLegacyRemainingStage(t *testing.T, a *Agent, store *Store, id, mode string, proof string) (Snapshot, WorkReference) {
	t.Helper()
	child, err := a.CreateConfigured("settled original stage", RunConfiguration{role: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	legacyID := child.Run.ID + "/x"
	items := []RemainingWork{{ID: "x", Goal: "verify B", NextAction: "inspect B"}, {ID: legacyID, Goal: "verify B", NextAction: "inspect B"}}
	if mode == "replacement_child" {
		legacyID, items = "x", items[:1]
	}
	ref := WorkReference{TaskID: "stage", ItemID: legacyID}
	parent, err := store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	follow := PlanTask{ID: "follow", Goal: "verify B", Continues: []WorkReference{ref}}
	if proof != "" {
		follow.Status, follow.EvidenceRunID, follow.SuccessContains, follow.EvidenceIDs = "verified", id, "old obligation independently verified", []string{proof}
	}
	parent.Plan.Tasks = []PlanTask{
		{ID: "stage", Goal: "stage", Status: "completed", ChildRunID: child.Run.ID, Remaining: []RemainingWork{{ID: legacyID, Goal: "verify B", NextAction: "inspect B"}}},
		follow,
	}
	bindWorkSource(&parent, 0, &child)
	resultValidationSource(t, &child, "stage-proof", "read", "builtin", "stage observation")
	resultValidationClaim(t, &child, Result{Status: "success", EvidenceIDs: []string{"stage-proof"}, Remaining: items})
	refreshResult(&child)
	child.WorkerSettlement.BusinessSourceHash = workerBusinessSourceHash(&child)
	child, err = store.Update(child.Run.ID, func(s *Snapshot) error { *s = child; return nil })
	if err != nil || child.Result.Status != "success" {
		t.Fatalf("invalid settled child fixture: %+v %v", child.Result, err)
	}
	settled, err := store.Update(id, func(s *Snapshot) error {
		s.Plan.Tasks, s.Workers = parent.Plan.Tasks, parent.Workers
		if proof != "" {
			resultValidationClaim(t, s, Result{Status: "success", EvidenceIDs: []string{proof}})
		}
		return nil
	})
	if err != nil || settled.Plan.Tasks[0].Status != "completed" {
		t.Fatalf("stage source was not settled: %+v %v", settled.Plan.Tasks, err)
	}
	return child, ref
}

func TestChildRemainingLegacyAmbiguityPreservesOldReferences(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, mode := range []string{"two_candidates", "replacement_child"} {
			t.Run(backend+"/"+mode, func(t *testing.T) {
				a, store := treeCapacityAgent(t, backend, MockProvider{})
				id := createTestRun(t, a)
				child, ref := persistLegacyRemainingStage(t, a, store, id, mode, "")
				for repeat := 0; repeat < 2; repeat++ {
					reopened, err := NewStore(store.root)
					if err != nil {
						t.Fatal(err)
					}
					defer reopened.Close()
					s, err := reopened.Update(id, func(s *Snapshot) error {
						if mergeRemainingWork(&s.Plan.Tasks[0], &child) {
							t.Fatal("unattributed legacy group issued new IDs")
						}
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
					got := s.Plan.Tasks[0].Remaining
					if s.Plan.Tasks[0].Status != "completed" || len(got) != 1 || got[0].ID != ref.ItemID || got[0].SourceRunID != "" || got[0].SourceItemID != "" || s.Plan.Tasks[1].Continues[0] != ref {
						t.Fatalf("legacy reference or source binding changed: %+v", s.Plan.Tasks)
					}
					found := false
					for _, progress := range s.Plan.WorkProgress {
						if progress.TaskID == ref.TaskID && progress.ItemID == "" && progress.Status == "invalid" && strings.Contains(progress.Reason, child.Run.ID) && strings.Contains(progress.Reason, ref.ItemID) {
							found = true
						}
					}
					if !found {
						t.Fatalf("legacy ambiguity was hidden: %+v", s.Plan.WorkProgress)
					}
				}
			})
		}
	}
}

func TestChildRemainingLegacyConflictSurvivesVerifiedOldFollow(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, mode := range []string{"two_candidates", "replacement_child"} {
			t.Run(backend+"/"+mode, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "observed.txt")
				if err := os.WriteFile(path, []byte("old obligation independently verified"), 0600); err != nil {
					t.Fatal(err)
				}
				args, _ := json.Marshal(map[string]string{"path": path})
				call := ToolCall{ID: "probe", Name: "read", Arguments: string(args)}
				a, store := treeCapacityAgent(t, backend, manualProvider(call))
				id := createTestRun(t, a)
				waitTestRun(t, a, id)
				observed, err := a.executePendingTool(context.Background(), id, call)
				if err != nil || len(observed.Actions) != 1 || observed.Actions[0].Result == nil {
					t.Fatalf("actual read failed: %+v %v", observed.Actions, err)
				}
				proof := observed.Actions[0].Result.EvidenceID
				child, ref := persistLegacyRemainingStage(t, a, store, id, mode, proof)
				reopened, err := NewStore(store.root)
				if err != nil {
					t.Fatal(err)
				}
				defer reopened.Close()
				s, err := reopened.Update(id, func(s *Snapshot) error {
					if mergeRemainingWork(&s.Plan.Tasks[0], &child) {
						t.Fatal("legacy conflict issued new work")
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				if s.Plan.Tasks[0].Status != "completed" || s.Plan.Tasks[1].Status != "verified" || workProgressStatus(s.Plan, ref) != "verified" {
					t.Fatalf("settled stage or real continuation proof revoked: %+v %+v", s.Plan.Tasks, s.Plan.WorkProgress)
				}
				gaps := workProgressGaps(&s)
				if len(gaps) != 1 || !strings.Contains(gaps[0], "legacy remaining stage/"+ref.ItemID) || !strings.Contains(gaps[0], child.Run.ID) {
					t.Fatalf("old proof hid unassigned candidate identity: %v", gaps)
				}
				if s.Result.Status == "success" || !strings.Contains(s.Result.TerminalReason, "legacy remaining stage/"+ref.ItemID) {
					t.Fatalf("identity gap did not block root result: %+v", s.Result)
				}
				if s.Plan.Tasks[1].Continues[0] != ref || len(s.Plan.Tasks[0].Remaining) != 1 {
					t.Fatal("projection changed existing references")
				}
			})
		}
	}
}
