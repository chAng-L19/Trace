package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Literal writer contracts from 12b43cd and ea33852.
var historicalReportInstructions = []string{
	"Complete report delivery in this same pi conversation. Existing business checks and execution results are retained. Do not repeat tools, probes or finding submissions just to translate. Return one closed json fence containing trace_report with source_digest, zh_cn and en for the final report; include documents:[{kind,subject_id,source_digest,zh_cn,en}] for the listed finding/stage reports. Both languages need substantive factual prose covering summary, root cause/conditions where applicable, reproduction explanation, impact, remediation and unresolved items. Preserve commands, values, hashes, source IDs, business and cleanup states exactly. Do not copy Chinese into en or translate headings only. For missing image references, use only the registered source attachments listed here. If no actual capture exists, replace the broken image with an explicit delivery gap; never fabricate a link or execute target tools during this report-only turn. Translation is not new execution proof. Pending source-bound documents: ",
	"Complete report delivery in this same pi conversation. Existing business checks and execution results are retained. Do not repeat tools, probes or finding submissions just to translate. Return one closed json fence containing trace_report with source_digest, zh_cn and en for the final report; include documents:[{kind,subject_id,source_digest,zh_cn,en}] for the listed finding/stage reports. Both languages need substantive factual prose covering summary, root cause/conditions where applicable, reproduction explanation, impact, remediation and unresolved items. Preserve commands, values, hashes, source IDs, business and cleanup states exactly. Do not copy Chinese into en or translate headings only. Translation is not new execution proof. Pending source-bound documents: ",
	reportDeliveryInstruction,
}

func TestLegacyReportDeliveryLoadPreservesIssuedLanguages(t *testing.T) {
	for writer, instruction := range historicalReportInstructions {
		for _, backend := range []string{"json", "sqlite"} {
			for _, batch := range []bool{false, true} {
				name := fmt.Sprintf("writer%d/%s/single", writer, backend)
				if batch {
					name = fmt.Sprintf("writer%d/%s/batch", writer, backend)
				}
				t.Run(name, func(t *testing.T) {
					store, s := u7Store(t, backend)
					s.Run.Status = StatusCompleted
					s.Run.ReportPolicy = "all"
					if batch {
						s.Findings = []Finding{{ID: "historical", Title: "Saved finding"}}
					}
					resultValidationClaim(t, &s, Result{Status: "failed", Summary: u7Text.ZhCN})
					store.verifyDerivedLocked(&s, map[string]bool{}, readSourceOnly)
					var digest string
					var finding *reportTranslation
					var documents []reportDeliveryDocument
					for _, c := range reportCandidates(&s) {
						documents = append(documents, reportDeliveryDocument{Kind: c.source.Kind, SubjectID: c.source.SubjectID, SourceDigest: c.digest(), MissingLanguages: []string{"en"}, Existing: ReportText{ZhCN: u7Text.ZhCN}})
						if c.source.Kind == "final" {
							digest = c.digest()
						}
						if c.source.Kind == "finding" {
							body := u7Text
							body.SourceDigest = c.digest()
							finding = &reportTranslation{Kind: "finding", SubjectID: c.source.SubjectID, ReportText: body}
						}
					}
					if digest == "" || batch && (finding == nil || len(documents) != 2 || documents[0].Kind != "finding") {
						t.Fatal("invalid historical source fixture")
					}
					issued := u7Text
					issued.ZhCN += "\n\n" + u7Text.ZhCN
					issued.SourceDigest = digest
					submission := reportSubmission{ReportText: issued}
					if finding != nil {
						submission.Documents = []reportTranslation{*finding}
					}
					raw, err := json.Marshal(documents)
					if err != nil {
						t.Fatal(err)
					}
					reply, err := json.Marshal(map[string]reportSubmission{"trace_report": submission})
					if err != nil {
						t.Fatal(err)
					}
					s.Messages = append(s.Messages, Message{Role: "user", Content: instruction + string(raw)}, Message{Role: "assistant", ReportOnly: true, Content: string(reply)})
					s.ReportDelivery = &ReportDeliveryState{DocumentsDigest: valueHash(documents)}
					refreshResult(&s)
					if s.Result.Report == nil || *s.Result.Report != issued {
						t.Fatal("historical bilingual reply lost issued prose")
					}
					applyReportTranslations(&s)
					if finding != nil && (s.Findings[0].Report == nil || *s.Findings[0].Report != finding.ReportText) {
						t.Fatal("historical batch lost non-final document")
					}
					if err := store.archiveReports(&s); err != nil {
						t.Fatal(err)
					}
					// A later conflicting receipt must not replace the saved issued body.
					for _, c := range reportCandidates(&s) {
						if c.source.Kind != "final" {
							continue
						}
						body := u7Text
						r := ReportArchive{FormatVersion: 1, Kind: "final", SubjectID: "result", SourceDigest: c.digest(), DocumentDigest: valueHash(body), Version: 99, TranslationStatus: "complete", CreatedAt: s.Run.CreatedAt}
						r.ID = "report-" + valueHash([]string{r.Kind, r.SubjectID, r.SourceDigest, r.DocumentDigest})[:24]
						for _, localized := range []struct{ language, text string }{{"zh-CN", body.ZhCN}, {"en", body.En}} {
							ref, err := store.PutArtifact("report", []byte(renderArchivedReport(c, r, localized.language, localized.text)))
							if err != nil {
								t.Fatal(err)
							}
							ref.Name = "conflicting." + localized.language + ".md"
							r.Files = append(r.Files, ref)
						}
						s.Reports = append(s.Reports, r)
					}
					if err := store.savePreparedLocked(s); err != nil {
						t.Fatal(err)
					}
					before, err := store.loadRawLocked(s.Run.ID)
					if err != nil {
						t.Fatal(err)
					}
					var fileBefore []byte
					if backend == "json" {
						fileBefore, err = os.ReadFile(filepath.Join(store.root, s.Run.ID+".json"))
						if err != nil {
							t.Fatal(err)
						}
					}
					store.Close()
					reopened, err := NewStore(store.root)
					if err != nil {
						t.Fatal(err)
					}
					defer reopened.Close()
					beforeJSON, err := json.Marshal(before)
					if err != nil {
						t.Fatal(err)
					}
					for i := 0; i < 2; i++ {
						loaded, err := reopened.Load(s.Run.ID)
						if err != nil {
							t.Fatal(err)
						}
						loadedJSON, err := json.Marshal(loaded)
						if err != nil || string(loadedJSON) != string(beforeJSON) {
							t.Fatal("loading a historical delivery changed the persisted snapshot or receipt")
						}
					}
					if backend == "json" {
						after, err := os.ReadFile(filepath.Join(store.root, s.Run.ID+".json"))
						if err != nil || string(after) != string(fileBefore) {
							t.Fatalf("read changed historical JSON: %v", err)
						}
					}
				})
			}
		}
	}

}

func TestReportDeliveryScopeRejectsUnrequestedSources(t *testing.T) {
	for _, tc := range []struct {
		name, scope, digest string
		mixed               bool
	}{
		{"legacy_wrong_source", "", "other-source", false},
		{"unknown_scope", "unknown", "source", false},
		{"mixed_scope", "", "source", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			documents := []reportDeliveryDocument{{Scope: tc.scope, Kind: "final", SubjectID: "result", SourceDigest: "source", MissingLanguages: []string{"en"}}}
			if tc.mixed {
				documents = append(documents, reportDeliveryDocument{Scope: "language", Kind: "finding", SubjectID: "finding", SourceDigest: "source"})
			}
			raw, err := json.Marshal(documents)
			if err != nil {
				t.Fatal(err)
			}
			body := u7Text
			body.SourceDigest = tc.digest
			reply, err := json.Marshal(map[string]ReportText{"trace_report": body})
			if err != nil {
				t.Fatal(err)
			}
			s := Snapshot{ReportDelivery: &ReportDeliveryState{}, Messages: []Message{{Role: "user", Content: reportDeliveryInstruction + string(raw)}, {Role: "assistant", ReportOnly: true, Content: string(reply)}}}
			if scopedReportReply(&s, 1) != nil {
				t.Fatal("unrequested source or scope admitted")
			}
			_, _, accepted := finalReportTurn(&s)
			if accepted != nil {
				t.Fatal("unrequested final report admitted")
			}
		})
	}
}

func TestReportDeliveryPreparationUpgradesPendingScope(t *testing.T) {
	s := Snapshot{Run: Run{ID: "upgrade-scope", ReportPolicy: "all", Status: StatusCompleted}}
	original := ReportText{ZhCN: u7Text.ZhCN}
	resultValidationClaim(t, &s, Result{Status: "failed", Summary: "Saved result", Report: &original})
	if !continueForReport(&s) {
		t.Fatal("missing delivery request")
	}
	documents := nextReportDeliveryDocuments(pendingReportDocuments(&s))
	documents[0].Scope = ""
	raw, err := json.Marshal(documents)
	if err != nil {
		t.Fatal(err)
	}
	s.Messages[len(s.Messages)-1].Content = reportDeliveryInstruction + string(raw)
	count := len(s.Messages)
	if continueForReport(&s, true) || len(s.Messages) != count+1 {
		t.Fatal("pending upgrade did not persist the new scope")
	}
	saved := s.Messages[len(s.Messages)-1].Content
	if saved == reportDeliveryInstruction+string(raw) {
		t.Fatal("historical instruction reused")
	}
	if continueForReport(&s, true) || len(s.Messages) != count+1 || s.Messages[len(s.Messages)-1].Content != saved {
		t.Fatal("scope preparation is not idempotent")
	}
	body := u7Text
	body.SourceDigest = documents[0].SourceDigest
	body.ZhCN += "\n\n" + u7Text.ZhCN
	reply, err := json.Marshal(map[string]ReportText{"trace_report": body})
	if err != nil {
		t.Fatal(err)
	}
	s.Messages = append(s.Messages, Message{Role: "assistant", ReportOnly: true, Content: string(reply)})
	accepted := scopedReportReply(&s, len(s.Messages)-1)
	if accepted == nil || accepted.ZhCN != original.ZhCN || accepted.En != body.En {
		t.Fatal("upgraded response changed unrequested language")
	}
}

// Seed the unmarked 846dee1 receipt independently of the current reply reader.
func TestUnmarkedSingleLanguageReceiptSurvivesUpgrade(t *testing.T) {
	for _, rewrittenChinese := range []bool{false, true} {
		for _, backend := range []string{"json", "sqlite"} {
			t.Run(fmt.Sprintf("%s/rewrite%v", backend, rewrittenChinese), func(t *testing.T) {
				store, s := u7Store(t, backend)
				s.Run.Status, s.Run.ReportPolicy = StatusCompleted, "all"
				original := ReportText{ZhCN: u7Text.ZhCN}
				resultValidationClaim(t, &s, Result{Status: "failed", Summary: u7Text.ZhCN, Report: &original})
				store.verifyDerivedLocked(&s, map[string]bool{}, readSourceOnly)
				c := reportCandidates(&s)[0]
				issued := u7Text
				issued.SourceDigest = c.digest()
				body := issued
				body.SourceDigest = ""
				receipt := ReportArchive{FormatVersion: 1, Kind: c.source.Kind, SubjectID: c.source.SubjectID, SourceDigest: c.digest(), DocumentDigest: valueHash(body), Version: 1, TranslationStatus: "complete", CreatedAt: s.Run.CreatedAt}
				receipt.ID = "report-" + valueHash([]string{receipt.Kind, receipt.SubjectID, receipt.SourceDigest, receipt.DocumentDigest})[:24]
				documents := map[string]string{}
				for _, localized := range []struct{ language, text string }{{"zh-CN", body.ZhCN}, {"en", body.En}} {
					text := renderArchivedReport(c, receipt, localized.language, localized.text)
					ref, err := store.PutArtifact("report", []byte(text))
					if err != nil {
						t.Fatal(err)
					}
					ref.Name = "issued." + localized.language + ".md"
					receipt.Files = append(receipt.Files, ref)
					documents[ref.Hash] = text
				}
				s.Reports = []ReportArchive{receipt}
				request := []reportDeliveryDocument{{Kind: "final", SubjectID: "result", SourceDigest: c.digest(), MissingLanguages: []string{"en"}, Original: original.ZhCN, Existing: original}}
				raw, err := json.Marshal(request)
				if err != nil {
					t.Fatal(err)
				}
				rewritten := issued
				if rewrittenChinese {
					rewritten.ZhCN += "\n\n" + u7Text.ZhCN
				} else {
					rewritten.ZhCN = ""
				}
				reply, err := json.Marshal(map[string]ReportText{"trace_report": rewritten})
				if err != nil {
					t.Fatal(err)
				}
				s.Messages = append(s.Messages, Message{Role: "user", Content: reportDeliveryInstruction + string(raw)}, Message{Role: "assistant", ReportOnly: true, Content: string(reply)})
				s.Result.Report = &issued
				s.ReportDelivery = &ReportDeliveryState{DocumentsDigest: valueHash(request)}
				if err := store.savePreparedLocked(s); err != nil {
					t.Fatal(err)
				}
				before, err := store.loadRawLocked(s.Run.ID)
				if err != nil {
					t.Fatal(err)
				}
				baseline := valueHash(before)
				store.Close()
				reopened, err := NewStore(store.root)
				if err != nil {
					t.Fatal(err)
				}
				defer reopened.Close()
				for i := 0; i < 2; i++ {
					loaded, err := reopened.Load(s.Run.ID)
					if err != nil || valueHash(loaded) != baseline {
						t.Fatalf("unmarked issued scope changed after upgrade: %v", err)
					}
					for hash, text := range documents {
						if u7Read(t, reopened, hash) != text {
							t.Fatal("issued CAS document changed")
						}
					}
				}
			})
		}
	}
}
