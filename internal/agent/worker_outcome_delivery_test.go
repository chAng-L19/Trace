package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestWorkerOutcomeDeliveryReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, reply, wantWorker string
		strict                  bool
	}{
		{"no claim", "Saved a draft.", "completed", false},
		{"partial", `{"trace_result":{"status":"incomplete","summary":"One section remains."}}`, "completed", false},
		{"strict incomplete", "Saved a draft.", "completed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, store, id, w := settlementFixture(t)
			err := settlementOperation(t, a, store, id, w, func(s *Snapshot) {
				s.Run.Status, s.Run.RequireVerifiedCompletion = StatusCompleted, tc.strict
				s.Messages = append(s.Messages, Message{Role: "assistant", Content: tc.reply})
			})
			if err != nil {
				t.Fatal(err)
			}
			parent, err := store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			if len(parent.ChildReports) != 1 {
				t.Fatalf("want one fixed child receipt, got %d", len(parent.ChildReports))
			}
			r := parent.ChildReports[0]
			if r.RunStatus != StatusCompleted || r.ResultStatus != "incomplete" || r.CleanupStatus != "completed" {
				t.Fatalf("unexpected receipt: run=%s result=%s cleanup=%s", r.RunStatus, r.ResultStatus, r.CleanupStatus)
			}
			for _, e := range parent.Events {
				if e.Type != "worker_finished" {
					continue
				}
				d, ok := e.Data.(map[string]any)
				if !ok || d["status"] != tc.wantWorker || d["run_status"] != string(r.RunStatus) || d["result_status"] != r.ResultStatus || d["cleanup_status"] != r.CleanupStatus {
					t.Fatalf("settlement event disagrees with fixed receipt: %v", e.Data)
				}
				return
			}
			t.Fatal("missing worker_finished event")
		})
	}
}

func TestWorkerOutcomeAuditBoundary(t *testing.T) {
	for _, name := range []string{"partial", "strict", "requirement", "predicate", "invalid reference"} {
		t.Run(name, func(t *testing.T) {
			s := Snapshot{
				Run:           Run{ID: "draft", ParentRunID: "parent", ParentTaskID: "review"},
				WorkerContext: &WorkerContext{RunID: "draft", ParentRunID: "parent", TaskID: "review"},
			}
			switch name {
			case "strict":
				s.Run.RequireVerifiedCompletion = true
			case "requirement":
				s.Requirements = []VerificationRequirement{{ID: "review", Description: "Document approval", Category: "goal", ToolID: "read", Predicate: EvidencePredicate{Kind: "contains", Value: "approved"}}}
			case "predicate":
				s.Run.SuccessContains = "approved"
			}
			resultValidationSource(t, &s, "section", "read", "builtin", "One section was reviewed.")
			claim := Result{Status: "incomplete", Summary: "One section was reviewed; another remains."}
			if name == "invalid reference" {
				claim.EvidenceIDs = []string{"missing-source"}
			}
			resultValidationClaim(t, &s, claim)
			messages, events := len(s.Messages), len(s.Events)
			if continueForEvidence(&s) || s.Run.Status != StatusCompleted || s.Run.PauseReason != "" || s.Result.Status != "incomplete" || len(s.Messages) != messages || len(s.Events) != events {
				t.Fatalf("partial outcome requested correction, paused or became success: run=%+v result=%+v", s.Run, s.Result)
			}
		})
	}
}

func TestWorkerOutcomeMissingClaimReturnsIncomplete(t *testing.T) {
	for _, reply := range []string{"One section is ready; another remains.", `{"trace_result":null}`, `{"trace_result":{"status":`} {
		t.Run(reply, func(t *testing.T) {
			s := Snapshot{Run: Run{ID: "draft", ParentRunID: "parent", ParentTaskID: "review", Status: StatusCompleted, RequireVerifiedCompletion: true}, WorkerContext: &WorkerContext{RunID: "draft", ParentRunID: "parent", TaskID: "review"}}
			resultValidationSource(t, &s, "section", "read", "builtin", "One section was reviewed.")
			s.Messages = append(s.Messages, Message{Role: "assistant", Content: reply})
			messages, events, actions := len(s.Messages), len(s.Events), len(s.Actions)
			if continueForEvidence(&s) || s.Run.Status != StatusCompleted || s.Run.PauseReason != "" || s.Result.Status != "incomplete" || len(s.Messages) != messages || len(s.Events) != events || len(s.Actions) != actions {
				t.Fatalf("missing or malformed outcome started a handoff: %+v", s.Result)
			}
			resultValidationClaim(t, &s, Result{Status: "incomplete", Summary: "One section is ready; another remains."})
			if continueForEvidence(&s) || s.Result.Status != "incomplete" || s.Run.Status != StatusCompleted || len(s.Actions) != actions {
				t.Fatal("an explicit partial handoff repeated work or became success")
			}
		})
	}
}

func TestWorkerOutcomePiStopsWithoutForcedHandoff(t *testing.T) {
	for _, reply := range []string{"The first section was reviewed; the remaining sections need follow-up.", `{"trace_result":{"status":"incomplete","summary":"The first section was reviewed; the remaining sections need follow-up."}}`} {
		t.Run(reply, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "section.txt")
			if err := os.WriteFile(path, []byte("Reviewed section"), 0600); err != nil {
				t.Fatal(err)
			}
			calls := 0
			p := settlementProviderFunc(func(_ context.Context, _ ModelRequest) (ModelResponse, error) {
				calls++
				switch calls {
				case 1:
					args, err := json.Marshal(map[string]any{"path": path})
					if err != nil {
						return ModelResponse{}, err
					}
					return ModelResponse{ToolCalls: []ToolCall{{ID: "read-section", Name: "read", Arguments: string(args)}}}, nil
				case 2:
					return ModelResponse{Content: fixtureReport(reply)}, nil
				default:
					return ModelResponse{}, fmt.Errorf("unexpected extra outcome model call %d", calls)
				}
			})
			a, store := newTestAgent(t, p)
			a.SetRequireVerifiedCompletion(true)
			parent := createTestRun(t, a)
			if _, err := a.SetPlan(parent, []PlanTask{{ID: "review", Goal: "Review the document"}}); err != nil {
				t.Fatal(err)
			}
			w, err := a.DispatchTask(context.Background(), parent, "review")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = waitAllTestWorkers(a, context.Background(), parent, 5); err != nil {
				t.Fatal(err)
			}
			child, err := store.Load(w.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if calls != 2 || len(child.Requests) != 2 || child.Run.Status != StatusCompleted || child.Run.PauseReason != "" || child.Result.Status != "incomplete" || len(child.Actions) != 1 || child.Actions[0].Name != "read" || len(pendingToolCalls(&child)) != 0 {
				t.Fatalf("missing outcome forced more work or lost partial observations: calls=%d run=%+v result=%+v", calls, child.Run, child.Result)
			}
		})
	}
}

func TestWorkerOutcomeOrdinaryChatQuoteKeepsTools(t *testing.T) {
	a, store := newTestAgent(t, MockProvider{})
	id := createTestRun(t, a)
	if _, err := store.Update(id, func(s *Snapshot) error {
		s.Messages = append(s.Messages, Message{Role: "user", Content: "Runtime completion audit: delegated execution needs a trace_result handoff using existing observations"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r, err := a.preparePiRequest(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if r.Purpose == "outcome_delivery" || len(r.Tools) == 0 {
		t.Fatal("quoted audit disabled ordinary chat tools")
	}
}
