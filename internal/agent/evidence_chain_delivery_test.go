package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestU8OrdinaryCompletionPreservesExplicitReportSource(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, change := range []string{"unchanged", "evidence", "manual_chain"} {
			t.Run(backend+"/"+change, func(t *testing.T) {
				store, _ := u7Store(t, backend)
				path := filepath.Join(t.TempDir(), "observation.txt")
				if err := os.WriteFile(path, []byte("u8-delivery-proof"), 0600); err != nil {
					t.Fatal(err)
				}
				calls := 0
				a, err := New(store, settlementProviderFunc(func(_ context.Context, request ModelRequest) (ModelResponse, error) {
					calls++
					if calls == 1 {
						args, err := json.Marshal(map[string]string{"path": path})
						return ModelResponse{ToolCalls: []ToolCall{{ID: "read-proof", Name: "read", Arguments: string(args)}}}, err
					}
					if calls != 2 {
						t.Fatal("ordinary completion requested a translation round")
					}
					return ModelResponse{Content: "观察已保存。"}, nil
				}), "")
				if err != nil {
					t.Fatal(err)
				}
				a.SetSuccessContains("u8-delivery-proof")
				run, err := a.CreateConfigured("Read a local observation", RunConfiguration{role: "worker", ReportPolicy: "all"})
				if err != nil {
					t.Fatal(err)
				}
				ordinary, err := a.Run(context.Background(), run.Run.ID)
				if err != nil || calls != 2 || ordinary.Run.Status != StatusCompleted || ordinary.Run.PauseReason != "" || ordinary.Result.Status != "success" || ordinary.Result.CleanupStatus != "unknown" || reportDeliveryPending(&ordinary) || len(ordinary.Actions) != 1 || ordinary.Actions[0].CallID != "read-proof" || ordinary.Actions[0].Status != "completed" || len(pendingToolCalls(&ordinary)) != 0 || store.ReportFilesComplete(&ordinary) || len(pendingReportDocuments(&ordinary)) == 0 {
					t.Fatalf("ordinary completion forced delivery or lost diagnostics: run=%+v result=%+v calls=%d err=%v", ordinary.Run, ordinary.Result, calls, err)
				}
				issued, err := store.Update(run.Run.ID, func(s *Snapshot) error {
					if !continueForReport(s) {
						t.Fatal("explicit report did not retain the missing document")
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				messages, _, _, err := projectReportDeliveryContext(&issued)
				if err != nil {
					t.Fatal(err)
				}
				var documents []reportDeliveryDocument
				for _, message := range messages {
					if raw, ok := reportDeliveryPayload(message.Content); ok {
						if err := json.Unmarshal([]byte(raw), &documents); err != nil {
							t.Fatal(err)
						}
					}
				}
				if len(documents) != 1 || documents[0].Source.Kind != "final" || len(documents[0].Source.Chains) != 1 || documents[0].SourceDigest == "" {
					t.Fatalf("explicit projection omitted the frozen automatic chain: %+v", documents)
				}
				frozen := documents[0].SourceDigest
				candidates := reportCandidates(&issued)
				if len(candidates) != 1 || candidates[0].digest() != frozen {
					t.Fatal("archiving changed the explicitly requested source digest")
				}
				if change == "evidence" {
					if _, err := store.Update(run.Run.ID, func(s *Snapshot) error {
						s.Evidence[0].Content += " changed after projection"
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				} else if change == "manual_chain" {
					if _, err := store.CreateEvidenceChain(run.Run.ID, EvidenceChain{
						Name: "Operator source organization", Summary: "New manual source organization after the projection.",
						Steps: []EvidenceChainStep{{RunID: run.Run.ID, EvidenceID: ordinary.Evidence[0].ID}},
					}); err != nil {
						t.Fatal(err)
					}
				}
				after, err := store.Update(run.Run.ID, func(s *Snapshot) error {
					body := ReportText{SourceDigest: frozen, ZhCN: u7Text.ZhCN}
					raw, err := json.Marshal(map[string]ReportText{"trace_report": body})
					if err != nil {
						return err
					}
					s.Messages = append(s.Messages, Message{Role: "assistant", ReportOnly: true, Content: string(raw)})
					s.Run.Status = StatusCompleted
					continueForReport(s)
					return nil
				})
				if err != nil || calls != 2 || valueHash(after.Actions) != valueHash(ordinary.Actions) || len(after.Requests) != len(ordinary.Requests) || after.Result.CleanupStatus != "unknown" || store.ReportFilesComplete(&after) {
					t.Fatalf("explicit report replayed work or invented delivery/cleanup: %+v %v", after.Result, err)
				}
				candidates = reportCandidates(&after)
				if len(candidates) != 1 || (candidates[0].digest() == frozen) != (change == "unchanged") {
					t.Fatal("source change did not update report identity")
				}
				body, missing := candidates[0].bodies()
				if change == "unchanged" {
					if body.ZhCN != u7Text.ZhCN || len(missing) != 1 || missing[0] != "en" || after.Result.Status != "success" {
						t.Fatalf("source-bound language was not retained: %+v missing=%v result=%+v", body, missing, after.Result)
					}
				} else if body.ZhCN == u7Text.ZhCN || len(missing) != 2 || change == "manual_chain" && after.Result.Status != "success" || change == "evidence" && (after.Result.Status == "success" || after.Evidence[0].Verification == "verified") {
					t.Fatalf("changed source accepted stale prose or fabricated business success: %+v missing=%v result=%+v", body, missing, after.Result)
				}
				for _, original := range issued.Reports {
					found := false
					for _, saved := range after.Reports {
						if original.ID == saved.ID {
							found = true
							if valueHash(original) != valueHash(saved) {
								t.Fatal("explicit translation rewrote an archived report receipt")
							}
						}
					}
					if !found {
						t.Fatal("explicit translation removed an archived report receipt")
					}
				}
			})
		}
	}
}

func TestU8ReportDigestRetainsManualChainText(t *testing.T) {
	chain := EvidenceChain{Name: "Original manual name", Summary: "Original manual summary"}
	candidate := reportCandidate{source: reportSource{Kind: "final", Chains: []EvidenceChain{chain}}}
	original := candidate.digest()
	for _, field := range []string{"name", "summary"} {
		changed := candidate
		changed.source.Chains = []EvidenceChain{chain}
		if field == "name" {
			changed.source.Chains[0].Name += " changed"
		} else {
			changed.source.Chains[0].Summary += " changed"
		}
		if changed.digest() == original {
			t.Fatalf("manual chain %s omitted from source digest", field)
		}
	}
}

func TestU8AutomaticChainEmptyScopeUsesGoal(t *testing.T) {
	s := Snapshot{Run: Run{ID: "empty-scope", Goal: "Compare the supplied document", Status: StatusCompleted}}
	u8Source(&s, "document")
	s.Evidence[0].Scope = &EvidenceScope{}
	s.Events[0].Data.(map[string]string)["evidence_scope_hash"] = valueHash(s.Evidence[0].Scope)
	s.Result = Result{Status: "incomplete", Summary: "Observed the document contents", EvidenceIDs: []string{"document"}}
	archiveConclusionChains(&s)
	if len(s.EvidenceChains) != 1 || !strings.HasPrefix(s.EvidenceChains[0].Name, s.Run.Goal+" · ") || strings.Contains(s.EvidenceChains[0].Name, " @ ") {
		t.Fatalf("empty scope replaced the actual object: %+v", s.EvidenceChains)
	}
}
