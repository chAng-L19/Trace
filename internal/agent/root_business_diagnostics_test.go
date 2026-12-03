package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRootBusinessDeclaredChildGoalDoesNotFollowSchedulingCompletion(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, test := range []struct {
			name, predicate, requirement, want string
		}{
			{"predicate-missing", "unobserved-child-proof", "", "incomplete"},
			{"requirement-failed", "", "unobserved-child-proof", "incomplete"},
			{"predicate-passed-requirement-failed", "child-observed", "unobserved-child-proof", "incomplete"},
			{"predicate-passed", "child-observed", "", "success"},
			{"requirement-passed", "", "child-observed", "success"},
			{"undeclared-goal", "", "", "success"},
		} {
			t.Run(backend+"/"+test.name, func(t *testing.T) {
				store, _ := u7Store(t, backend)
				childArguments := `{"command":"printf child-observed"}`
				rootArguments := `{"command":"printf root-observed"}`
				childFinal := 2
				if test.requirement != "" {
					childFinal++
				}
				var calls atomic.Int32
				var childEvidence, rootEvidence string
				provider := settlementProviderFunc(func(_ context.Context, request ModelRequest) (ModelResponse, error) {
					n := int(calls.Add(1))
					if n == 1 {
						return ModelResponse{ToolCalls: []ToolCall{{ID: "child-probe", Name: "exec", Arguments: childArguments}}}, nil
					}
					if n == childFinal+1 {
						return ModelResponse{ToolCalls: []ToolCall{{ID: "root-probe", Name: "exec", Arguments: rootArguments}}}, nil
					}
					if n == 2 || n == childFinal+2 {
						var output ToolResult
						if err := json.Unmarshal([]byte(lastConversationMessage(request).Content), &output); err != nil {
							return ModelResponse{}, err
						}
						if output.EvidenceID == "" {
							return ModelResponse{}, fmt.Errorf("probe returned no evidence ID")
						}
						if n == 2 {
							childEvidence = output.EvidenceID
							if test.requirement != "" {
								arguments, err := json.Marshal(map[string]any{"requirement_id": "child-goal", "evidence_ids": []string{childEvidence}})
								return ModelResponse{ToolCalls: []ToolCall{{ID: "child-check", Name: "evidence_check", Arguments: string(arguments)}}}, err
							}
						} else {
							rootEvidence = output.EvidenceID
						}
					}
					if n == childFinal || n == childFinal+2 {
						id, value := childEvidence, "child-observed"
						if n == childFinal+2 {
							id, value = rootEvidence, "root-observed"
						}
						claim := Result{Status: "success", Summary: value, EvidenceIDs: []string{id}, Answers: []Answer{{Value: value, EvidenceIDs: []string{id}}}}
						raw, err := json.Marshal(map[string]Result{"trace_result": claim})
						return ModelResponse{Content: string(raw)}, err
					}
					return ModelResponse{}, fmt.Errorf("unexpected model turn %d purpose=%q", n, request.Purpose)
				})
				a, err := New(store, provider, "")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { a.StopWorkers(context.Background()); a.CloseMCP() })
				parent, err := a.CreateConfigured("Complete the child goal and summarize independent root observations.", RunConfiguration{ReportPolicy: "on_request"})
				if err != nil {
					t.Fatal(err)
				}
				task := PlanTask{ID: "child", Goal: "Observe the declared child proof", SuccessContains: test.predicate}
				if test.requirement != "" {
					task.Requirements = []VerificationRequirement{{ID: "child-goal", Description: "Observe the declared child proof", Category: "goal", ToolID: "exec", ArgumentsHash: promptHash(childArguments), Predicate: EvidencePredicate{Kind: "contains", Value: test.requirement}}}
				}
				if _, err := a.SetPlan(parent.Run.ID, []PlanTask{task}); err != nil {
					t.Fatal(err)
				}
				worker, err := a.DispatchTask(context.Background(), parent.Run.ID, task.ID)
				if err != nil {
					t.Fatal(err)
				}
				parent, err = waitAllTestWorkers(a, context.Background(), parent.Run.ID, 10)
				if err != nil {
					t.Fatal(err)
				}
				child, err := store.Load(worker.RunID)
				if err != nil || child.Run.Status != StatusCompleted || len(child.Actions) != childFinal-1 || child.Actions[0].Status != "completed" || child.Actions[0].Name != "exec" || toolCleanupError(child) != nil || child.WorkerSettlement == nil || child.WorkerSettlement.CleanupStatus != "completed" || calls.Load() != int32(childFinal) {
					t.Fatalf("child execution or cleanup did not complete naturally: run=%+v actions=%+v err=%v", child.Run, child.Actions, err)
				}
				for _, action := range child.Actions {
					if action.Status != "completed" || action.Result == nil || action.Result.OutcomeUncertain || action.Result.ExitCode != 0 {
						t.Fatalf("child retained an unresolved execution receipt: %+v", action)
					}
				}
				wantChild, wantTask := "success", "verified"
				if test.want == "incomplete" {
					wantChild, wantTask = "incomplete", "completed"
				} else if test.predicate == "" && test.requirement == "" {
					wantTask = "completed"
				}
				if child.Result.Status != wantChild || parent.Plan.Tasks[0].Status != wantTask || !taskDone(parent.Plan.Tasks[0]) || parent.Workers[0].Status != "completed" || parent.Workers[0].CleanupStatus != "completed" {
					t.Fatalf("business verdict changed scheduling completion: task=%+v worker=%+v result=%+v", parent.Plan.Tasks[0], parent.Workers[0], child.Result)
				}
				if test.requirement != "" {
					check := latestCheck(&child, "child-goal")
					wantCheck := "pass"
					if test.requirement != "child-observed" {
						wantCheck = "fail"
					}
					if check == nil || check.Status != wantCheck {
						t.Fatalf("fixture lacks its actual requirement verdict: %+v", check)
					}
				}
				plan := parent.Plan
				plan.Tasks = append(append([]PlanTask(nil), plan.Tasks...), PlanTask{ID: "dependent", Status: "pending", Dependencies: []string{task.ID}})
				refreshFrontier(&plan)
				if !hasString(plan.Frontier, "dependent") {
					t.Fatal("completed child stopped dependency advancement")
				}
				finished, err := a.Run(context.Background(), parent.Run.ID)
				if err != nil || finished.Run.Status != StatusCompleted || finished.Run.PauseReason != "" || finished.Result.Status != test.want || calls.Load() != int32(childFinal+2) || a.HasActiveWorkers() {
					t.Fatalf("root business aggregation added a turn or accepted an unmet child goal: run=%+v result=%+v calls=%d err=%v", finished.Run, finished.Result, calls.Load(), err)
				}
				if output, valid := verifiedOutput(&finished, rootEvidence); !valid || !strings.Contains(output, "root-observed") {
					t.Fatal("root claim lacks its independent genuine execution evidence")
				}
				claim := traceResultClaim(reportBusinessMessage(t, &finished).Content)
				if claim == nil || claim.Status != "success" || !hasString(claim.EvidenceIDs, rootEvidence) {
					t.Fatal("fixture did not claim root success using the independent observation")
				}
				loaded, err := store.Load(parent.Run.ID)
				if err != nil || loaded.Run.Status != StatusCompleted || loaded.Result.Status != test.want || valueHash(loaded.Plan.Tasks) != valueHash(parent.Plan.Tasks) || valueHash(loaded.Workers) != valueHash(parent.Workers) {
					t.Fatalf("reload changed business diagnostics or scheduling settlement: %+v %v", loaded.Result, err)
				}
				childAfter, err := store.Load(worker.RunID)
				if err != nil || valueHash(childAfter.Actions) != valueHash(child.Actions) || valueHash(childAfter.Requests) != valueHash(child.Requests) || valueHash(childAfter.WorkerSettlement) != valueHash(child.WorkerSettlement) {
					t.Fatalf("root diagnostics replayed or reopened the completed child: %+v %v", childAfter.Run, err)
				}
				if test.want == "incomplete" && !strings.Contains(loaded.Result.TerminalReason, task.ID) {
					t.Fatal("root diagnostic lost the unsatisfied child task identity")
				}
			})
		}
	}
}

func TestRootBusinessSupersededChainKeepsDeclaredGoal(t *testing.T) {
	for _, test := range []struct {
		name, status, change, want string
	}{
		{"completed-unverified", "completed", "", "incomplete"},
		{"verified-replacement", "verified", "", "success"},
		{"weakened-replacement", "verified", "weakened", "incomplete"},
		{"missing-replacement", "verified", "missing", "incomplete"},
		{"replacement-cycle", "verified", "cycle", "incomplete"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := Snapshot{Run: Run{ID: "root-replacement", Status: StatusCompleted}}
			resultValidationSource(t, &s, "root-proof", "read", "builtin", "independent-root-proof")
			resultValidationSource(t, &s, "task-proof", "read", "builtin", "declared-task-proof")
			original := PlanTask{ID: "original", Goal: "Preserve the declared task goal", SuccessContains: "declared-task-proof", Status: "superseded", ReplacementTaskID: "middle"}
			middle := original
			middle.ID, middle.ReplacementTaskID = "middle", "replacement"
			replacement := original
			replacement.ID, replacement.Status, replacement.ReplacementTaskID = "replacement", test.status, ""
			replacement.EvidenceRunID, replacement.EvidenceIDs = s.Run.ID, []string{"task-proof"}
			s.Plan.Tasks = []PlanTask{original, middle, replacement}
			switch test.change {
			case "weakened":
				s.Plan.Tasks[2].SuccessContains = ""
			case "missing":
				s.Plan.Tasks = s.Plan.Tasks[:2]
			case "cycle":
				s.Plan.Tasks[1].ReplacementTaskID = original.ID
			}
			resultValidationClaim(t, &s, Result{Status: "success", EvidenceIDs: []string{"root-proof"}})
			if s.Run.Status != StatusCompleted || s.Result.Status != test.want || taskDone(s.Plan.Tasks[0]) || taskSatisfiedForRoot(&s, s.Plan.Tasks[0]) != (test.want == "success") {
				t.Fatalf("replacement chain changed lifecycle or waived the declared goal: plan=%+v result=%+v", s.Plan, s.Result)
			}
		})
	}
}
