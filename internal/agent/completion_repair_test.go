package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestCompletionReferenceRepairPiStopsWithIncompleteResult(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "report.md")
			if err := os.WriteFile(path, []byte("saved report"), 0600); err != nil {
				t.Fatal(err)
			}
			calls := 0
			provider := settlementProviderFunc(func(_ context.Context, request ModelRequest) (ModelResponse, error) {
				calls++
				if calls == 1 {
					return ModelResponse{ToolCalls: []ToolCall{{ID: "proof", Name: "exec", Arguments: `{"command":"printf already-observed-proof"}`}}}, nil
				}
				if calls == 2 {
					args, err := json.Marshal(ArtifactRegistration{Path: path, Purpose: "saved report"})
					if err != nil {
						return ModelResponse{}, err
					}
					return ModelResponse{ToolCalls: []ToolCall{{ID: "registration", Name: "artifact_register", Arguments: string(args)}}}, nil
				}
				if calls > 3 {
					return ModelResponse{}, fmt.Errorf("invalid references requested an extra model turn")
				}
				ids := map[string]string{}
				for _, message := range request.Messages {
					if message.Role == "tool" {
						var result ToolResult
						if err := json.Unmarshal([]byte(message.Content), &result); err != nil {
							return ModelResponse{}, err
						}
						ids[message.ToolCallID] = result.EvidenceID
					}
				}
				claim := Result{Status: "success", EvidenceIDs: []string{ids["proof"], ids["registration"]}, Answers: []Answer{{Value: "already-observed-proof", EvidenceIDs: []string{ids["proof"]}}}}
				body, err := json.Marshal(map[string]Result{"trace_result": claim})
				if err != nil {
					return ModelResponse{}, err
				}
				return ModelResponse{Content: fixtureReport(string(body))}, nil
			})
			a, store := newTestAgent(t, provider)
			if backend == "sqlite" {
				if err := MigrateStoreToSQLite(store.root); err != nil {
					t.Fatal(err)
				}
				var err error
				store, err = NewStore(store.root)
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				a, err = New(store, provider, "")
				if err != nil {
					t.Fatal(err)
				}
			}
			a.SetRequireVerifiedCompletion(true)
			s, err := a.Run(context.Background(), createTestRun(t, a))
			if err != nil || s.Run.Status != StatusCompleted || s.Result.Status != "incomplete" || calls != 3 || len(s.Actions) != 2 {
				t.Fatalf("invalid references retried execution or became success: calls=%d run=%+v result=%+v err=%v", calls, s.Run, s.Result, err)
			}
			if s.Actions[0].Name != "exec" || s.Actions[1].Name != "artifact_register" || len(s.Result.Answers) != 1 || !s.Result.Answers[0].Verified {
				t.Fatal("completion discarded the supported answer or original observations")
			}
			resultValidationIssue(t, &s, "evidence_not_observation", "evidence_ids", s.Actions[1].Result.EvidenceID, -1, true)
		})
	}
}

func referenceRepairFixture(t *testing.T) (Snapshot, Result) {
	t.Helper()
	s := Snapshot{Run: Run{ID: "reference-repair", RequireVerifiedCompletion: true}}
	resultValidationSource(t, &s, "proof", "exec", "exec", "flag{already-verified}")
	resultValidationSource(t, &s, "registration", "artifact_register", "builtin", "registered")
	claim := Result{Status: "success", EvidenceIDs: []string{"proof", "registration"}, Answers: []Answer{{Value: "flag{already-verified}", EvidenceIDs: []string{"proof"}}}}
	resultValidationClaim(t, &s, claim)
	return s, claim
}

func TestCompletionReferenceRepairDoesNotReplayOrRequestCorrection(t *testing.T) {
	s, claim := referenceRepairFixture(t)
	before := s
	if continueForEvidence(&s) || s.Run.Status != StatusCompleted || s.Run.PauseReason != "" || s.Result.Status != "incomplete" || !s.Result.Answers[0].Verified {
		t.Fatalf("bad reference did not retain the honest partial result: %+v", s.Result)
	}
	if !reflect.DeepEqual(s.Messages, before.Messages) || !reflect.DeepEqual(s.Events, before.Events) || !reflect.DeepEqual(s.Actions, before.Actions) || !reflect.DeepEqual(s.Requests, before.Requests) || !reflect.DeepEqual(s.Responses, before.Responses) {
		t.Fatal("reference diagnostics triggered an automatic correction")
	}
	claim.EvidenceIDs = []string{"proof"}
	resultValidationClaim(t, &s, claim)
	if continueForEvidence(&s) || s.Result.Status != "success" || !reflect.DeepEqual(s.Actions, before.Actions) || !reflect.DeepEqual(s.Requests, before.Requests) {
		t.Fatalf("an explicit correction could not reuse existing observations: %+v", s.Result)
	}
}

func TestCompletionAcceptanceGapsDoNotRequestCorrection(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(*Snapshot, *Result)
	}{
		{"required-check", func(s *Snapshot, _ *Result) {
			s.Requirements = []VerificationRequirement{{ID: "required", Description: "another required observation", Category: "goal", Predicate: EvidencePredicate{Kind: "equals", Value: "required-output"}}}
		}},
		{"missing-answer-source", func(_ *Snapshot, r *Result) { r.Answers[0].EvidenceIDs = []string{"missing-source"} }},
		{"uncertain-source", func(s *Snapshot, _ *Result) { s.Actions[0].Status = "uncertain" }},
		{"missing-predicate", func(s *Snapshot, _ *Result) { s.Run.SuccessContains = "not-observed" }},
		{"root-contract", func(s *Snapshot, _ *Result) {
			s.RootContract = &RootContract{Version: 1, RequirementIDs: []string{"missing"}}
		}},
		{"work-progress", func(s *Snapshot, _ *Result) {
			s.Plan.WorkProgress = []WorkProgress{{WorkReference: WorkReference{TaskID: "task", ItemID: "item"}, Status: "invalid", Reason: "required coverage unavailable"}}
		}},
		{"explicit-budget", func(s *Snapshot, _ *Result) { s.Run.Budget.MaxModelRequests = len(s.Requests) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, claim := referenceRepairFixture(t)
			if test.name != "explicit-budget" {
				claim.EvidenceIDs = []string{"proof"}
			}
			test.edit(&s, &claim)
			resultValidationClaim(t, &s, claim)
			messages, events, requests := len(s.Messages), len(s.Events), len(s.Requests)
			if continueForEvidence(&s) || s.Run.Status != StatusCompleted || s.Run.PauseReason != "" || s.Result.Status != "incomplete" || len(s.Messages) != messages || len(s.Events) != events || len(s.Requests) != requests {
				t.Fatalf("acceptance gap scheduled correction or changed outcome: run=%+v result=%+v", s.Run, s.Result)
			}
		})
	}
}

func TestCompletionReferenceRepairPersistsIncompleteResult(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			var store *Store
			if backend == "sqlite" {
				store = sqliteTestStore(t)
			} else {
				var err error
				store, err = NewStore(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { store.Close() })
			}
			created, err := store.Create("repair", "prompt", "hash")
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.Update(created.Run.ID, func(s *Snapshot) error {
				resultValidationSource(t, s, "proof", "exec", "exec", "observed")
				resultValidationSource(t, s, "registration", "artifact_register", "builtin", "registered")
				resultValidationClaim(t, s, Result{Status: "success", EvidenceIDs: []string{"proof", "registration"}, Answers: []Answer{{Value: "observed", EvidenceIDs: []string{"proof"}}}})
				if continueForEvidence(s) {
					t.Fatal("invalid reference did not end the turn")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			reopened, err := NewStore(store.root)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			s, err := reopened.Load(created.Run.ID)
			if err != nil || s.Run.Status != StatusCompleted || s.Run.PauseReason != "" || s.Result.Status != "incomplete" || len(s.Result.Answers) != 1 || !s.Result.Answers[0].Verified {
				t.Fatalf("reload changed the partial outcome: %+v %v", s.Result, err)
			}
			messages, events := len(s.Messages), len(s.Events)
			if continueForEvidence(&s) || len(s.Messages) != messages || len(s.Events) != events {
				t.Fatal("reload restarted an acceptance correction")
			}
			s.Run.Status = StatusCancelled
			refreshResult(&s)
			if s.Result.Status != "cancelled" {
				t.Fatal("partial result overrode cancellation")
			}
		})
	}
}
