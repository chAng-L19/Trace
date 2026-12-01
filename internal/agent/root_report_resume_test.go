package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func completedReportChild(t *testing.T, backend string) (*Agent, *Store, string, AgentWorker, Snapshot) {
	t.Helper()
	a, store, id, w, _ := reportWorkerFixture(t, backend, nil)
	if _, err := a.ResumeWorker(context.Background(), id, w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := waitAllTestWorkers(a, context.Background(), id, 10); err != nil {
		t.Fatal(err)
	}
	child, err := store.Load(w.RunID)
	if err != nil || !store.ReportFilesComplete(&child) {
		t.Fatalf("child report incomplete: %v", err)
	}
	return a, store, id, w, child
}

func rootReportClaim(t *testing.T, a *Agent, id string, complete bool) Snapshot {
	t.Helper()
	s, err := a.store.Update(id, func(s *Snapshot) error {
		if len(s.Plan.Tasks) > 1 {
			s.Plan.Tasks = s.Plan.Tasks[:1]
		}
		resultValidationSource(t, s, "root-proof", "read", "builtin", "root observation")
		body := u7Text
		if !complete {
			body.En = ""
		}
		resultValidationClaim(t, s, Result{Status: "success", Summary: "Root observation retained", EvidenceIDs: []string{"root-proof"}, Report: &body})
		if complete {
			_, err := a.deferForChildReportDelivery(s)
			return err
		}
		if !continueForReport(s) {
			t.Fatal("root missing-language fixture did not require report")
		}
		pauseReportDelivery(s, "report_delivery_error", "translation interrupted")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRootReportResumeChecksDescendantFiles(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, id, _, child := completedReportChild(t, backend)
			before := rootReportClaim(t, a, id, false)
			source := workerBusinessSourceHash(&before)
			missing := child.Reports[len(child.Reports)-1].Files[1]
			if err := os.Remove(filepath.Join(store.root, "artifacts", missing.Hash)); err != nil {
				t.Fatal(err)
			}
			if _, err := a.QueueMessage(id, "steer", "QUEUED ROOT WORK"); err != nil {
				t.Fatal(err)
			}
			calls := 0
			a.provider = settlementProviderFunc(func(_ context.Context, r ModelRequest) (ModelResponse, error) {
				calls++
				if r.Purpose != "report_delivery" || len(r.Tools) != 0 {
					t.Fatal("report continuation started business")
				}
				return u7TranslationResponse(r)
			})
			after, err := a.Run(context.Background(), id)
			if err != nil || after.Run.Status != StatusPaused || after.Run.PauseReason != "child_report_delivery_pending" || reportDeliveryPending(&after) || after.Result.Status != "success" || workerBusinessSourceHash(&after) != source || calls != 1 || !after.HasPendingInput() {
				t.Fatalf("missing descendant file bypassed delivery: %+v calls=%d err=%v", after.Run, calls, err)
			}
			if ok, err := store.RepairReportFiles(child.Run.ID); err != nil || !ok {
				t.Fatalf("pinned child repair: %v", err)
			}
			after, err = a.Run(context.Background(), id)
			if err != nil || after.Run.Status != StatusCompleted || calls != 1 || !after.HasPendingInput() {
				t.Fatalf("repaired child opened business: %+v calls=%d err=%v", after.Run, calls, err)
			}
		})
	}
}

func TestRootChildReportResumePreservesQueueUntilSeparateRun(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, kind := range []string{"steer", "follow_up"} {
			t.Run(backend+"/"+kind, func(t *testing.T) {
				a, store, id, w, _ := reportWorkerFixture(t, backend, nil)
				if _, err := store.Update(id, func(s *Snapshot) error {
					if len(s.Requests) == 0 {
						s.Requests = append(s.Requests, ModelRequest{ID: "prior-root-turn", Messages: []Message{{Role: "user", Content: s.Run.Goal}}, PromptHash: s.Run.PromptHash})
						addEvent(s, "model_request", "prior root turn", map[string]string{"request_id": "prior-root-turn"})
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				root := rootReportClaim(t, a, id, true)
				if root.Run.PauseReason != "child_report_delivery_pending" {
					t.Fatalf("fixture: %+v", root.Run)
				}
				if _, err := a.QueueMessage(id, kind, "QUEUED ROOT WORK"); err != nil {
					t.Fatal(err)
				}
				original := a.provider
				calls := 0
				a.provider = settlementProviderFunc(func(_ context.Context, r ModelRequest) (ModelResponse, error) {
					calls++
					t.Fatal("child-only wait called model")
					return ModelResponse{}, nil
				})
				waiting, err := a.Run(context.Background(), id)
				if err != nil || waiting.Run.PauseReason != "child_report_delivery_pending" || calls != 0 || !waiting.HasPendingInput() {
					t.Fatalf("pending child consumed input: %+v err=%v", waiting.Run, err)
				}
				a.provider = original
				if _, err := a.ResumeWorker(context.Background(), id, w.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := waitAllTestWorkers(a, context.Background(), id, 10); err != nil {
					t.Fatal(err)
				}
				a.provider = settlementProviderFunc(func(_ context.Context, r ModelRequest) (ModelResponse, error) {
					calls++
					if r.Purpose == "report_delivery" || len(r.Tools) == 0 {
						t.Fatalf("separate queued turn has report-only capabilities: purpose=%q tools=%d call=%d", r.Purpose, len(r.Tools), calls)
					}
					seen := false
					for _, m := range r.Messages {
						seen = seen || m.Role == "user" && strings.Contains(m.Content, "QUEUED ROOT WORK")
					}
					if !seen {
						t.Fatal("queued input missing from request")
					}
					raw, _ := json.Marshal(map[string]any{"trace_result": Result{Status: "success", Summary: "Separate queued request processed", EvidenceIDs: []string{"root-proof"}, Report: &u7Text}})
					return ModelResponse{Content: string(raw)}, nil
				})
				complete, err := a.Run(context.Background(), id)
				if err != nil || complete.Run.Status != StatusCompleted || calls != 0 || !complete.HasPendingInput() {
					t.Fatalf("report completion consumed queue: %+v calls=%d err=%v", complete.Run, calls, err)
				}
				final, err := a.Run(context.Background(), id)
				if err != nil || final.Run.Status != StatusCompleted || calls != 1 || final.HasPendingInput() {
					t.Fatalf("explicit queued continuation failed: %+v calls=%d err=%v", final.Run, calls, err)
				}
				messages := 0
				for _, m := range final.Messages {
					if m.Role == "user" && m.Content == "QUEUED ROOT WORK" {
						messages++
					}
				}
				if messages != 1 || len(final.Actions) != 1 {
					t.Fatalf("queued turn duplicated input or source action: messages=%d actions=%d", messages, len(final.Actions))
				}
				if _, err := a.Run(context.Background(), id); err == nil {
					t.Fatal("completed run without pending input restarted")
				}
			})
		}
	}
}

func TestRootReportResumeValidatesOwnFilesBeforeCompletion(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, damage := range []string{"missing", "corrupt"} {
			t.Run(backend+"/"+damage, func(t *testing.T) {
				a, store := newTestAgent(t, MockProvider{})
				if backend == "sqlite" {
					var err error
					store, _ = u7Store(t, backend)
					a, err = New(store, MockProvider{}, "")
					if err != nil {
						t.Fatal(err)
					}
				}
				created, err := a.Create("Retain a saved report")
				if err != nil {
					t.Fatal(err)
				}
				before := rootReportClaim(t, a, created.Run.ID, true)
				if len(before.Reports) == 0 {
					t.Fatal("fixture did not archive report")
				}
				receipt := before.Reports[len(before.Reports)-1]
				ref := receipt.Files[1]
				path := filepath.Join(store.root, "artifacts", ref.Hash)
				if _, err := store.Update(created.Run.ID, func(s *Snapshot) error {
					pauseReportDelivery(s, "report_delivery_error", "interrupted with saved report files")
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				badBytes := bytes.Repeat([]byte{0xa5}, int(ref.Bytes))
				if damage == "missing" {
					err = os.Remove(path)
				} else {
					err = os.WriteFile(path, badBytes, 0600)
				}
				if err != nil {
					t.Fatal(err)
				}
				calls := 0
				a.provider = settlementProviderFunc(func(context.Context, ModelRequest) (ModelResponse, error) {
					calls++
					t.Fatal("file repair requested model")
					return ModelResponse{}, nil
				})
				after, err := a.Run(context.Background(), created.Run.ID)
				wantBeforeRepair := StatusCompleted
				if damage == "corrupt" {
					wantBeforeRepair = StatusPaused
				}
				if err != nil || after.Run.Status != wantBeforeRepair || after.Result.Status != "success" || calls != 0 || valueHash(after.Reports) != valueHash(before.Reports) {
					t.Fatalf("damaged report completed or lost business: %+v err=%v", after.Run, err)
				}
				content, readErr := os.ReadFile(path)
				if readErr != nil || damage == "missing" && promptHash(string(content)) != ref.Hash || damage == "corrupt" && !bytes.Equal(content, badBytes) {
					t.Fatalf("resume did not verify repair or overwrote corrupt bytes: %v", readErr)
				}
				repaired, err := store.RepairReportFiles(created.Run.ID)
				if err != nil || repaired != (damage == "missing") {
					t.Fatalf("repair outcome: %t %v", repaired, err)
				}
				if damage == "missing" {
					return
				}
				after, err = a.Run(context.Background(), created.Run.ID)
				want := StatusCompleted
				if damage == "corrupt" {
					want = StatusPaused
				}
				if err != nil || after.Run.Status != want || calls != 0 {
					t.Fatalf("file repair resume: %+v err=%v", after.Run, err)
				}
				content, err = os.ReadFile(path)
				if err != nil || !bytes.Equal(content, badBytes) {
					t.Fatalf("repair or second resume rewrote damaged object: %v", err)
				}
			})
		}
	}
}
