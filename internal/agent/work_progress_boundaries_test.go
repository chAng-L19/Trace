package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDynamicWorkCachesBoundSourcesBeforeLoading(t *testing.T) {
	var items []RemainingWork
	for _, id := range []string{"one", "two", "three"} {
		items = append(items, RemainingWork{ID: id, Goal: "same goal", NextAction: "inspect"})
	}
	original := PlanTask{ID: "stage", Status: "completed", Remaining: items}
	first := PlanTask{ID: "first", Goal: "same goal", Status: "verified", SuccessContains: "observed marker", EvidenceIDs: []string{"proof-a"}, ChildRunID: "a"}
	second := PlanTask{ID: "second", Goal: "same goal", Status: "verified", SuccessContains: "observed marker", EvidenceIDs: []string{"proof-b"}, ChildRunID: "b"}
	for _, item := range items {
		first.Continues = append(first.Continues, WorkReference{TaskID: original.ID, ItemID: item.ID})
		second.Continues = append(second.Continues, WorkReference{TaskID: original.ID, ItemID: item.ID})
	}
	parent := Snapshot{Run: Run{ID: "root"}, Plan: PlanState{Tasks: []PlanTask{original, first, second}}}
	a := Snapshot{Run: Run{ID: "a"}}
	b := Snapshot{Run: Run{ID: "b"}}
	resultValidationSource(t, &a, "proof-a", "exec", "exec", "observed marker")
	resultValidationSource(t, &b, "proof-b", "exec", "exec", "observed marker")
	bindWorkSource(&parent, 1, &a)
	bindWorkSource(&parent, 2, &b)
	a.WorkerContext.WorkerID = "foreign"
	b.WorkerContext.WorkerID = "foreign"
	reads := map[string]int{}
	refresh := func() {
		refreshWorkProgress(&parent, func(id string) *Snapshot {
			if id == "" || id == parent.Run.ID {
				return &parent
			}
			reads[id]++
			if id == "a" {
				return &a
			}
			if id == "b" {
				return &b
			}
			return nil
		})
	}
	refresh()
	if len(workProgressGaps(&parent)) != 3 || reads["a"] != 1 || reads["b"] != 1 {
		t.Fatalf("interleaved invalid sources were reloaded or accepted: reads=%v progress=%+v", reads, parent.Plan.WorkProgress)
	}
	b.WorkerContext.WorkerID = parent.Workers[1].ID
	reads = map[string]int{}
	refresh()
	if gaps := workProgressGaps(&parent); len(gaps) != 0 || reads["a"] != 1 || reads["b"] != 1 {
		t.Fatalf("cached binding failed valid B after invalid A: reads=%v gaps=%v", reads, gaps)
	}
}

func TestBranchRemainingRequiresItsOwnVerifiedContinuation(t *testing.T) {
	a, store := newTestAgent(t, successProvider{})
	id := createTestRun(t, a)
	original, err := store.Update(id, func(s *Snapshot) error {
		s.Messages = append(s.Messages, Message{Role: "assistant", Content: "Choose this branch point"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	branch, err := a.Branch(id, original.Messages[len(original.Messages)-1].ID)
	if err != nil {
		t.Fatal(err)
	}
	branch, err = store.Update(branch.Run.ID, func(s *Snapshot) error {
		resultValidationSource(t, s, "branch-proof", "exec", "exec", "branch proof")
		resultValidationClaim(t, s, Result{Status: "success", EvidenceIDs: []string{"branch-proof"}, Remaining: []RemainingWork{{ID: "open", Goal: "verify outstanding goal", NextAction: "inspect goal"}}})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if branch.Run.ParentRunID != id || branch.Run.ParentTaskID != "" || branch.Result.Status == "success" || len(branch.Result.Remaining) != 1 {
		t.Fatalf("ordinary branch lost its remaining gate: %+v", branch.Result)
	}
	source, err := continuationSourceTask(&branch, WorkReference{TaskID: rootWorkTaskID, ItemID: "open"})
	if err != nil || source.EvidenceRunID != branch.Run.ID {
		t.Fatalf("branch cannot own its continuation: %+v %v", source, err)
	}
	if err := validateRootWorkLinks(&branch, []PlanTask{{ID: "next", Goal: "verify outstanding goal", SuccessContains: "verified goal", Continues: []WorkReference{{TaskID: rootWorkTaskID, ItemID: "open"}}}}); err != nil {
		t.Fatal(err)
	}
}

func TestRemainingContinuationNeedsObservedAcceptance(t *testing.T) {
	for _, predicate := range []string{"absent", "unmatched", "matched"} {
		t.Run(predicate, func(t *testing.T) {
			s := Snapshot{Run: Run{ID: "root"}}
			resultValidationSource(t, &s, "proof", "exec", "exec", "actual marker")
			resultValidationClaim(t, &s, Result{Status: "success", EvidenceIDs: []string{"proof"}, Remaining: []RemainingWork{{ID: "open", Goal: "finish required work", NextAction: "inspect result"}}})
			task := PlanTask{ID: "chat-completed", Goal: "finish required work", Status: "completed", EvidenceRunID: s.Run.ID, Continues: []WorkReference{{TaskID: rootWorkTaskID, ItemID: "open"}}}
			if predicate == "unmatched" {
				task.SuccessContains = "not observed"
				task.Status = "verified"
			}
			if predicate == "matched" {
				task.SuccessContains = "actual marker"
				task.Status = "verified"
				task.EvidenceIDs = []string{"proof"}
			}
			s.Plan.Tasks = []PlanTask{task}
			refreshWorkProgress(&s, func(string) *Snapshot { return &s })
			refreshResult(&s)
			verified := workProgressStatus(s.Plan, WorkReference{TaskID: rootWorkTaskID, ItemID: "open"}) == "verified"
			if verified != (predicate == "matched") || (s.Result.Status == "success") != (predicate == "matched") {
				t.Fatalf("lifecycle completion consumed unproved work: progress=%+v result=%+v", s.Plan.WorkProgress, s.Result)
			}
		})
	}
}

func TestRetiredContinuationAllowsExplicitNewAttempt(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			for _, status := range []string{"blocked", "abandoned"} {
				t.Run(status, func(t *testing.T) {
					a, store := treeCapacityAgent(t, backend, successProvider{})
					defer a.CloseMCP()
					id := createTestRun(t, a)
					if _, err := store.Update(id, func(s *Snapshot) error {
						resultValidationSource(t, s, "root-proof", "exec", "exec", "original observed result")
						resultValidationClaim(t, s, Result{Status: "success", EvidenceIDs: []string{"root-proof"}, Remaining: []RemainingWork{{ID: "open", Goal: "finish required work", NextAction: "inspect remaining"}}})
						s.Run.Status = StatusCreated
						return nil
					}); err != nil {
						t.Fatal(err)
					}
					ref := WorkReference{TaskID: rootWorkTaskID, ItemID: "open"}
					first := PlanTask{ID: "method-a", Goal: "finish required work", Stage: true, SuccessContains: "verified remainder", Continues: []WorkReference{ref}}
					if _, err := a.SetPlan(id, []PlanTask{first}); err != nil {
						t.Fatal(err)
					}
					if _, err := a.ClaimTask(id, first.ID, "manual", 30); err != nil {
						t.Fatal(err)
					}
					if _, err := a.CompleteTask(id, first.ID, "manual", "failed", nil); err != nil {
						t.Fatal(err)
					}
					if _, err := a.DisposeTask(id, first.ID, status, "method does not apply", ""); err != nil {
						t.Fatal(err)
					}
					if _, err := a.QueueMessage(id, "follow_up", "Use a new method when explicitly planned"); err != nil {
						t.Fatal(err)
					}
					before, err := store.Load(id)
					if err != nil {
						t.Fatal(err)
					}
					if before.Plan.Tasks[0].Status != status || len(before.Workers) != 0 || before.Result.Status == "success" {
						t.Fatal("input replayed the old method or completed its goal")
					}
					next := first
					next.ID = "method-b"
					after, err := a.UpdatePlan(id, []PlanTask{next}, "append")
					if err != nil {
						t.Fatal(err)
					}
					if after.Plan.Tasks[0].Status != status || after.Plan.Tasks[1].Status != "pending" {
						t.Fatalf("new attempt altered retired method: %+v", after.Plan.Tasks)
					}
					if _, err := a.ClaimTask(id, first.ID, "manual", 30); err == nil {
						t.Fatal("old retired attempt replayed")
					}
					if _, err := a.ClaimTask(id, next.ID, "manual", 30); err != nil {
						t.Fatal("explicit new method blocked:", err)
					}
				})
			}
		})
	}
}

func TestChildRemainingIdentityCollisionSurvivesSettlementAndReopen(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, kind := range []string{"conflict", "same", "distinct"} {
			t.Run(backend+"/"+kind, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "observation.txt")
				if err := os.WriteFile(path, []byte("A_observed_success"), 0600); err != nil {
					t.Fatal(err)
				}
				nextPath := filepath.Join(filepath.Dir(path), "remaining.txt")
				if err := os.WriteFile(nextPath, []byte("B_observed_success"), 0600); err != nil {
					t.Fatal(err)
				}
				item := WorkItem{ID: "A", Goal: "verify A", Identity: EvidencePredicate{Kind: "contains", Value: "A_observed_success"}, Requirement: VerificationRequirement{ID: "proof-A", Description: "observe A", Category: "goal", ToolID: "read", Predicate: EvidencePredicate{Kind: "contains", Value: "A_observed_success"}}}
				provider := settlementProviderFunc(func(_ context.Context, request ModelRequest) (ModelResponse, error) {
					if request.Purpose == "report_delivery" {
						return u7TranslationResponse(request)
					}
					resolving := false
					for _, message := range request.Messages {
						resolving = resolving || strings.Contains(message.Content, `"task_id":"resolve"`)
					}
					target, requirement := path, "proof-A"
					if resolving {
						target, requirement = nextPath, "proof-B"
					}
					last := lastConversationMessage(request)
					evidence := ""
					for _, message := range request.Messages {
						if message.Role == "tool" && message.ToolCallID == "probe" {
							var result ToolResult
							if json.Unmarshal([]byte(message.Content), &result) == nil {
								evidence = result.EvidenceID
							}
						}
					}
					if last.Role != "tool" {
						args, _ := json.Marshal(map[string]string{"path": target})
						return ModelResponse{ToolCalls: []ToolCall{{ID: "probe", Name: "read", Arguments: string(args)}}}, nil
					}
					if last.ToolCallID == "probe" {
						args, _ := json.Marshal(map[string]any{"requirement_id": requirement, "evidence_ids": []string{evidence}})
						return ModelResponse{ToolCalls: []ToolCall{{ID: "check", Name: "evidence_check", Arguments: string(args)}}}, nil
					}
					remaining := RemainingWork{ID: "A", Goal: "verify B", NextAction: "inspect B"}
					if kind == "same" {
						remaining.Goal = item.Goal
					}
					if kind == "distinct" {
						remaining.ID = "B"
					}
					claim := Result{Status: "success", Summary: "A verified; retain remaining work", EvidenceIDs: []string{evidence}, Remaining: []RemainingWork{remaining}}
					if resolving {
						claim.Summary = "B independently verified"
						claim.Remaining = nil
					}
					raw, _ := json.Marshal(map[string]Result{"trace_result": claim})
					return ModelResponse{Content: string(raw)}, nil
				})
				a, store := treeCapacityAgent(t, backend, provider)
				defer a.CloseMCP()
				id := createTestRun(t, a)
				task := PlanTask{ID: "stage", Goal: "verify A and report remaining work", Requirements: []VerificationRequirement{item.Requirement}, WorkItems: []WorkItem{item}, RequiredToolIDs: []string{"read", "evidence_check"}}
				if _, err := a.SetPlan(id, []PlanTask{task}); err != nil {
					t.Fatal(err)
				}
				workers, err := a.DispatchFrontier(context.Background(), id)
				if err != nil || len(workers) != 1 {
					t.Fatalf("dispatch: %+v %v", workers, err)
				}
				if _, err := waitAllTestWorkers(a, context.Background(), id, 15); err != nil {
					t.Fatal(err)
				}
				validate := func(s Snapshot) {
					t.Helper()
					collision, provedA := false, false
					for _, progress := range s.Plan.WorkProgress {
						collision = collision || progress.Status == "pending" && progress.ItemID == workers[0].RunID+"/A" && strings.Contains(progress.Reason, "verify A") && strings.Contains(progress.Reason, "verify B") && strings.Contains(progress.Reason, workers[0].RunID)
						provedA = provedA || progress.TaskID == "stage" && progress.ItemID == "A" && progress.Status == "verified"
					}
					if !provedA || collision != (kind == "conflict") {
						t.Fatalf("collision/proof projection: %+v", s.Plan.WorkProgress)
					}
					if kind == "distinct" && (len(s.Plan.Tasks[0].Remaining) != 1 || s.Plan.Tasks[0].Remaining[0].ID != "B") {
						t.Fatal("distinct child obligation disappeared")
					}
					if kind == "same" && len(s.Plan.Tasks[0].Remaining) != 0 {
						t.Fatal("same-goal duplicate manufactured extra work")
					}
					if kind != "same" && len(workProgressGaps(&s)) == 0 {
						t.Fatal("unproved child work did not block root")
					}
				}
				s, err := store.Load(id)
				if err != nil {
					t.Fatal(err)
				}
				validate(s)
				reopened, err := NewStore(store.root)
				if err != nil {
					t.Fatal(err)
				}
				defer reopened.Close()
				s, err = reopened.Load(id)
				if err != nil {
					t.Fatal(err)
				}
				validate(s)
				if kind == "conflict" {
					a.store = reopened
					next := PlanTask{ID: "resolve", Goal: "verify B", Dependencies: []string{"stage"}, Continues: []WorkReference{{TaskID: "stage", ItemID: workers[0].RunID + "/A"}}, Requirements: []VerificationRequirement{{ID: "proof-B", Description: "observe B independently", Category: "goal", ToolID: "read", Predicate: EvidencePredicate{Kind: "contains", Value: "B_observed_success"}}}, RequiredToolIDs: []string{"read", "evidence_check"}}
					if _, err := a.UpdatePlan(id, []PlanTask{next}, "append"); err != nil {
						t.Fatal("conflict has no explicit continuation:", err)
					}
					launched, err := a.DispatchFrontier(context.Background(), id)
					if err != nil || len(launched) != 1 || launched[0].TaskID != "resolve" {
						t.Fatalf("explicit continuation: %+v %v", launched, err)
					}
					settled, err := waitAllTestWorkers(a, context.Background(), id, 15)
					if err != nil {
						t.Fatal(err)
					}
					if gaps := workProgressGaps(&settled); len(gaps) != 0 {
						t.Fatalf("source-qualified obligation never resolved: %v %+v", gaps, settled.Plan)
					}
					original, err := reopened.Load(workers[0].RunID)
					if err != nil {
						t.Fatal(err)
					}
					if len(original.Result.Remaining) != 1 || original.Result.Remaining[0].ID != "A" || original.Result.Remaining[0].Goal != "verify B" || settled.Plan.Tasks[0].WorkItems[0].ID != "A" {
						t.Fatal("resolving conflict rewrote either original identity")
					}
				}
			})
		}
	}
}

func TestBranchRemainingSkipsInheritedDeclarations(t *testing.T) {
	s := Snapshot{Run: Run{ID: "branch", ParentRunID: "parent", ParentMessageID: "boundary"}, Messages: []Message{{ID: "boundary", Role: "assistant", Content: `{"trace_result":{"remaining":[{"id":"old","goal":"parent only","next_action":"parent step"}]}}`}, {ID: "new", Role: "assistant", Content: `{"trace_result":{"remaining":[{"id":"new","goal":"branch goal","next_action":"branch step"}]}}`}}}
	items, issues := collectRemainingDeclarations(&s)
	if len(issues) != 0 || len(items) != 1 || items[0].ID != "new" {
		t.Fatalf("branch inherited parent obligations as local claims: %+v %+v", items, issues)
	}
	s.Run.ParentMessageID = "missing"
	if _, issues := collectRemainingDeclarations(&s); len(issues) == 0 {
		t.Fatal("missing branch boundary silently accepted")
	}
}

func TestChildRemainingGeneratedIdentityCannotHideDeclaration(t *testing.T) {
	var expected string
	for _, reversed := range []bool{false, true} {
		task := PlanTask{ID: "stage", WorkItems: []WorkItem{{ID: "x", Goal: "verify A"}}}
		child := Snapshot{Run: Run{ID: "C", ParentTaskID: "stage"}, Result: Result{Remaining: []RemainingWork{{ID: "C/x", Goal: "verify D", NextAction: "inspect D"}, {ID: "x", Goal: "verify B", NextAction: "inspect B"}}}}
		if reversed {
			child.Result.Remaining[0], child.Result.Remaining[1] = child.Result.Remaining[1], child.Result.Remaining[0]
		}
		if !mergeRemainingWork(&task, &child) {
			t.Fatal("child obligations were not received")
		}
		goals := map[string]string{}
		for _, item := range task.Remaining {
			goals[item.ID] = item.Goal
		}
		if len(task.Remaining) != 2 || goals["C/x"] != "verify D" || goals["C/C/x"] != "verify B" {
			t.Fatalf("generated ID swallowed original declaration: %+v", task.Remaining)
		}
		digest := valueHash(goals)
		if expected != "" && digest != expected {
			t.Fatal("declaration order changed received identities")
		}
		expected = digest
		before := valueHash(task.Remaining)
		if mergeRemainingWork(&task, &child) || before != valueHash(task.Remaining) {
			t.Fatal("repeated source multiplied obligations")
		}
	}
}
