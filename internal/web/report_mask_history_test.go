package web

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"trace/internal/agent"
)

func findingMaskServer(t *testing.T, root string, provider agent.Provider) *Server {
	t.Helper()
	st, err := agent.NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	a, err := agent.New(st, provider, "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(a, Options{InitialConfig: Config{Context: agent.DefaultContextConfig()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func postMaskFinding(t *testing.T, s *Server, id string, f agent.Finding) agent.ReportArchive {
	t.Helper()
	w := request(t, s.Handler(), "POST", "/api/runs/"+id+"/findings", f, 200)
	var saved agent.Snapshot
	if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	for i := len(saved.Reports) - 1; i >= 0; i-- {
		if r := saved.Reports[i]; r.Kind == "finding" && r.SubjectID == f.ID {
			return r
		}
	}
	t.Fatal("POST did not issue the finding receipt")
	return agent.ReportArchive{}
}

func TestWebFindingFieldHistoryOnReportWire(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, state := range []string{"lost", "retained"} {
			t.Run(backend+"/"+state, func(t *testing.T) {
				testFindingFieldHistoryOnReportWire(t, backend, state == "retained")
			})
		}
	}
}

func testFindingFieldHistoryOnReportWire(t *testing.T, backend string, retained bool) {
	const old = "retired-field-wire-fixture"
	root := t.TempDir()
	if backend == "sqlite" {
		if err := agent.MigrateStoreToSQLite(root); err != nil {
			t.Fatal(err)
		}
	}
	s, run, f := observedWebFinding(t, root)
	id := run.Run.ID
	s.store.ConfigureReportSecrets([]string{old})
	step := "原始记录步骤：" + old
	f.Title, f.RootCause, f.Impact, f.Remediation = "观察记录", "原因待核", "影响待核", "保留标记"
	f.ReproductionSteps = []string{step}
	first := postMaskFinding(t, s, id, f)
	if len(first.MaskSpans) == 0 || len(first.MaskSpans["zh-CN"])+len(first.MaskSpans["en"]) != 0 {
		t.Fatal("expected source-field-only v1 receipt")
	}
	s.store.ConfigureReportSecrets([]string{"next-field-wire-fixture"})
	f.Report = &agent.ReportText{ZhCN: f.Report.ZhCN}
	f.ReproductionSteps = []string{"复核新记录"}
	if retained {
		original := strings.Join([]string{f.Title, f.RootCause, f.Impact, f.Remediation, step}, "\n\n")
		f.ReproductionSteps = append(f.ReproductionSteps, step, original)
	}
	second := postMaskFinding(t, s, id, f)
	if second.ID == first.ID || !slices.Contains(second.MissingLanguages, "en") {
		t.Fatal("replacement did not issue a distinct finding needing translation")
	}
	const hint = "独立补译约束："
	before, err := s.store.Update(id, func(s *agent.Snapshot) error {
		for _, m := range s.Messages {
			if strings.Contains(m.Content, old) {
				return fmt.Errorf("fixture unexpectedly retained v1 in message history")
			}
		}
		s.Messages = append(s.Messages, agent.Message{Role: "user", Content: hint + old})
		s.Run.Status, s.Run.PauseReason = agent.StatusPaused, "report_delivery_error"
		s.ReportDelivery = &agent.ReportDeliveryState{Pending: true}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	var wire atomic.Value
	httpSink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		wire.Store(string(body))
		http.Error(w, "unexpected automatic report request", http.StatusBadRequest)
	}))
	defer httpSink.Close()
	reopened := findingMaskServer(t, root, &agent.OpenAIProvider{BaseURL: httpSink.URL, Model: "fixture"})
	reopened.store.ConfigureReportSecrets([]string{"rotated-after-reopen"})
	_, runErr := reopened.a.Run(context.Background(), id)
	after, err := reopened.store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	for _, pin := range []agent.ReportArchive{first, second} {
		if !slices.ContainsFunc(after.Reports, func(r agent.ReportArchive) bool { return reflect.DeepEqual(r, pin) }) {
			t.Fatal("retiring report scheduling changed a fixed finding receipt")
		}
	}
	if runErr != nil || after.Run.Status != agent.StatusCompleted || after.Run.PauseReason != "" || after.ReportDelivery == nil || after.ReportDelivery.Pending {
		t.Fatalf("historical report scheduling did not retire: run=%+v delivery=%+v err=%v", after.Run, after.ReportDelivery, runErr)
	}
	if calls.Load() != 0 || wire.Load() != nil || before.Run.RequestSeq != after.Run.RequestSeq || !reflect.DeepEqual(before.Requests, after.Requests) {
		t.Fatal("historical report state archived or sent an automatic translation request")
	}
	if !reflect.DeepEqual(before.Messages, after.Messages) || !reflect.DeepEqual(before.Actions, after.Actions) {
		t.Fatal("retiring report scheduling rewrote source history or replayed execution")
	}
	for _, pin := range []agent.ReportArchive{first, second} {
		for _, file := range pin.Files {
			language := "zh-CN"
			if strings.HasSuffix(file.Name, ".en.md") {
				language = "en"
			}
			w := request(t, reopened.Handler(), "GET", "/api/runs/"+id+"/export?format=report&report_id="+pin.ID+"&language="+language, nil, 200)
			body := w.Body.Bytes()
			if fmt.Sprintf("%x", sha256.Sum256(body)) != file.Hash || int64(len(body)) != file.Bytes || strings.Contains(string(body), old) {
				t.Fatal("historical report download changed its CAS bytes or exposed the retired secret")
			}
			if pin.ID == first.ID && !strings.Contains(string(body), "原始记录步骤：[redacted]") {
				t.Fatal("fixed report lost its redacted original source field")
			}
		}
	}
}

func TestWebNewFindingCASUsesOtherFindingWholeMask(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			root := t.TempDir()
			if backend == "sqlite" {
				if err := agent.MigrateStoreToSQLite(root); err != nil {
					t.Fatal(err)
				}
			}
			s, run, f := observedWebFinding(t, root)
			id := run.Run.ID
			// The run ID occurs in the renderer's provenance line but nowhere in
			// A's fields. This issues genuine whole-render pins without editing a receipt.
			_, err := s.store.Update(id, func(s *agent.Snapshot) error {
				s.Run.Status, s.Run.PauseReason, s.ReportDelivery = agent.StatusPaused, "operator", nil
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			s.store.ConfigureReportSecrets([]string{id})
			f.ID, f.ReproductionSteps = "A", []string{"observe A"}
			a := postMaskFinding(t, s, id, f)
			if len(a.MaskSpans) != 2 || len(a.MaskSpans["zh-CN"]) != 1 || len(a.MaskSpans["en"]) != 1 {
				t.Fatal("A did not issue whole-only pins in both languages")
			}
			s = findingMaskServer(t, root, nil)
			s.store.ConfigureReportSecrets([]string{"rotated-cas-fixture"})
			f.ID, f.ReproductionSteps = "B", []string{"B cites prior value: " + id}
			b := postMaskFinding(t, s, id, f)
			if b.ID == a.ID || b.Version != 1 || len(b.Files) != 2 {
				t.Fatal("expected a new bilingual B with no mask history of its own")
			}
			for _, r := range []agent.ReportArchive{a, b} {
				for _, lang := range []string{"zh-CN", "en"} {
					w := request(t, s.Handler(), "GET", "/api/runs/"+id+"/export?format=report&report_id="+r.ID+"&language="+lang, nil, 200)
					text := w.Body.String()
					hash := fmt.Sprintf("%x", sha256.Sum256(w.Body.Bytes()))
					if !slices.ContainsFunc(r.Files, func(f agent.ArtifactRef) bool {
						return strings.HasSuffix(f.Name, "."+lang+".md") && f.Hash == hash && f.Bytes == int64(len(text))
					}) {
						t.Fatal("download did not match its fixed language, hash and length")
					}
					if strings.Contains(text, id) || !strings.Contains(text, "[redacted]") || r.ID == b.ID && !strings.Contains(text, "B cites prior value: [redacted]") {
						t.Fatal("fixed download lost the citation or leaked the retired value")
					}
				}
			}
			saved, err := s.store.Load(id)
			if err != nil || !slices.ContainsFunc(saved.Reports, func(r agent.ReportArchive) bool { return reflect.DeepEqual(r, a) }) {
				t.Fatalf("A's receipt changed: %v", err)
			}
			t.Run("lost_A_source_blocks_new_CAS", func(t *testing.T) {
				f.ID, f.ReproductionSteps = "A", []string{"different A revision"}
				revised := postMaskFinding(t, s, id, f)
				if revised.ID == a.ID {
					t.Fatal("A source did not change")
				}
				before, err := s.store.Load(id)
				if err != nil {
					t.Fatal(err)
				}
				objects := func() []string {
					names, err := filepath.Glob(filepath.Join(root, "artifacts", "*"))
					if err != nil || len(names) == 0 {
						t.Fatalf("list CAS objects: %v", err)
					}
					return names
				}
				prior := objects()
				f.ID, f.ReproductionSteps = "C", []string{"C cites prior value: " + id}
				request(t, s.Handler(), "POST", "/api/runs/"+id+"/findings", f, 200)
				after, err := s.store.Load(id)
				if err != nil || !slices.ContainsFunc(after.Findings, func(f agent.Finding) bool { return f.ID == "C" }) || !reflect.DeepEqual(before.Reports, after.Reports) || !slices.Equal(prior, objects()) {
					t.Fatalf("unverifiable A published a new receipt or CAS object, or discarded the business finding: %v", err)
				}
			})
		})
	}
}
