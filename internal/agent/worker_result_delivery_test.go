package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Pure snapshot fixtures have no Store or CAS. Production receipts always use
// the verified file predicate as well as pending state.
func reportDeliveryIncomplete(s *Snapshot) bool {
	return reportDeliveryPending(s) || waitingForChildReports(s.Run) || needsReportDelivery(s) && len(pendingReportDocuments(s)) != 0
}

func newChildReport(parent string, w AgentWorker, child *Snapshot, cleanup string) ChildReport {
	return makeChildReport(parent, w, child, cleanup, reportDeliveryIncomplete(child))
}

func (a *Agent) reportFilesComplete(s *Snapshot) bool {
	return a.store.ReportFilesComplete(s)
}

func reportWorkerFixture(t *testing.T, backend string, translation func(*Agent, *Store, string, int, ModelRequest) error) (*Agent, *Store, string, AgentWorker, *atomic.Int32) {
	t.Helper()
	store, _ := u7Store(t, backend)
	return reportWorkerFixtureInStore(t, store, translation)
}

func reportWorkerFixtureInStore(t *testing.T, store *Store, translation func(*Agent, *Store, string, int, ModelRequest) error, legacyPause ...bool) (*Agent, *Store, string, AgentWorker, *atomic.Int32) {
	t.Helper()
	return reportWorkerScenario(t, store, translation, len(legacyPause) == 0 || legacyPause[0], false)
}

func reportWorkerScenario(t *testing.T, store *Store, translation func(*Agent, *Store, string, int, ModelRequest) error, legacy, withRemaining bool) (*Agent, *Store, string, AgentWorker, *atomic.Int32) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "proof.txt")
	const marker = "report-worker-proof"
	if err := os.WriteFile(path, []byte(marker), 0600); err != nil {
		t.Fatal(err)
	}
	var a *Agent
	var parentID string
	calls := &atomic.Int32{}
	provider := settlementProviderFunc(func(_ context.Context, request ModelRequest) (ModelResponse, error) {
		n := int(calls.Add(1))
		switch n {
		case 1:
			args, _ := json.Marshal(map[string]string{"path": path})
			return ModelResponse{ToolCalls: []ToolCall{{ID: "read-proof", Name: "read", Arguments: string(args)}}}, nil
		case 2:
			var result ToolResult
			if err := json.Unmarshal([]byte(lastConversationMessage(request).Content), &result); err != nil {
				return ModelResponse{}, err
			}
			claim := Result{Status: "success", Summary: "文件已经返回固定验证标记；保留本次读取的原始来源，双语文件报告尚待交付。", EvidenceIDs: []string{result.EvidenceID}, Answers: []Answer{{Kind: "marker", Value: marker, EvidenceIDs: []string{result.EvidenceID}}}}
			if withRemaining {
				claim.Remaining = []RemainingWork{{ID: "review-notes", Goal: "Review the separate notes", NextAction: "Read the notes", EvidenceIDs: []string{result.EvidenceID}}}
			}
			raw, _ := json.Marshal(map[string]any{"trace_result": claim})
			return ModelResponse{Content: string(raw)}, nil
		default:
			if len(request.Tools) != 0 {
				return ModelResponse{}, fmt.Errorf("translation exposed execution tools")
			}
			if translation != nil {
				if err := translation(a, store, parentID, n, request); err != nil {
					return ModelResponse{}, err
				}
			}
			if n == 3 && legacy {
				// Seed a legacy delivery pause to retain the recovery/settlement
				// boundary fixtures. New missing translations continue in pi.
				parent, err := store.Load(parentID)
				if err != nil {
					return ModelResponse{}, err
				}
				if _, err := store.Update(parent.Workers[0].RunID, func(s *Snapshot) error {
					s.Run.Status, s.Run.PauseReason = StatusPaused, "report_translation_missing"
					return nil
				}); err != nil {
					return ModelResponse{}, err
				}
				return ModelResponse{Content: "English translation remains pending."}, nil
			}
			if n == 3 {
				return ModelResponse{Content: "English translation remains pending."}, nil
			}
			return u7TranslationResponse(request)
		}
	})
	var err error
	a, err = New(store, provider, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.StopWorkers(context.Background()); a.CloseMCP() })
	a.SetRequireVerifiedCompletion(true)
	parent, err := a.CreateConfigured("Read the marker and deliver substantive Chinese and English file reports.", RunConfiguration{ReportPolicy: "all"})
	if err != nil {
		t.Fatal(err)
	}
	parentID = parent.Run.ID
	if _, err = a.SetPlan(parentID, []PlanTask{{ID: "work", Goal: "Read " + path, SuccessContains: marker}, {ID: "next", Goal: "Consume the verified marker", Dependencies: []string{"work"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Update(parentID, func(s *Snapshot) error { s.Run.Status = StatusRunning; s.Plan.Capacity = 2; return nil }); err != nil {
		t.Fatal(err)
	}
	w, err := a.DispatchTask(context.Background(), parentID, "work")
	if err != nil {
		t.Fatal(err)
	}
	parent, err = waitAllTestWorkers(a, context.Background(), parentID, 10)
	wantReason := "report_delivery_no_progress"
	if legacy {
		wantReason = "report_translation_missing"
	}
	if err != nil || calls.Load() != 3 || parent.Plan.Tasks[0].Status != "verified" || parent.Workers[0].Status != "paused" || parent.Workers[0].CleanupStatus != "completed" || !hasString(parent.Plan.Frontier, "next") {
		t.Fatalf("report pause blocked business settlement: %+v workers=%+v calls=%d err=%v", parent.Plan, parent.Workers, calls.Load(), err)
	}
	child, err := store.Load(w.RunID)
	if err != nil || child.Result.Status != "success" || child.Run.PauseReason != wantReason || !reportDeliveryPending(&child) || !reportBusinessSettled(parentID, parent.Workers[0], &child) {
		t.Fatalf("missing durable report/business split: run=%+v result=%+v err=%v", child.Run, child.Result, err)
	}
	return a, store, parentID, parent.Workers[0], calls
}

func TestWorkerReportNoProgressRequiresExplicitResume(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			store, _ := u7Store(t, backend)
			a, _, id, worker, calls := reportWorkerFixtureInStore(t, store, nil, false)
			for i := 0; i < 2; i++ {
				if err := a.resumePausedWorkers(context.Background(), id); err != nil {
					t.Fatal(err)
				}
			}
			if a.HasActiveWorkers() || calls.Load() != 3 {
				t.Fatal("a blocked report resumed without an explicit request")
			}
			if _, err := a.ResumeWorker(context.Background(), id, worker.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := waitAllTestWorkers(a, context.Background(), id, 10); err != nil {
				t.Fatal(err)
			}
			child, err := store.Load(worker.RunID)
			if err != nil || calls.Load() != 4 || len(child.Actions) != 1 || child.Actions[0].CallID != "read-proof" || child.Run.PauseReason != "" || child.Run.Budget != (Budget{}) {
				t.Fatalf("explicit report repair replayed work, paused or added a hidden budget: %+v %v", child.Run, err)
			}
		})
	}
}

func TestWorkerReportHistoricalFailedResume(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, change := range []string{"intact", "unknown_cleanup", "source_changed"} {
			t.Run(backend+"/"+change, func(t *testing.T) {
				a, store, id, w, calls := reportWorkerFixture(t, backend, nil)
				before, err := store.Update(w.RunID, func(s *Snapshot) error {
					s.Run.Status, s.Run.PauseReason, s.Run.Error = StatusFailed, "", "model stopped with reason: length"
					s.WorkerSettlement.RunError = s.Run.Error
					s.WorkerSettlement.ReportDeliveryPending = false // Historical projection masked pending on failed runs.
					if change == "unknown_cleanup" {
						s.WorkerSettlement.CleanupStatus = "unknown"
					}
					if change == "source_changed" {
						s.Run.Goal += " changed"
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				_, err = store.Update(id, func(s *Snapshot) error {
					s.Plan.Tasks[0].Status, s.Workers[0].Status = "failed", "failed"
					if change == "unknown_cleanup" {
						s.Workers[0].CleanupStatus = "unknown"
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				_, err = a.ResumeWorker(context.Background(), id, w.ID)
				if (err == nil) != (change == "intact") {
					t.Fatalf("explicit report admission: %v", err)
				}
				parent, err := waitAllTestWorkers(a, context.Background(), id, 10)
				after, loadErr := store.Load(w.RunID)
				if err != nil || loadErr != nil || len(after.Actions) != 1 || valueHash(before.WorkerSettlement) != valueHash(after.WorkerSettlement) || w.Visit != parent.Workers[0].Visit {
					t.Fatalf("historical repair changed business visit/cleanup/action: %+v %v/%v", after.WorkerSettlement, err, loadErr)
				}
				if change == "intact" {
					if parent.Plan.Tasks[0].Status != "verified" || !hasString(parent.Plan.Frontier, "next") || calls.Load() != 4 || after.Result.Status != "success" || after.Run.Status != StatusCompleted || reportDeliveryPending(&after) || !store.ReportFilesComplete(&after) || workerBusinessSourceHash(&after) != before.WorkerSettlement.BusinessSourceHash {
						t.Fatal("historical delivery did not complete from its original business source")
					}
				} else if calls.Load() != 3 || !reportDeliveryPending(&after) || change == "unknown_cleanup" && parent.Workers[0].CleanupStatus != "unknown" {
					t.Fatal("unverified repair changed a blocked report or its unknown cleanup")
				}
			})
		}
	}
}

func TestWorkerResultDeliveryBeforeTranslationAndResumption(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			fixtureStore, _ := u7Store(t, backend)
			var earlyHash atomic.Pointer[string]
			a, store, id, w, calls := reportWorkerScenario(t, fixtureStore, func(a *Agent, store *Store, id string, n int, request ModelRequest) error {
				parent, err := store.Load(id)
				if err != nil {
					return err
				}
				if n == 3 {
					if len(parent.ChildReports) != 1 || len(parent.WorkerMessages) != 1 || parent.Plan.Tasks[0].Status != "running" || occupiedWorkerSlots(&parent) != 1 {
						return fmt.Errorf("early result released active executor: %+v %+v", parent.Plan, parent.Workers)
					}
					r := parent.ChildReports[0]
					if !r.SettlementPending || !r.DeliveryPending || r.CleanupStatus != "pending" || r.ResultStatus != "success" || len(r.Answers) == 0 || !r.Answers[0].Verified || r.Answers[0].Value != "report-worker-proof" {
						return fmt.Errorf("early receipt lost verified answer or delivery boundary: %+v", r)
					}
					if len(r.Remaining) != 1 || r.Remaining[0].ID != "review-notes" || r.Remaining[0].NextAction != "Read the notes" || len(r.Remaining[0].EvidenceIDs) != 1 || !hasString(r.EvidenceIDs, r.Remaining[0].EvidenceIDs[0]) || hasString(parent.Plan.Frontier, "next") || parent.Run.Status == StatusCompleted {
						return fmt.Errorf("early remaining missing or dependency released: %+v, frontier=%v", r, parent.Plan.Frontier)
					}
					earlyHash.Store(&r.SourceHash)
					publisher := *a
					publisher.workerRunID, publisher.workerVisit = r.SourceRunID, r.Visit
					if err := publisher.publishWorkerResult(r.SourceRunID); err != nil {
						return err
					}
					parent, err = store.Load(id)
					if err != nil || len(parent.ChildReports) != 1 || len(parent.WorkerMessages) != 1 {
						return fmt.Errorf("same business source duplicated early receipt: %v", err)
					}
					rows, err := store.ChildReports(id)
					if err != nil || len(rows) != 1 || rows[0].SourceStatus != "available" || rows[0].SourceHash != r.SourceHash {
						return fmt.Errorf("translation telemetry invalidated business source: %+v %v", rows, err)
					}
					v := rows[0].Timings
					if v == nil || v.LastObservationToEarlyReceipt == nil || v.EarlyReceiptToReportRequest == nil || !v.LastObservationToEarlyReceipt.To.Equal(v.EarlyReceiptToReportRequest.From) || !v.EarlyReceiptToReportRequest.To.Equal(request.CreatedAt) {
						return fmt.Errorf("live early receipt does not reach the archived report request: %+v", v)
					}
					if v.ReportRequestToArchive != nil || v.ArchiveToSettlementObserved != nil || v.SettlementObservedToParent != nil || v.ParentSettlementToDependentClaim != nil {
						return fmt.Errorf("report still running but projection includes a later stage: %+v", v)
					}
					saved, err := store.Load(id)
					if err != nil {
						return err
					}
					if len(saved.ChildReports) != 1 || saved.ChildReports[0].Timings != nil || workerContextHash(saved.ChildReports[0]) != workerContextHash(r) {
						return fmt.Errorf("live timing projection rewrote the fixed early receipt")
					}
					return a.DeliverWorkerMessages(id)
				}
				if n != 4 || parent.Plan.Tasks[0].Status != "verified" || parent.Plan.Tasks[1].Status != "running" || parent.Workers[0].Status != "paused" || !parent.Plan.Tasks[0].LeaseUntil.IsZero() || occupiedWorkerSlots(&parent) != 1 {
					return fmt.Errorf("report resume revoked dependency or released capacity: %+v %+v", parent.Plan, parent.Workers)
				}
				if parent.Workers[0].CleanupStatus != "completed" || parent.Workers[0].SettledVisit == nil || *parent.Workers[0].SettledVisit != parent.Workers[0].Visit {
					return fmt.Errorf("report delivery reacquired business resources: %+v", parent.Workers[0])
				}
				_, err = a.QueueMessage(parent.Workers[0].RunID, "follow_up", "Keep this input for a later business visit.")
				return err
			}, true, true)
			_, err := store.Update(id, func(s *Snapshot) error {
				s.Run.Status = StatusCompleted
				_, err := a.deferForChildReportDelivery(s)
				return err
			})
			parent, _ := store.Load(id)
			if err != nil || parent.Run.Status != StatusPaused || parent.Run.PauseReason != "child_report_delivery_pending" {
				t.Fatalf("parent claimed full delivery: %+v %v", parent.Run, err)
			}
			if _, err = store.Update(id, func(s *Snapshot) error { s.Run.Status = StatusRunning; s.Run.PauseReason = ""; return nil }); err != nil {
				t.Fatal(err)
			}
			if _, err = a.ClaimTask(id, "next", "consumer", 30); err != nil {
				t.Fatal(err)
			}
			if _, err = a.ResumeWorker(context.Background(), id, w.ID); err != nil {
				t.Fatal(err)
			}
			parent, err = waitAllTestWorkers(a, context.Background(), id, 10)
			child, childErr := store.Load(w.RunID)
			if err != nil || childErr != nil || calls.Load() != 4 || child.Run.Status != StatusCompleted || reportDeliveryPending(&child) || len(child.Actions) != 1 || parent.Plan.Tasks[0].Status != "verified" || parent.Plan.Tasks[1].Status != "running" || len(child.Mailbox) != 1 || !child.Mailbox[0].Pending() {
				t.Fatalf("report continuation replayed or consumed business input: parent=%+v child=%+v calls=%d err=%v/%v", parent.Plan, child.Run, calls.Load(), err, childErr)
			}
			if hash := earlyHash.Load(); hash == nil || *hash == "" || workerBusinessSourceHash(&child) != *hash || len(child.Result.Remaining) != 1 || child.Result.Remaining[0].ID != "review-notes" {
				t.Fatal("report-only resume changed the early business source or lost remaining work")
			}
			if !a.reportFilesComplete(&child) {
				t.Fatal("substantive bilingual CAS files remain incomplete")
			}
			_, err = store.Update(id, func(s *Snapshot) error {
				if pending := a.pendingChildReportDeliveryLocked(s, map[string]bool{}); len(pending) != 0 {
					return fmt.Errorf("delivery did not clear: %v", pending)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWorkerReportBusinessSettlementInvalidation(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, change := range []string{"evidence", "cleanup", "uncertain", "scope", "visit", "requirements", "cancel", "delivery_exit"} {
			t.Run(backend+"/"+change, func(t *testing.T) {
				a, store, id, w, calls := reportWorkerFixture(t, backend, nil)
				if _, err := a.ClaimTask(id, "next", "consumer", 30); err != nil {
					t.Fatal(err)
				}
				if change == "visit" || change == "requirements" {
					_, err := store.Update(id, func(s *Snapshot) error {
						if change == "visit" {
							s.Workers[0].Visit++
						} else {
							s.Plan.Tasks[0].Requirements = []VerificationRequirement{taskRequirement("new-check")}
						}
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
				} else {
					_, err := store.Update(w.RunID, func(s *Snapshot) error {
						switch change {
						case "evidence":
							s.Evidence[0].Content += " changed"
						case "cleanup":
							s.Actions[0].ResourceCleanupError = "cleanup not observed"
						case "uncertain":
							s.Actions = append(s.Actions, Action{RequestID: "unresolved", CallID: "uncertain", Adapter: "builtin", Status: "uncertain"})
						case "scope":
							s.WorkerContext.EvidenceScope = &EvidenceScope{ObjectID: "other", Version: "v2"}
						case "cancel":
							s.Run.Status = StatusCancelled
						case "delivery_exit":
							s.Run.Status, s.Run.PauseReason, s.ReportDelivery.Pending = StatusRunning, "", false
						}
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
				}
				parent, err := store.Load(id)
				if err != nil || taskDone(parent.Plan.Tasks[0]) || parent.Plan.Tasks[1].Status != "uncertain" || calls.Load() != 3 {
					t.Fatalf("invalid source kept dependency or replayed: %+v calls=%d err=%v", parent.Plan, calls.Load(), err)
				}
				rows, err := store.ChildReports(id)
				if err != nil || len(rows) < 2 || change != "requirements" && rows[0].SourceStatus == "available" {
					t.Fatalf("stale receipt presented as current: %+v %v", rows, err)
				}
				for _, r := range rows {
					if r.SourceStatus != "available" && r.Timings != nil {
						t.Fatalf("%s receipt retained live timings on %s: %+v", r.SourceStatus, change, r.Timings)
					}
				}
			})
		}
	}
}

func TestWorkerReportResumeCrashRecovery(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, id, w, calls := reportWorkerFixture(t, backend, nil)
			child, _ := store.Load(w.RunID)
			unlock, err := store.AcquireRunLock(w.RunID)
			if err != nil {
				t.Fatal(err)
			}
			ctx, release, resumed, err := a.prepareWorkerResume(context.Background(), child)
			if err != nil {
				unlock()
				t.Fatal(err)
			}
			release()
			unlock()
			parent, _ := store.Load(id)
			if !workerReportOnly(ctx) || parent.Plan.Tasks[0].Status != "verified" || occupiedWorkerSlots(&parent) != 0 || resumed.Visit != w.Visit || !parent.Plan.Tasks[0].LeaseUntil.IsZero() {
				t.Fatalf("report admission changed business visit or capacity: %+v %+v", parent.Plan, parent.Workers)
			}
			parent, err = a.RecoverWorkers(id)
			after, loadErr := store.Load(w.RunID)
			if err != nil || loadErr != nil || parent.Plan.Tasks[0].Status != "verified" || parent.Workers[0].CleanupStatus != "completed" || valueHash(after.WorkerSettlement) != valueHash(child.WorkerSettlement) || occupiedWorkerSlots(&parent) != 0 || calls.Load() != 3 {
				t.Fatalf("idle report recovery rewrote cleanup or replayed: %+v %+v err=%v/%v", parent.Plan, parent.Workers, err, loadErr)
			}
		})
	}
}

func TestWorkerReportFilesRequireCurrentSourceAndCAS(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, id, w, calls := reportWorkerFixture(t, backend, nil)
			if _, err := a.ResumeWorker(context.Background(), id, w.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := waitAllTestWorkers(a, context.Background(), id, 10); err != nil {
				t.Fatal(err)
			}
			child, _ := store.Load(w.RunID)
			if !a.reportFilesComplete(&child) {
				t.Fatal("complete files rejected")
			}
			selected := preferredReport(child)
			if selected == nil || len(selected.Files) != 2 {
				t.Fatal("missing report files")
			}
			file := filepath.Join(store.root, "artifacts", selected.Files[1].Hash)
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			if !a.storedChildReport(id, w, &child, w.CleanupStatus).DeliveryPending {
				t.Fatal("settled child receipt ignored missing CAS bytes")
			}
			if _, err := a.ResumeWorker(context.Background(), id, w.ID); err != nil {
				t.Fatal(err)
			}
			parent, err := waitAllTestWorkers(a, context.Background(), id, 10)
			after, loadErr := store.Load(w.RunID)
			if err != nil || loadErr != nil || !a.reportFilesComplete(&after) || calls.Load() != 4 || parent.Workers[0].Visit != w.Visit || valueHash(after.WorkerSettlement) != valueHash(child.WorkerSettlement) || valueHash(after.Reports) != valueHash(child.Reports) || len(after.Actions) != len(child.Actions) {
				t.Fatalf("fixed CAS repair rewrote receipts or opened execution: %v/%v", err, loadErr)
			}
			if err := os.WriteFile(file, []byte("tampered report"), 0600); err != nil {
				t.Fatal(err)
			}
			if a.reportFilesComplete(&child) {
				t.Fatal("corrupt English CAS file accepted")
			}
			if _, err := a.ResumeWorker(context.Background(), id, w.ID); err == nil || calls.Load() != 4 {
				t.Fatal("corrupt fixed file entered translation instead of remaining pending")
			}
			child.Run.Goal += " changed source version"
			if a.reportFilesComplete(&child) {
				t.Fatal("old report accepted for a new source version")
			}
			_, err = store.Update(id, func(s *Snapshot) error {
				pending := a.pendingChildReportDeliveryLocked(s, map[string]bool{})
				if len(pending) == 0 || !strings.Contains(pending[0], w.ID) {
					return fmt.Errorf("missing CAS delivery gate: %v", pending)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Force the durable interleaving: the new child cleanup receipt has committed,
// but the parent still owns the running report visit and a running dependent.
func TestWorkerReportReceiptCommitGapKeepsDependency(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, change := range []string{"unchanged", "missing_continuity", "changed_source", "wrong_visit", "current_error"} {
			t.Run(backend+"/"+change, func(t *testing.T) {
				a, store, id, w, calls := reportWorkerFixture(t, backend, nil)
				if _, err := a.ClaimTask(id, "next", "consumer", 30); err != nil {
					t.Fatal(err)
				}
				// A paused report visit can retain a provider/bridge interruption
				// while its business proof and actual cleanup are both valid. The
				// next successful visit must not inherit that visit's RunError.
				_, err := store.Update(w.RunID, func(s *Snapshot) error {
					s.WorkerSettlement.RunError = "previous report delivery interrupted"
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				// Historical snapshots used a fresh execution lease and visit for
				// translation. New report admission intentionally never writes this.
				resumed := w
				resumed.Visit++
				resumed.Status, resumed.CleanupStatus = "running", "pending"
				_, err = store.Update(id, func(s *Snapshot) error {
					s.Workers[0] = resumed
					s.Plan.Tasks[0].LeaseUntil = time.Now().Add(30 * time.Second)
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				_, err = store.Update(w.RunID, func(s *Snapshot) error {
					body := u7Text
					for _, c := range reportCandidates(s) {
						if c.source.Kind == "final" {
							body.SourceDigest = c.digest()
						}
					}
					raw, _ := json.Marshal(map[string]any{"trace_report": body})
					s.Messages = append(s.Messages, Message{Role: "assistant", ReportOnly: true, Content: string(raw)})
					s.Run.Status, s.Run.PauseReason = StatusCompleted, ""
					if continueForReport(s) {
						return fmt.Errorf("fixture report did not complete")
					}
					previous := w.Visit
					// Match runChildOperation: each visit produces a fresh lifecycle
					// receipt; only the source hash/continuation identity carry over.
					receipt := WorkerSettlement{ParentRunID: id, TaskID: resumed.TaskID, WorkerID: resumed.ID, RunID: resumed.RunID, Visit: resumed.Visit, CleanupStatus: "completed", CleanupVersion: 1, BusinessSourceHash: s.WorkerSettlement.BusinessSourceHash, BusinessContinuationVisit: &previous, ObservedAt: time.Now().UTC()}
					if change == "missing_continuity" {
						receipt.BusinessContinuationVisit = nil
					}
					if change == "wrong_visit" {
						receipt.Visit++
					}
					if change == "changed_source" {
						s.Run.Goal += " new business source"
					}
					if change == "current_error" {
						receipt.RunError = "current report visit failed"
					}
					s.WorkerSettlement = &receipt
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				if change == "current_error" {
					parent, err := a.RecoverWorkers(id)
					if err != nil || parent.Plan.Tasks[0].Status != "failed" || parent.Plan.Tasks[1].Status != "uncertain" || calls.Load() != 3 {
						t.Fatalf("current visit failure was hidden: %+v err=%v", parent.Plan, err)
					}
					return
				}
				parent, err := store.Load(id)
				if err != nil {
					t.Fatal(err)
				}
				if change != "unchanged" {
					if taskDone(parent.Plan.Tasks[0]) || parent.Plan.Tasks[1].Status != "uncertain" {
						t.Fatal("invalid continuation preserved dependency")
					}
					return
				}
				if parent.Plan.Tasks[0].Status != "verified" || parent.Plan.Tasks[1].Status != "running" || occupiedWorkerSlots(&parent) != 2 || calls.Load() != 3 {
					t.Fatalf("receipt commit gap revoked dependency: %+v %+v", parent.Plan, parent.Workers)
				}
				parent, err = a.RecoverWorkers(id)
				if err != nil || parent.Plan.Tasks[0].Status != "verified" || parent.Plan.Tasks[1].Status != "running" || parent.Workers[0].Status != "completed" || occupiedWorkerSlots(&parent) != 1 || calls.Load() != 3 {
					t.Fatalf("receipt recovery replayed or revoked: %+v %+v err=%v", parent.Plan, parent.Workers, err)
				}
			})
		}
	}
}
