package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReportPolicyScopesInternalMilestones(t *testing.T) {
	for _, policy := range []struct {
		name  string
		count int
	}{{"", 3}, {"all", 3}, {"final", 1}, {"on_request", 0}} {
		t.Run(policy.name, func(t *testing.T) {
			s := Snapshot{Run: Run{ID: "report-scope", Status: StatusCompleted, ReportPolicy: policy.name}, Result: Result{Summary: "Short result"}, Findings: []Finding{{ID: "finding", Title: "Observed behavior"}}, WorkerCheckpoint: &WorkerCheckpoint{Summary: "Saved progress"}}
			if got := len(deliveryReportCandidates(&s)); got != policy.count {
				t.Fatalf("policy %q requires %d documents; got %d", policy.name, policy.count, got)
			}
			s.Run.ReportPolicy = "on_request"
			body := u7Text
			s.Findings[0].Report = &body
			candidates := deliveryReportCandidates(&s)
			if len(candidates) != 1 || candidates[0].source.Kind != "finding" {
				t.Fatal("explicit report promise was lost")
			}
			s.Reports = []ReportArchive{{Kind: "stage", SubjectID: "checkpoint"}}
			if len(deliveryReportCandidates(&s)) != 2 {
				t.Fatal("existing stage receipt was removed from the delivery contract")
			}
		})
	}
}

func TestReportNoProgressPreservesVerifiedBusiness(t *testing.T) {
	s := Snapshot{Run: Run{ID: "delivery-progress", ReportPolicy: "final"}}
	resultValidationSource(t, &s, "proof", "exec", "exec", "observed-proof")
	resultValidationClaim(t, &s, Result{Status: "success", Summary: "Saved result", EvidenceIDs: []string{"proof"}, Answers: []Answer{{Value: "observed-proof", EvidenceIDs: []string{"proof"}}}})
	if !continueForReport(&s) || !reportDeliveryPending(&s) {
		t.Fatal("missing report request")
	}
	before := workerBusinessSourceHash(&s)
	s.Messages = append(s.Messages, Message{Role: "assistant", ReportOnly: true, Content: "Still pending, with different wording."})
	s.Run.Status = StatusCompleted
	if continueForReport(&s) || !reportDeliveryBlocked(&s) || s.Run.PauseReason != "report_delivery_no_progress" {
		t.Fatalf("unchanged obligations kept requesting: %+v", s.Run)
	}
	refreshResult(&s)
	if s.Result.Status != "success" || before != workerBusinessSourceHash(&s) || s.Run.Budget != (Budget{}) || len(s.Actions) != 1 {
		t.Fatal("delivery pause changed business, sources or budget")
	}
}

func TestReportPartialLanguageMakesProgress(t *testing.T) {
	s := Snapshot{Run: Run{ID: "language-progress", Status: StatusCompleted, ReportPolicy: "final", SuccessContains: "require-source"}, Messages: []Message{{Role: "assistant", Content: "Short result"}}}
	if !continueForReport(&s) {
		t.Fatal("missing first language request")
	}
	pending := pendingReportDocuments(&s)
	if len(pending) != 1 || len(pending[0].MissingLanguages) != 2 {
		t.Fatalf("bad language fixture: %+v", pending)
	}
	for i, body := range []ReportText{{ZhCN: u7Text.ZhCN}, {En: u7Text.En}} {
		body.SourceDigest = pendingReportDocuments(&s)[0].SourceDigest
		raw, _ := json.Marshal(map[string]any{"trace_report": body})
		s.Messages = append(s.Messages, Message{Role: "assistant", ReportOnly: true, Content: string(raw)})
		s.Run.Status = StatusCompleted
		continuing := continueForReport(&s)
		if continuing != (i == 0) || reportDeliveryBlocked(&s) {
			t.Fatalf("valid language progress was rejected: step=%d %+v", i, s.Run)
		}
	}
	if reportDeliveryPending(&s) {
		t.Fatal("both source-bound languages still pending")
	}
}

func TestReportFailureEntryPointsKeepBusinessEligible(t *testing.T) {
	for _, entry := range []string{"loop", "fail"} {
		t.Run(entry, func(t *testing.T) {
			store, s := u7Store(t, "json")
			a, err := New(store, successProvider{}, "")
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.Update(s.Run.ID, func(saved *Snapshot) error {
				resultValidationSource(t, saved, "proof", "exec", "exec", "observed-proof")
				resultValidationClaim(t, saved, Result{Status: "success", Summary: "Saved result", EvidenceIDs: []string{"proof"}, Answers: []Answer{{Value: "observed-proof", EvidenceIDs: []string{"proof"}}}})
				continueForReport(saved)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if entry == "fail" {
				s, err = a.fail(s.Run.ID, context.DeadlineExceeded)
			} else {
				retries := 0
				s, _, err = a.settlePiResponse(context.Background(), s.Run.ID, ModelRequest{ID: "delivery", Purpose: "report_delivery"}, ModelResponse{Content: "partial", StopReason: "length"}, nil, &retries)
			}
			if err != nil || s.Run.Status != StatusPaused || s.Run.PauseReason != "report_delivery_error" || s.Result.Status != "success" || !reportDeliveryPending(&s) || s.ReportDelivery.Error == "" || len(s.Actions) != 1 {
				t.Fatalf("delivery failure revoked the saved business result: run=%+v result=%+v err=%v", s.Run, s.Result, err)
			}
		})
	}
}

func TestReportAlternatingInvalidImagesAreNotProgress(t *testing.T) {
	s := Snapshot{Run: Run{ID: "alternating-images", Status: StatusCompleted, ReportPolicy: "all"}}
	resultValidationSource(t, &s, "proof", "exec", "exec", "observed-proof")
	resultValidationClaim(t, &s, Result{Status: "success", Summary: "Saved conclusion", EvidenceIDs: []string{"proof"}, Report: &ReportText{ZhCN: u7Text.ZhCN + "\n![missing](invalid-A)", En: u7Text.En}})
	if !continueForReport(&s) {
		t.Fatal("broken image did not start delivery")
	}
	source := pendingReportDocuments(&s)[0].SourceDigest
	raw, _ := json.Marshal(map[string]any{"trace_report": ReportText{SourceDigest: source, ZhCN: u7Text.ZhCN + "\n![missing](invalid-B)", En: u7Text.En}})
	s.Messages = append(s.Messages, Message{Role: "assistant", ReportOnly: true, Content: string(raw)})
	s.Run.Status = StatusCompleted
	if continueForReport(&s) || s.Run.PauseReason != "report_delivery_no_progress" || s.Result.Status != "success" {
		t.Fatalf("changing broken URLs counted as progress: %+v", s.Run)
	}
}

func TestReportWrongSourceKeepsAcceptedLanguage(t *testing.T) {
	s := Snapshot{Run: Run{ID: "wrong-source", Status: StatusCompleted, ReportPolicy: "all"}}
	resultValidationSource(t, &s, "proof", "exec", "exec", "observed-proof")
	resultValidationClaim(t, &s, Result{Status: "success", Summary: "Saved conclusion", EvidenceIDs: []string{"proof"}, Report: &ReportText{ZhCN: u7Text.ZhCN}})
	if !continueForReport(&s) {
		t.Fatal("missing English did not start delivery")
	}
	raw, _ := json.Marshal(map[string]any{"trace_report": ReportText{SourceDigest: "wrong-source", En: u7Text.En}})
	s.Messages = append(s.Messages, Message{Role: "assistant", ReportOnly: true, Content: string(raw)})
	s.Run.Status = StatusCompleted
	if continueForReport(&s) || s.Run.PauseReason != "report_delivery_no_progress" {
		t.Fatalf("wrong source kept delivery active: %+v", s.Run)
	}
	missing := pendingReportDocuments(&s)
	if len(missing) != 1 || len(missing[0].MissingLanguages) != 1 || missing[0].MissingLanguages[0] != "en" || missing[0].Existing.ZhCN != u7Text.ZhCN {
		t.Fatalf("wrong source displaced saved language: %+v", missing)
	}
}

func TestReportExplicitProjectionSkipsBusinessInputsAndUnrelatedAttachments(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			store, _ := u7Store(t, backend)
			a, err := New(store, settlementProviderFunc(func(context.Context, ModelRequest) (ModelResponse, error) {
				t.Fatal("report projection requested a model round")
				return ModelResponse{}, nil
			}), "")
			if err != nil {
				t.Fatal(err)
			}
			created, err := a.Create("Saved business result")
			if err != nil {
				t.Fatal(err)
			}
			input, err := store.PutInputAttachment("unrelated.txt", strings.NewReader("Unrelated old user input"))
			if err != nil {
				t.Fatal(err)
			}
			const secret = "retired-report-projection-secret"
			store.ConfigureReportSecrets([]string{secret})
			before, err := store.Update(created.Run.ID, func(s *Snapshot) error {
				s.Messages = append(s.Messages, Message{Role: "user", Content: "Historical optional input", Attachments: []InputAttachment{input}})
				resultValidationSource(t, s, "proof", "exec", "exec", "observed-proof")
				resultValidationClaim(t, s, Result{Status: "success", Summary: "Saved conclusion", EvidenceIDs: []string{"proof"}, Answers: []Answer{{Value: "observed-proof", EvidenceIDs: []string{"proof"}}}, Report: &ReportText{ZhCN: u7Text.ZhCN + " " + secret}})
				if !continueForReport(s) {
					t.Fatal("explicit report fixture did not request the missing language")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(store.root, "artifacts", input.Hash)); err != nil {
				t.Fatal(err)
			}
			if _, err := a.QueueMessage(created.Run.ID, "follow_up", "QUEUED-BUSINESS: do additional work"); err != nil {
				t.Fatal(err)
			}
			saved, err := store.Load(created.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			messages, _, _, err := projectReportDeliveryContext(&saved)
			if err != nil {
				t.Fatal(err)
			}
			masked := false
			for _, message := range messages {
				if strings.Contains(message.Content, "QUEUED-BUSINESS") || strings.Contains(message.Content, "Unrelated old user input") || strings.Contains(message.Content, input.Hash) || strings.Contains(message.Content, secret) || len(message.Attachments) != 0 {
					t.Fatal("report projection leaked queued input, unrelated attachment or retired secret")
				}
				masked = masked || strings.Contains(message.Content, "[redacted]")
			}
			if !masked {
				t.Fatal("report projection lost the masked source prose")
			}
			after, err := store.Load(created.Run.ID)
			if err != nil || valueHash(saved) != valueHash(after) || workerBusinessSourceHash(&after) != workerBusinessSourceHash(&before) || after.Result.Status != "success" || after.Result.CleanupStatus != "unknown" || len(after.Mailbox) != 1 || !after.Mailbox[0].Pending() || valueHash(before.Actions) != valueHash(after.Actions) {
				t.Fatalf("explicit projection mutated business or consumed queued work: %+v %v", after.Result, err)
			}
		})
	}
}

func TestReportFinalPolicyPureChatHasNoIncompleteReceipt(t *testing.T) {
	store, _ := u7Store(t, "json")
	a, err := New(store, successProvider{}, "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := a.Create("Reply briefly")
	if err != nil {
		t.Fatal(err)
	}
	s, err = a.Run(context.Background(), s.Run.ID)
	if err != nil || s.Run.Status != StatusCompleted || reportDeliveryPending(&s) || len(s.Reports) != 0 {
		t.Fatalf("pure chat left unfinishable receipt: %+v reports=%+v err=%v", s.Run, s.Reports, err)
	}
}
