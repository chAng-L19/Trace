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

func TestChildReportIncompleteRetainsActionSources(t *testing.T) {
	worker := AgentWorker{ID: "worker", RunID: "child", TaskID: "stage", Visit: 2}
	child := Snapshot{Run: Run{ID: "child", ParentRunID: "parent", ParentTaskID: "stage", Status: StatusCompleted}, Result: Result{
		Status: "incomplete", Summary: "first document indexed", SupportingEvidenceIDs: []string{"support"}, ArtifactEvidenceIDs: []string{"artifact"},
		Remaining: []RemainingWork{{ID: "second", Goal: "index the second document", NextAction: "inspect the index"}},
	}}
	for i := 0; i < workerObservationPageSize+1; i++ {
		child.Actions = append(child.Actions, Action{RequestID: "req", CallID: fmt.Sprint(i), Status: "completed", Result: &ToolResult{Stdout: "private action body"}})
	}
	last := &child.Actions[len(child.Actions)-1]
	last.Result.EvidenceID, last.Result.WorkerOutcomeUncertain = "ev-local", true
	child.Actions = append(child.Actions, Action{RequestID: "req2", CallID: "pending", Status: "uncertain"})
	for _, cleanup := range []string{"pending", "completed"} {
		t.Run(cleanup, func(t *testing.T) {
			r := makeChildReport("parent", worker, &child, cleanup, false)
			if r.SourceRunID != "child" || r.Visit != 2 || r.RunStatus != StatusCompleted || r.ResultStatus != "incomplete" || r.AnswerCount != 0 || len(r.EvidenceIDs) != 0 || r.Summary != child.Result.Summary || r.CleanupStatus != cleanup || len(r.Remaining) != 1 || r.Remaining[0].NextAction != "inspect the index" {
				t.Fatalf("partial receipt: %+v", r)
			}
			refs := r.RecentActionRefs
			if r.SourceActionCount == nil || *r.SourceActionCount != len(child.Actions) || len(refs) != workerObservationPageSize || refs[0].CallID != "2" {
				t.Fatalf("wrong ledger window: %+v", r)
			}
			saved, pending := refs[len(refs)-2], refs[len(refs)-1]
			if saved.RequestID != "req" || saved.CallID != fmt.Sprint(workerObservationPageSize) || saved.EvidenceID != "ev-local" || !saved.HasSavedResult || !saved.OutcomeUncertain || pending.RequestID != "req2" || pending.CallID != "pending" || pending.HasSavedResult || !pending.OutcomeUncertain {
				t.Fatalf("source status changed: %+v", refs)
			}
			parent := Snapshot{Run: Run{ID: "parent"}, Workers: []AgentWorker{worker}, ChildReports: []ChildReport{r}}
			view := ChildReportReceipts(parent, 1)[0]
			if !view.Current || view.SourceStatus != "not_checked" || !hasString(view.SupportingEvidenceIDs, "support") || !hasString(view.ArtifactEvidenceIDs, "artifact") {
				t.Fatalf("receipt-only projection: %+v", view)
			}
			var body strings.Builder
			writeChildReports(&body, []ChildReport{view})
			if !strings.Contains(body.String(), `"call_id":"pending"`) || strings.Contains(body.String()+childReportMessage(view), "private action body") {
				t.Fatal("report must show source locators, not raw output")
			}
			view.RecentActionRefs[0].CallID, view.SupportingEvidenceIDs[0], view.ArtifactEvidenceIDs[0] = "changed", "changed", "changed"
			if r.RecentActionRefs[0].CallID != "2" || r.SupportingEvidenceIDs[0] != "support" || r.ArtifactEvidenceIDs[0] != "artifact" {
				t.Fatal("view changed issued receipt")
			}
		})
	}
}

func TestChildReportSourceActionCountPresence(t *testing.T) {
	w := AgentWorker{ID: "worker", RunID: "child", TaskID: "task", Visit: 1}
	child := Snapshot{Run: Run{ID: w.RunID, ParentRunID: "parent", ParentTaskID: w.TaskID}}
	for _, kind := range []string{"legacy", "pending", "completed"} {
		t.Run(kind, func(t *testing.T) {
			var issued ChildReport
			if kind == "legacy" {
				if err := json.Unmarshal([]byte(`{"source_run_id":"child","parent_run_id":"parent","worker_id":"worker","task_id":"task","visit":1}`), &issued); err != nil {
					t.Fatal(err)
				}
			} else {
				issued = makeChildReport("parent", w, &child, kind, false)
			}
			parent := Snapshot{Run: Run{ID: "parent"}, Workers: []AgentWorker{w}}
			if !appendChildReport(&parent, issued) {
				t.Fatal("receipt not appended")
			}
			view := ChildReportReceipts(parent, 1)[0]
			wire, err := json.Marshal(view)
			if err != nil {
				t.Fatal(err)
			}
			_, message, ok := strings.Cut(childReportMessage(view), ": ")
			if !ok {
				t.Fatal("missing receipt JSON in parent message")
			}
			for _, body := range []string{string(wire), message} {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal([]byte(body), &fields); err != nil {
					t.Fatal(err)
				}
				count, present := fields["source_action_count"]
				if present != (kind != "legacy") || present && string(count) != "0" {
					t.Fatalf("source_action_count: present=%t value=%s", present, count)
				}
			}
			var report strings.Builder
			writeChildReports(&report, []ChildReport{view})
			if strings.Contains(report.String(), "子运行账本有 0 条 Action 记录") != (kind != "legacy") {
				t.Fatal("wrong rendered count")
			}
			if kind != "legacy" {
				*issued.SourceActionCount = 5
				*view.SourceActionCount = 7
				if *parent.ChildReports[0].SourceActionCount != 0 {
					t.Fatal("mutable count shared with stored receipt")
				}
			}
		})
	}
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

func reportWorkerScenario(t *testing.T, store *Store, translation func(*Agent, *Store, string, int, ModelRequest) error, _ bool, withRemaining bool) (*Agent, *Store, string, AgentWorker, *atomic.Int32) {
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
		if n == 1 {
			args, _ := json.Marshal(map[string]string{"path": path})
			return ModelResponse{ToolCalls: []ToolCall{{ID: "read-proof", Name: "read", Arguments: string(args)}}}, nil
		}
		if len(request.Tools) == 0 || request.Purpose == "report_delivery" {
			return ModelResponse{}, fmt.Errorf("ordinary business response lost execution tools")
		}
		var result ToolResult
		for _, message := range request.Messages {
			if message.Role == "tool" && message.ToolCallID == "read-proof" {
				if err := json.Unmarshal([]byte(message.Content), &result); err != nil {
					return ModelResponse{}, err
				}
			}
		}
		if result.EvidenceID == "" {
			return ModelResponse{}, fmt.Errorf("original read evidence missing")
		}
		if translation != nil {
			if err := translation(a, store, parentID, n, request); err != nil {
				return ModelResponse{}, err
			}
		}
		claim := Result{Status: "success", Summary: "文件已经返回固定验证标记；保留本次读取的原始来源，双语文件报告尚待交付。", EvidenceIDs: []string{result.EvidenceID}, Answers: []Answer{{Kind: "marker", Value: marker, EvidenceIDs: []string{result.EvidenceID}}}}
		if withRemaining {
			claim.Remaining = []RemainingWork{{ID: "review-notes", Goal: "Review the separate notes", NextAction: "Read the notes", EvidenceIDs: []string{result.EvidenceID}}}
		}
		raw, _ := json.Marshal(map[string]any{"trace_result": claim})
		return ModelResponse{Content: string(raw)}, nil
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
	if err != nil || calls.Load() != 2 || parent.Plan.Tasks[0].Status != "verified" || parent.Workers[0].Status != "completed" || parent.Workers[0].CleanupStatus != "completed" || !hasString(parent.Plan.Frontier, "next") {
		t.Fatalf("missing report blocked business settlement: %+v workers=%+v calls=%d err=%v", parent.Plan, parent.Workers, calls.Load(), err)
	}
	child, err := store.Load(w.RunID)
	if err != nil || child.Result.Status != "success" || child.Run.Status != StatusCompleted || child.Run.PauseReason != "" || reportDeliveryPending(&child) || len(pendingReportDocuments(&child)) == 0 || store.ReportFilesComplete(&child) || !workerReportCleanupSettled(parentID, parent.Workers[0], &child) {
		t.Fatalf("missing execution/report diagnostic split: run=%+v result=%+v err=%v", child.Run, child.Result, err)
	}
	return a, store, parentID, parent.Workers[0], calls
}

func TestWorkerReportMissingDocumentsDoNotResumeExecution(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, id, w, calls := reportWorkerFixture(t, backend, nil)
			before, err := store.Load(w.RunID)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				if err := a.resumePausedWorkers(context.Background(), id); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := a.ResumeWorker(context.Background(), id, w.ID); err != nil {
				t.Fatal(err)
			}
			parent, err := waitAllTestWorkers(a, context.Background(), id, 10)
			child, loadErr := store.Load(w.RunID)
			if err != nil || loadErr != nil || a.HasActiveWorkers() || calls.Load() != 2 || child.Run.Status != StatusCompleted || child.Run.PauseReason != "" || child.Run.Budget != (Budget{}) || len(child.Actions) != 1 || child.Actions[0].CallID != "read-proof" || parent.Workers[0].Visit != w.Visit || valueHash(before.WorkerSettlement) != valueHash(child.WorkerSettlement) {
				t.Fatalf("missing report restarted execution: worker=%+v run=%+v calls=%d err=%v/%v", parent.Workers, child.Run, calls.Load(), err, loadErr)
			}
			if reportDeliveryPending(&child) || len(pendingReportDocuments(&child)) == 0 || store.ReportFilesComplete(&child) {
				t.Fatal("report diagnostics were fabricated or became scheduling state")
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
					s.ReportDelivery = &ReportDeliveryState{Pending: true, Error: "historical missing English report"}
					if change == "unknown_cleanup" {
						s.WorkerSettlement.CleanupStatus = "unknown"
						// An aggregate lifecycle failure cannot be re-observed as tool cleanup.
						s.WorkerSettlement.CleanupVersion = 0
					}
					if change == "source_changed" {
						s.Run.Goal += " changed"
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := store.Update(id, func(s *Snapshot) error {
					s.Plan.Tasks[0].Status, s.Workers[0].Status = "failed", "failed"
					if change == "unknown_cleanup" {
						s.Workers[0].CleanupStatus = "unknown"
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				_, resumeErr := a.ResumeWorker(context.Background(), id, w.ID)
				parent, err := waitAllTestWorkers(a, context.Background(), id, 10)
				after, loadErr := store.Load(w.RunID)
				if err != nil || loadErr != nil || len(after.Actions) != 1 || reportDeliveryPending(&after) || after.ReportDelivery == nil || after.ReportDelivery.Error != before.ReportDelivery.Error {
					t.Fatalf("historical pending migration lost diagnostics or replayed: %+v err=%v/%v", after.Run, err, loadErr)
				}
				if change == "unknown_cleanup" {
					if resumeErr == nil || calls.Load() != 2 || parent.Workers[0].Visit != w.Visit || parent.Workers[0].CleanupStatus == "completed" || valueHash(before.WorkerSettlement) != valueHash(after.WorkerSettlement) {
						t.Fatal("unknown cleanup admitted a new execution")
					}
					return
				}
				if resumeErr != nil || calls.Load() != 3 || parent.Workers[0].Visit != w.Visit+1 || after.Run.Status != StatusCompleted || after.Result.Status != "success" || !taskDone(parent.Plan.Tasks[0]) || after.WorkerSettlement.Visit != w.Visit+1 || after.WorkerSettlement.RunError != "" || store.ReportFilesComplete(&after) {
					t.Fatalf("failed lifecycle did not resume as ordinary business: worker=%+v run=%+v calls=%d err=%v", parent.Workers, after.Run, calls.Load(), resumeErr)
				}
			})
		}
	}
}

func TestWorkerResultDeliveryAndOrdinaryInputResume(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			fixtureStore, _ := u7Store(t, backend)
			a, store, id, w, calls := reportWorkerScenario(t, fixtureStore, func(_ *Agent, store *Store, id string, n int, request ModelRequest) error {
				parent, err := store.Load(id)
				if err != nil {
					return err
				}
				if n == 2 && (len(parent.ChildReports) != 0 || parent.Plan.Tasks[0].Status != "running" || occupiedWorkerSlots(&parent) != 1 || parent.Workers[0].CleanupStatus != "pending") {
					return fmt.Errorf("active read released capacity before final response: %+v %+v", parent.Plan, parent.Workers)
				}
				if n > 2 && (n != 3 || parent.Workers[0].Visit != 2 || occupiedWorkerSlots(&parent) != 2 || parent.Plan.Tasks[1].Status != "uncertain") {
					return fmt.Errorf("new input did not acquire an ordinary visit: %+v", parent.Workers)
				}
				return nil
			}, false, true)
			parent, err := store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			child, err := store.Load(w.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if occupiedWorkerSlots(&parent) != 0 || len(parent.ChildReports) != 1 || len(parent.WorkerMessages) != 1 {
				t.Fatalf("settlement publication/capacity: %+v", parent)
			}
			r := parent.ChildReports[0]
			if r.SettlementPending || !r.DeliveryPending || r.CleanupStatus != "completed" || r.ResultStatus != "success" || len(r.Answers) != len(child.Result.Answers) || len(r.Answers) == 0 || !r.Answers[0].Verified || r.Answers[0].Value != "report-worker-proof" || len(r.Remaining) != 1 || r.Remaining[0].ID != "review-notes" || r.Remaining[0].NextAction != "Read the notes" || len(r.Remaining[0].EvidenceIDs) != 1 || !hasString(r.EvidenceIDs, r.Remaining[0].EvidenceIDs[0]) {
				t.Fatalf("settled receipt lost result or remaining work: %+v", r)
			}
			if err := a.DeliverWorkerMessages(id); err != nil {
				t.Fatal(err)
			}
			delivered, err := store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.DeliverWorkerMessages(id); err != nil {
				t.Fatal(err)
			}
			again, err := store.Load(id)
			if err != nil || valueHash(delivered.WorkerMessages) != valueHash(again.WorkerMessages) || valueHash(delivered.Messages) != valueHash(again.Messages) {
				t.Fatalf("message delivered twice: %v", err)
			}
			if _, err := a.ClaimTask(id, "next", "consumer", 30); err != nil {
				t.Fatal(err)
			}
			if _, err := a.ResumeWorker(context.Background(), id, w.ID); err != nil {
				t.Fatal(err)
			}
			idle, err := store.Load(w.RunID)
			if err != nil || calls.Load() != 2 || workerBusinessSourceHash(&idle) != workerBusinessSourceHash(&child) || valueHash(idle.WorkerSettlement) != valueHash(child.WorkerSettlement) {
				t.Fatalf("report debt resumed or changed business: %v", err)
			}
			idleParent, err := store.Load(id)
			if err != nil || idleParent.Plan.Tasks[1].Status != "running" || occupiedWorkerSlots(&idleParent) != 1 {
				t.Fatalf("report debt revoked a dependent or occupied capacity: %+v %v", idleParent.Plan, err)
			}
			if _, err := a.QueueMessage(w.RunID, "follow_up", "Review the existing marker without reading it again."); err != nil {
				t.Fatal(err)
			}
			if _, err := a.ResumeWorker(context.Background(), id, w.ID); err != nil {
				t.Fatal(err)
			}
			parent, err = waitAllTestWorkers(a, context.Background(), id, 10)
			child, loadErr := store.Load(w.RunID)
			if err != nil || loadErr != nil || calls.Load() != 3 || child.Run.Status != StatusCompleted || reportDeliveryPending(&child) || len(child.Actions) != 1 || parent.Workers[0].Visit != w.Visit+1 || parent.Workers[0].CleanupStatus != "completed" || parent.Plan.Tasks[1].Status != "uncertain" || occupiedWorkerSlots(&parent) != 1 || len(child.Mailbox) != 1 || child.Mailbox[0].Pending() || len(child.Result.Remaining) != 1 || store.ReportFilesComplete(&child) {
				t.Fatalf("ordinary follow-up replayed execution or entered report delivery: parent=%+v child=%+v calls=%d err=%v/%v", parent.Plan, child.Run, calls.Load(), err, loadErr)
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
					if _, err := store.Update(id, func(s *Snapshot) error {
						if change == "visit" {
							s.Workers[0].Visit++
						} else {
							s.Plan.Tasks[0].Requirements = []VerificationRequirement{taskRequirement("new-check")}
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				} else if _, err := store.Update(w.RunID, func(s *Snapshot) error {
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
						s.Run.Status, s.Run.PauseReason = StatusRunning, ""
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				parent, err := store.Load(id)
				if err != nil {
					t.Fatal(err)
				}
				if change == "scope" || change == "cancel" || change == "delivery_exit" {
					if taskDone(parent.Plan.Tasks[0]) || parent.Plan.Tasks[1].Status != "uncertain" {
						t.Fatalf("lifecycle/identity change retained dependency: %+v", parent.Plan)
					}
				} else if !taskDone(parent.Plan.Tasks[0]) || parent.Plan.Tasks[1].Status != "running" {
					t.Fatalf("diagnostic change resurrected execution: %+v", parent.Plan)
				}
				if (change == "evidence" || change == "requirements") && parent.Plan.Tasks[0].Status == "verified" {
					t.Fatal("revoked business proof remained verified")
				}
				child, err := store.Load(w.RunID)
				if err != nil {
					t.Fatal(err)
				}
				if change == "cleanup" && (toolCleanupError(child) == nil || workerReportCleanupSettled(id, w, &child)) {
					t.Fatal("actual cleanup failure was hidden")
				}
				if change == "uncertain" && (businessResultReady(&child) || child.Actions[len(child.Actions)-1].Status != "uncertain") {
					t.Fatal("unknown execution was fabricated as complete")
				}
				if change == "visit" {
					if _, err := store.Update(id, func(s *Snapshot) error { return a.applyWorkerSettlementLocked(s, s.Workers[0]) }); err == nil {
						t.Fatal("old receipt settled a different visit")
					}
				}
				rows, err := store.ChildReports(id)
				if err != nil || len(rows) == 0 {
					t.Fatalf("missing fixed receipt: %v", err)
				}
				if change == "visit" && rows[0].SourceStatus != "historical" {
					t.Fatalf("old visit is current: %+v", rows)
				}
				for _, r := range rows {
					if r.SourceStatus != "available" && r.Timings != nil {
						t.Fatalf("stale %s receipt kept live timings", r.SourceStatus)
					}
				}
				if calls.Load() != 2 {
					t.Fatal("diagnostic inspection replayed work")
				}
			})
		}
	}
}

func TestWorkerReportResumeCrashRecovery(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, id, w, calls := reportWorkerFixture(t, backend, nil)
			child, err := store.Load(w.RunID)
			if err != nil {
				t.Fatal(err)
			}
			unlock, err := store.AcquireRunLock(w.RunID)
			if err != nil {
				t.Fatal(err)
			}
			ctx, release, resumed, err := a.prepareWorkerResume(context.Background(), child)
			if release != nil {
				release()
			}
			unlock()
			parent, loadErr := store.Load(id)
			if err != nil || loadErr != nil || release != nil || workerReportOnly(ctx) || parent.Plan.Tasks[0].Status != "verified" || occupiedWorkerSlots(&parent) != 0 || resumed.Visit != w.Visit || !parent.Plan.Tasks[0].LeaseUntil.IsZero() {
				t.Fatalf("completed worker reacquired execution: %+v %+v err=%v/%v", parent.Plan, parent.Workers, err, loadErr)
			}
			other, err := NewStore(store.root)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			recovery, err := New(other, MockProvider{}, "")
			if err != nil {
				t.Fatal(err)
			}
			parent, err = recovery.RecoverWorkers(id)
			after, loadErr := other.Load(w.RunID)
			if err != nil || loadErr != nil || parent.Plan.Tasks[0].Status != "verified" || parent.Workers[0].CleanupStatus != "completed" || valueHash(after.WorkerSettlement) != valueHash(child.WorkerSettlement) || occupiedWorkerSlots(&parent) != 0 || calls.Load() != 2 || store.ReportFilesComplete(&after) {
				t.Fatalf("reopen replayed work or fabricated report: %+v err=%v/%v", parent.Workers, err, loadErr)
			}
		})
	}
}

// Store report prose through the existing archive path without a model request.
func storeWorkerFinalReport(t *testing.T, store *Store, id string) Snapshot {
	t.Helper()
	child, err := store.Update(id, func(s *Snapshot) error {
		body := u7Text
		for _, c := range reportCandidates(s) {
			if c.source.Kind == "final" {
				body.SourceDigest = c.digest()
			}
		}
		if body.SourceDigest == "" {
			return fmt.Errorf("missing final source")
		}
		raw, err := json.Marshal(map[string]any{"trace_report": body})
		if err != nil {
			return err
		}
		s.Messages = append(s.Messages, Message{Role: "assistant", ReportOnly: true, Content: string(raw)})
		return nil
	})
	if err != nil || !store.ReportFilesComplete(&child) {
		t.Fatalf("stored bilingual report is incomplete: %+v %v", child.Reports, err)
	}
	return child
}

func TestWorkerReportFilesRequireCurrentSourceAndCAS(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, id, w, calls := reportWorkerFixture(t, backend, nil)
			child := storeWorkerFinalReport(t, store, w.RunID)
			selected := preferredReport(child)
			if selected == nil || len(selected.Files) != 2 {
				t.Fatal("missing report files")
			}
			file := filepath.Join(store.root, "artifacts", selected.Files[1].Hash)
			originalBytes, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			if store.ReportFilesComplete(&child) || !a.storedChildReport(id, w, &child, w.CleanupStatus).DeliveryPending {
				t.Fatal("missing CAS bytes were accepted")
			}
			if _, err := a.ResumeWorker(context.Background(), id, w.ID); err != nil {
				t.Fatal(err)
			}
			after, err := store.Load(w.RunID)
			if err != nil || calls.Load() != 2 || store.ReportFilesComplete(&after) {
				t.Fatalf("resume silently regenerated report bytes: %v", err)
			}
			if ok, err := store.RepairReportFiles(w.RunID); !ok || err != nil {
				t.Fatalf("explicit missing CAS repair: %t %v", ok, err)
			}
			after, err = store.Load(w.RunID)
			parent, parentErr := store.Load(id)
			if err != nil || parentErr != nil || !store.ReportFilesComplete(&after) || calls.Load() != 2 || parent.Workers[0].Visit != w.Visit || valueHash(after.WorkerSettlement) != valueHash(child.WorkerSettlement) || valueHash(after.Reports) != valueHash(child.Reports) || valueHash(after.Actions) != valueHash(child.Actions) {
				t.Fatalf("CAS repair rewrote receipts or opened execution: %v/%v", err, parentErr)
			}
			if err := os.WriteFile(file, []byte("tampered report"), 0600); err != nil {
				t.Fatal(err)
			}
			if store.ReportFilesComplete(&child) {
				t.Fatal("corrupt English CAS accepted")
			}
			if ok, err := store.RepairReportFiles(w.RunID); ok || err != nil {
				t.Fatalf("tampered CAS was repaired as missing: %t %v", ok, err)
			}
			if _, err := a.ResumeWorker(context.Background(), id, w.ID); err != nil || calls.Load() != 2 {
				t.Fatalf("corrupt report gated execution completion: %v", err)
			}
			if _, err := store.Update(id, func(s *Snapshot) error {
				pending := a.pendingChildReportDeliveryLocked(s, map[string]bool{})
				if len(pending) == 0 || !strings.Contains(pending[0], w.ID) {
					return fmt.Errorf("missing independent CAS diagnostic: %v", pending)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, originalBytes, 0600); err != nil {
				t.Fatal(err)
			}
			if !store.ReportFilesComplete(&child) {
				t.Fatal("restored original bytes rejected")
			}
			child.Run.Goal += " changed source version"
			if store.ReportFilesComplete(&child) {
				t.Fatal("old report accepted for a new business source")
			}

		})
	}
}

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
					s.WorkerSettlement.ReportDeliveryPending = true // Historical receipt before the new visit committed.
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
					s.Run.Status, s.Run.PauseReason = StatusCompleted, ""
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
					if err != nil || parent.Plan.Tasks[0].Status != "failed" || parent.Plan.Tasks[1].Status != "uncertain" || calls.Load() != 2 {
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
				if parent.Plan.Tasks[0].Status != "verified" || parent.Plan.Tasks[1].Status != "running" || occupiedWorkerSlots(&parent) != 2 || calls.Load() != 2 {
					t.Fatalf("receipt commit gap revoked dependency: %+v %+v", parent.Plan, parent.Workers)
				}
				parent, err = a.RecoverWorkers(id)
				if err != nil || parent.Plan.Tasks[0].Status != "verified" || parent.Plan.Tasks[1].Status != "running" || parent.Workers[0].Status != "completed" || occupiedWorkerSlots(&parent) != 1 || calls.Load() != 2 {
					t.Fatalf("receipt recovery replayed or revoked: %+v %+v err=%v", parent.Plan, parent.Workers, err)
				}
			})
		}
	}
}
