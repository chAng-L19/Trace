package agent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func repairReportFixture(t *testing.T, backend string, legacy bool) (*Store, Snapshot) {
	t.Helper()
	if legacy {
		store, s, _ := legacyReportFormatFixture(t, backend)
		return store, s
	}
	store, s := u7Store(t, backend)
	text := u7Text
	resultValidationClaim(t, &s, Result{Status: "failed", Summary: text.ZhCN, Report: &text})
	if err := store.archiveReports(&s); err != nil {
		t.Fatal(err)
	}
	if err := store.savePreparedLocked(s); err != nil {
		t.Fatal(err)
	}
	return store, s
}

func TestRepairReportFilesPinnedBytes(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, format := range []string{"format0", "format1"} {
			t.Run(backend+"/"+format, func(t *testing.T) {
				store, s := repairReportFixture(t, backend, format == "format0")
				r := s.Reports[0]
				en, zh := r.Files[1], r.Files[0]
				original := u7Read(t, store, en.Hash)
				if err := os.Remove(filepath.Join(store.root, "artifacts", en.Hash)); err != nil {
					t.Fatal(err)
				}
				observe := observeReportReads(t, store, []Snapshot{s})
				before := observe()
				for _, id := range []string{r.ID, ""} {
					if _, _, err := store.ReportDocument(s.Run.ID, id, "en"); err == nil {
						t.Fatal("missing report was downloaded")
					}
				}
				if store.ReportFilesComplete(&s) || !reflect.DeepEqual(before, observe()) {
					t.Fatal("a read repaired the missing report or marked it complete")
				}
				if ok, err := store.RepairReportFiles(s.Run.ID); err != nil || !ok || !store.ReportFilesComplete(&s) {
					t.Fatalf("repair pending after exact reconstruction: %v", err)
				}
				ref, content, err := store.ReportDocument(s.Run.ID, r.ID, "en")
				if err != nil || !reflect.DeepEqual(ref, en) || content != original || promptHash(content) != en.Hash || int64(len(content)) != en.Bytes {
					t.Fatalf("repair did not restore pinned bytes: %v", err)
				}
				after := observe()
				delete(after.files, filepath.Join("artifacts", en.Hash))
				if !reflect.DeepEqual(before, after) {
					t.Fatal("repair changed something other than the missing object")
				}
				intact := observe()
				if ok, err := store.RepairReportFiles(s.Run.ID); err != nil || !ok || !reflect.DeepEqual(intact, observe()) {
					t.Fatalf("repair was not idempotent: %v", err)
				}
				for _, ref := range []ArtifactRef{zh, en} {
					if err := os.Remove(filepath.Join(store.root, "artifacts", ref.Hash)); err != nil {
						t.Fatal(err)
					}
				}
				// An explicit archive write has the same repair path, including
				// when neither language exists to drive document selection.
				originalReceipts := valueHash(s.Reports)
				if err := store.archiveReportVersions(&s, false); err != nil || store.ReportFilesComplete(&s) || originalReceipts != valueHash(s.Reports) {
					t.Fatalf("source reconciliation repaired files or changed version: %v", err)
				}
				if err := store.archiveReports(&s); err != nil || originalReceipts != valueHash(s.Reports) || !store.ReportFilesComplete(&s) {
					t.Fatalf("same-digest archive skipped missing files or changed version: %v", err)
				}
			})
		}
	}
}

func TestRepairReportFilesMismatchPending(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			store, original := repairReportFixture(t, backend, false)
			en := original.Reports[0].Files[1]
			if err := os.Remove(filepath.Join(store.root, "artifacts", en.Hash)); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				name  string
				alter func(*Snapshot)
			}{
				{"missing_subject", func(s *Snapshot) { s.Result = Result{} }},
				{"source", func(s *Snapshot) { s.Run.Goal += " changed" }},
				{"saved_prose", func(s *Snapshot) { s.Result.Report.En += " Different saved prose." }},
				{"prose_binding", func(s *Snapshot) { s.Result.Report.SourceDigest = "different-source" }},
				{"receipt_document", func(s *Snapshot) { s.Reports[0].DocumentDigest = "different-document" }},
				{"hash", func(s *Snapshot) { s.Reports[0].Files[1].Hash = strings.Repeat("b", 64) }},
				{"bytes", func(s *Snapshot) { s.Reports[0].Files[1].Bytes++ }},
				{"wrong_language", func(s *Snapshot) { s.Reports[0].Files[0].Name = "wrong.en.md" }},
				{"missing_ref", func(s *Snapshot) { s.Reports[0].Files = s.Reports[0].Files[:1] }},
				{"attachment_pin", func(s *Snapshot) { s.Reports[0].Attachments = []ReportAttachment{{EvidenceID: "not-in-source"}} }},
				{"peer_mismatch", func(s *Snapshot) { s.Reports[0].Files[0].Bytes++ }},
			} {
				t.Run(tc.name, func(t *testing.T) {
					s := original
					s.Reports = append([]ReportArchive(nil), original.Reports...)
					s.Reports[0].Files = append([]ArtifactRef(nil), original.Reports[0].Files...)
					text := *s.Result.Report
					s.Result.Report = &text
					tc.alter(&s)
					if err := store.savePreparedLocked(s); err != nil {
						t.Fatal(err)
					}
					observe := observeReportReads(t, store, []Snapshot{s})
					before := observe()
					if ok, err := store.RepairReportFiles(s.Run.ID); err != nil || ok || store.ReportFilesComplete(&s) {
						t.Fatalf("mismatch: complete=%t err=%v", ok, err)
					}
					if !reflect.DeepEqual(before, observe()) {
						t.Fatal("mismatched receipt caused a snapshot or CAS write")
					}
				})
			}
		})
	}
}

func TestRepairReportFilesExistingCorruption(t *testing.T) {
	store, s := repairReportFixture(t, "json", false)
	en := s.Reports[0].Files[1]
	path := filepath.Join(store.root, "artifacts", en.Hash)
	if err := os.WriteFile(path, make([]byte, en.Bytes), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(store.root, "artifacts", s.Reports[0].Files[0].Hash)); err != nil {
		t.Fatal(err)
	}
	observe := observeReportReads(t, store, []Snapshot{s})
	before := observe()
	if ok, err := store.RepairReportFiles(s.Run.ID); ok || err != nil || store.ReportFilesComplete(&s) || !reflect.DeepEqual(before, observe()) {
		t.Fatalf("same-size corruption is not a missing file: complete=%t err=%v", ok, err)
	}
	receipts := valueHash(s.Reports)
	if err := store.archiveReports(&s); err != nil || receipts != valueHash(s.Reports) || !reflect.DeepEqual(before, observe()) {
		t.Fatalf("a damaged receipt blocked an unrelated save or changed archived data: %v", err)
	}
	s.Run.Deleted = true
	if err := store.savePreparedLocked(s); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RepairReportFiles(s.Run.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted run: %v", err)
	}
}

func TestReportDeliveryProjectsOneUnitWithoutChangingMask(t *testing.T) {
	s := Snapshot{Run: Run{ID: "turn-projection", Status: StatusCompleted, Context: DefaultContextConfig()}, ReportDelivery: &ReportDeliveryState{Pending: true}, Result: Result{Report: &u7Text}, Findings: []Finding{{ID: "first"}, {ID: "second"}}}
	for _, text := range []*ReportText{nil, {ZhCN: u7Text.ZhCN + "\n![gap](missing.png)"}} {
		s.Findings[0].Report = text
		all := pendingReportDocuments(&s)
		before := valueHash(all)
		next := nextReportDeliveryDocuments(all)
		if len(all) != 2 || len(next) != 1 || len(next[0].MissingLanguages) != 1 || !reflect.DeepEqual(next[0].MissingAttachments, all[0].MissingAttachments) || valueHash(all) != before {
			t.Fatal("turn selection changed the pending mask or dropped attachment gaps")
		}
		if text == nil && (len(all[0].MissingLanguages) != 2 || next[0].MissingLanguages[0] != "zh-CN") || text != nil && (next[0].MissingLanguages[0] != "en" || next[0].Existing.ZhCN != text.ZhCN || len(next[0].MissingAttachments) == 0) {
			t.Fatal("wrong requested language or existing prose")
		}
		messages, _, _, err := projectReportDeliveryContext(&s)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(messages[0].Content, "only the "+next[0].MissingLanguages[0]+" version") {
			t.Fatal("delivery prompt did not name the requested language")
		}
		if !strings.Contains(reportDeliveryInstruction, "one document and one language") || strings.Contains(reportDeliveryInstruction, "zh_cn and en") {
			t.Fatal("delivery instructions must request a single language")
		}
		payload := strings.TrimPrefix(messages[len(messages)-1].Content, reportDeliveryInstruction)
		want, err := json.Marshal(next)
		if err != nil || payload != string(want) {
			t.Fatalf("model did not receive exactly the next unit: %v", err)
		}
	}
}

func TestReportDeliverySharedImageRepair(t *testing.T) {
	const broken = "\n![gap](missing.png)"
	body := ReportText{ZhCN: u7Text.ZhCN + broken, En: u7Text.En + broken}
	s := Snapshot{Run: Run{ID: "shared-image", Status: StatusCompleted, ReportPolicy: "all", Context: DefaultContextConfig()}}
	resultValidationClaim(t, &s, Result{Status: "failed", Summary: "Saved result", Report: &body})
	for _, lang := range []string{"zh-CN", "en"} {
		if !continueForReport(&s) {
			t.Fatalf("stopped before %s repair: %s", lang, s.Run.PauseReason)
		}
		pending := pendingReportDocuments(&s)
		if len(pending) != 1 || len(pending[0].MissingLanguages) != 0 || len(pending[0].MissingAttachments) != 1 {
			t.Fatal("expected one shared image URL and no missing translations")
		}
		messages, _, _, err := projectReportDeliveryContext(&s)
		if err != nil || !strings.Contains(messages[0].Content, "only the "+lang+" version") {
			t.Fatalf("image repair did not select %s: %v", lang, err)
		}
		reply, err := u7TranslationResponse(ModelRequest{Messages: messages})
		if err != nil {
			t.Fatal(err)
		}
		s.Messages = append(s.Messages, Message{Role: "assistant", ReportOnly: true, Content: reply.Content})
		s.Run.Status = StatusCompleted
	}
	if continueForReport(&s) || reportDeliveryPending(&s) || len(pendingReportDocuments(&s)) != 0 || s.Result.Status != "failed" {
		t.Fatal("image repair did not settle both languages independently of business status")
	}
}

func TestReportDeliveryFixtureBindsFirstDocument(t *testing.T) {
	for _, kind := range []string{"final", "finding", "stage"} {
		doc := reportDeliveryDocument{Kind: kind, SubjectID: "subject", SourceDigest: "source", MissingLanguages: []string{"en"}, Existing: ReportText{ZhCN: u7Text.ZhCN}}
		request := func() ModelRequest {
			raw, err := json.Marshal([]reportDeliveryDocument{doc})
			if err != nil {
				t.Fatal(err)
			}
			return ModelRequest{Messages: []Message{{Role: "user", Content: reportDeliveryInstruction + string(raw)}}}
		}
		response, err := u7TranslationResponse(request())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(response.Content, `"zh_cn":`) {
			t.Fatalf("%s reply included an unrequested language field", kind)
		}
		report, _ := traceEnvelope[reportSubmission](response.Content, "trace_report")
		if report == nil {
			t.Fatal("missing report submission")
		}
		body := report.ReportText
		if kind != "final" {
			if len(report.Documents) != 1 || report.Documents[0].Kind != kind || report.Documents[0].SubjectID != doc.SubjectID || body != (ReportText{}) {
				t.Fatalf("misrouted %s submission: %+v", kind, report)
			}
			body = report.Documents[0].ReportText
		}
		if body.SourceDigest != doc.SourceDigest || body.ZhCN != "" || body.En != u7Text.En {
			t.Fatalf("reply must contain only the source and requested language: %+v", body)
		}
		doc.SourceDigest = ""
		if _, err := u7TranslationResponse(request()); err == nil {
			t.Fatal("fixture accepted an unbound document")
		}
	}
}

func TestRepairReportFilesRevokedSource(t *testing.T) {
	store, s, _ := legacyReportFormatFixture(t, "json")
	en := s.Reports[0].Files[1]
	if err := os.Remove(filepath.Join(store.root, "artifacts", en.Hash)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(store.root, "artifacts", s.Actions[0].Result.Artifacts[0].Hash)); err != nil {
		t.Fatal(err)
	}
	observe := observeReportReads(t, store, []Snapshot{s})
	before := observe()
	if ok, err := store.RepairReportFiles(s.Run.ID); err != nil || ok || !reflect.DeepEqual(before, observe()) {
		t.Fatalf("repair accepted revoked Format0 evidence or changed the ledger: complete=%t err=%v", ok, err)
	}
}

func TestArchiveReportsHonorsDeliveryPolicy(t *testing.T) {
	for _, policy := range []string{"final", "on_request"} {
		t.Run(policy, func(t *testing.T) {
			store, s := u7Store(t, "json")
			s.Run.ReportPolicy = policy
			resultValidationClaim(t, &s, Result{Status: "failed", Summary: "conclusion"})
			s.Findings = []Finding{{ID: "internal"}}
			if err := store.archiveReports(&s); err != nil {
				t.Fatal(err)
			}
			if policy == "on_request" && len(s.Reports) != 0 || policy == "final" && (len(s.Reports) != 1 || s.Reports[0].Kind != "final") {
				t.Fatalf("unrequested document archived: %+v", s.Reports)
			}
			text := u7Text
			s.Findings[0].Report = &text
			if err := store.archiveReports(&s); err != nil {
				t.Fatal(err)
			}
			for _, receipt := range s.Reports {
				if receipt.Kind == "finding" && receipt.SubjectID == "internal" && receipt.TranslationStatus == "complete" {
					return
				}
			}
			t.Fatal("explicit finding prose was not archived")
		})
	}
}
