package agent

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// A and B actually submit identical prose. C only changes the ledger: it must
// not inherit B's submission, even when all archived clocks compare equally.
func TestFinalReportResubmissionBindsOneBusinessSource(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, envelope := range []string{"trace_result", "trace_report"} {
			t.Run(backend+"/"+envelope, func(t *testing.T) {
				store, initial := u7Store(t, backend)
				a, err := New(store, MockProvider{}, "")
				if err != nil {
					t.Fatal(err)
				}
				var payload any = u7Text
				if envelope == "trace_result" {
					payload = Result{Status: "failed", Summary: "Saved observation", Report: &u7Text}
				}
				raw, err := json.Marshal(map[string]any{envelope: payload})
				if err != nil {
					t.Fatal(err)
				}
				id := initial.Run.ID
				submit := func(key string) ReportArchive {
					t.Helper()
					req := ModelRequest{ID: key}
					_, err := store.Update(id, func(s *Snapshot) error {
						s.Run.ReportPolicy = "all"
						s.Run.Status = StatusRunning
						s.Run.Goal = "source " + key
						s.Requests = append(s.Requests, req)
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
					retries := 0
					_, _, err = a.settlePiResponse(context.Background(), id, req, ModelResponse{Content: string(raw)}, nil, &retries)
					if err != nil {
						t.Fatal(err)
					}
					saved, err := store.Update(id, func(s *Snapshot) error {
						s.Run.Status = StatusCompleted
						if continueForReport(s) {
							t.Fatal("explicit bilingual business submission requested a translation", key)
						}
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
					receipt := preferredReport(saved)
					if receipt == nil || receipt.TranslationStatus != "complete" || !store.ReportFilesComplete(&saved) {
						t.Fatalf("unarchived %s submission: %+v", key, receipt)
					}
					if pin := saved.Responses[len(saved.Responses)-1].FinalReport; pin == nil || pin.SourceDigest != receipt.SourceDigest || pin.TextDigest != valueHash(u7Text) {
						t.Fatalf("response %s pin does not match its archived bytes/source: %+v", key, pin)
					}
					return *receipt
				}
				first, second := submit("A"), submit("B")
				if first.SourceDigest == second.SourceDigest || first.DocumentDigest != second.DocumentDigest {
					t.Fatalf("bad same-document fixture: %+v %+v", first, second)
				}
				drifted, err := store.Update(id, func(s *Snapshot) error {
					for i := range s.Reports {
						s.Reports[i].CreatedAt = time.Unix(1, 0).UTC()
					}
					for i := range s.Messages {
						s.Messages[i].CreatedAt = time.Unix(1, 0).UTC()
					}
					for i := range s.Responses {
						s.Responses[i].CreatedAt = time.Unix(2-int64(i), 0).UTC()
					}
					s.Run.Goal = "source C without a submission"
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				latest := preferredReport(drifted)
				if latest == nil || latest.SourceDigest == second.SourceDigest || latest.TranslationStatus != "translation_missing" || store.ReportFilesComplete(&drifted) || len(drifted.Responses) != 2 || drifted.Responses[1].FinalReport.SourceDigest != second.SourceDigest {
					t.Fatalf("changed source reused or rebound the response: %+v", latest)
				}
			})
		}
	}
}

func TestReportAcceptsOnlyRequestedLanguage(t *testing.T) {
	const rewritten = "这段替换正文虽然符合中文长度要求，但是本轮未要求修改中文原文。"
	for _, kind := range []string{"final", "finding", "stage"} {
		t.Run(kind, func(t *testing.T) {
			s := Snapshot{Run: Run{ID: "language-scope", ReportPolicy: "all", Status: StatusCompleted}}
			original := ReportText{ZhCN: u7Text.ZhCN}
			switch kind {
			case "final":
				resultValidationClaim(t, &s, Result{Status: "failed", Summary: "Saved result", Report: &original})
			case "finding":
				s.Findings = []Finding{{ID: "saved", Title: "短标题", Report: &original}}
			case "stage":
				s.WorkerCheckpoint = &WorkerCheckpoint{WorkerHandoff: WorkerHandoff{Progress: "短进展", NextAction: "next", Report: &original}, Summary: "短摘要"}
			}
			if !continueForReport(&s) {
				t.Fatal("expected English delivery request")
			}
			d := nextReportDeliveryDocuments(pendingReportDocuments(&s))[0]
			if d.Scope != "language" || d.Kind != kind || len(d.MissingLanguages) != 1 || d.MissingLanguages[0] != "en" || d.Existing.ZhCN != original.ZhCN {
				t.Fatalf("wrong scope: %+v", d)
			}
			body := ReportText{SourceDigest: d.SourceDigest, ZhCN: rewritten, En: u7Text.En}
			reply := reportSubmission{ReportText: body}
			if kind != "final" {
				reply = reportSubmission{Documents: []reportTranslation{{Kind: kind, SubjectID: d.SubjectID, ReportText: body}}}
			}
			raw, err := json.Marshal(map[string]any{"trace_report": reply})
			if err != nil {
				t.Fatal(err)
			}
			s.Messages = append(s.Messages, Message{Role: "assistant", ReportOnly: true, Content: string(raw)})
			s.Run.Status = StatusCompleted
			refreshResult(&s)
			applyReportTranslations(&s)
			var got *ReportText
			switch kind {
			case "final":
				got = s.Result.Report
			case "finding":
				got = s.Findings[0].Report
			case "stage":
				got = s.WorkerCheckpoint.Report
			}
			if got == nil || got.ZhCN != original.ZhCN || got.En != u7Text.En || got.SourceDigest != d.SourceDigest {
				t.Fatalf("unrequested language changed: %+v", got)
			}
		})
	}
}

func TestWorkerSettlementDistinguishesReportAndOperatorPause(t *testing.T) {
	for _, reason := range []string{"child_report_delivery_pending", "operator_pause"} {
		t.Run(reason, func(t *testing.T) {
			a, store, id, w := settlementFixture(t)
			_, err := store.Update(w.RunID, func(s *Snapshot) error {
				s.Run.Status, s.Run.Error = StatusFailed, "provider returned an error"
				s.WorkerSettlement = &WorkerSettlement{ParentRunID: id, TaskID: w.TaskID, WorkerID: w.ID, RunID: w.RunID, Visit: w.Visit, RunError: s.Run.Error, CleanupStatus: "completed", ObservedAt: time.Now().UTC()}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.Update(id, func(s *Snapshot) error {
				s.Run.Status, s.Run.PauseReason = StatusPaused, reason
				return a.applyWorkerSettlementLocked(s, w)
			})
			if err != nil {
				t.Fatal(err)
			}
			child, err := store.Load(w.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if reason == "operator_pause" {
				if child.Run.Status != StatusPaused || child.Run.PauseReason != "parent_pause" {
					t.Fatalf("operator pause lost: %+v", child.Run)
				}
				return
			}
			if child.Run.Status != StatusFailed || child.Run.Error != "provider returned an error" || child.Run.PauseReason == "parent_pause" {
				t.Fatalf("delivery wait overwrote the recorded failure: %+v", child.Run)
			}
		})
	}
}
