package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

func pausedWorkerAdmissionFixture(t *testing.T) (*Agent, *Store, string, AgentWorker, AgentWorker, *blockingProvider) {
	t.Helper()
	a, store, id, live := settlementFixture(t)
	if _, err := a.SetPlanCapacity(id, 2); err != nil {
		t.Fatal(err)
	}
	paused := addNaturalWaitWorker(t, a, store, id, PlanTask{ID: "resume-b", Goal: "resume the original B", ReportPolicy: "on_request"})
	if err := settlementOperation(t, a, store, id, paused, func(s *Snapshot) {
		s.Run.Status, s.Run.PauseReason = StatusPaused, "parent_pause"
	}); err != nil {
		t.Fatal(err)
	}
	unlock, err := store.AcquireRunLock(live.RunID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)
	p := &blockingProvider{entered: make(chan struct{}, 2), release: make(chan struct{})}
	a.provider = p
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := a.StopWorkers(ctx); err != nil {
			t.Error(err)
		}
		if err := a.CloseMCP(); err != nil {
			t.Error(err)
		}
	})
	return a, store, id, live, paused, p
}

func TestResumePausedWorkersCheckpointBlockers(t *testing.T) {
	a, store, id, live, paused, provider := pausedWorkerAdmissionFixture(t)
	before, err := store.Update(id, func(s *Snapshot) error {
		s.Run.Budget = Budget{MaxSeconds: 100, CheckpointSeconds: 20}
		s.Run.ElapsedMillis = 85000
		s.Run.BudgetActiveSince = time.Time{} // Freeze inside the window without a timer.
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := store.Load(paused.RunID)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := store.AcquireRunLock(paused.RunID)
	if err != nil {
		t.Fatal(err)
	}
	_, release, _, prepareErr := a.prepareWorkerResumeWithAdmission(context.Background(), context.Background(), child)
	if release != nil {
		release()
	}
	unlock()
	var window *CheckpointWindowError
	if !errors.As(prepareErr, &window) || window.RunID != id {
		t.Fatalf("fixture did not reach the real checkpoint admission: %v", prepareErr)
	}
	hard := errors.New("persist resume settlement failed")
	for _, tc := range []struct {
		name    string
		err     error
		blocked bool
	}{
		{"checkpoint", prepareErr, true},
		{"checkpoint_and_storage", errors.Join(prepareErr, hard), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var blockers []DispatchBlocker
			if got := collectDispatchBlockers(tc.err, paused.TaskID, &blockers); got != tc.blocked {
				t.Fatalf("checkpoint classification swallowed a hard failure or rejected a window: blocked=%v err=%v", got, tc.err)
			}
			if tc.blocked && (len(blockers) != 1 || blockers[0].Kind != "budget_window" || blockers[0].WakeOn != "explicit_budget_or_plan_change") {
				t.Fatalf("checkpoint lost its normal blocking reason: %+v", blockers)
			}
			if !tc.blocked && !errors.Is(tc.err, hard) {
				t.Fatal("joined storage cause was lost")
			}
		})
	}
	if err := a.resumePausedWorkers(context.Background(), id); err != nil {
		t.Fatalf("normal checkpoint window escaped automatic resume and would fail the parent: %v", err)
	}
	after, err := store.Observe(id)
	if err != nil || after.Run.Status != StatusRunning || len(after.Workers) != 2 || after.Workers[0].ID != live.ID || after.Workers[0].Status != "running" || valueHash(after.Workers) != valueHash(before.Workers) || valueHash(after.Plan) != valueHash(before.Plan) || a.HasActiveWorkers() {
		t.Fatalf("checkpoint admitted a visit or interrupted parent/A: %+v %v", after, err)
	}
	select {
	case <-provider.entered:
		t.Fatal("checkpoint-blocked B reached its provider")
	default:
	}
}

func TestPausedWorkerResumeCandidateChanged(t *testing.T) {
	for _, change := range []string{"cancelled", "replaced"} {
		t.Run(change, func(t *testing.T) {
			a, store, id, live, paused, provider := pausedWorkerAdmissionFixture(t)
			child, err := store.Load(paused.RunID)
			if err != nil {
				t.Fatal(err)
			}
			unlockChild, err := store.AcquireRunLock(paused.RunID)
			if err != nil {
				t.Fatal(err)
			}
			defer unlockChild()
			// This is the snapshot already selected by automatic resume. Hold
			// both Store fences while committing a competing lifecycle change.
			store.mu.Lock()
			unlockFile, err := store.acquireStoreLock()
			if err != nil {
				store.mu.Unlock()
				t.Fatal(err)
			}
			var once sync.Once
			unlockStore := func() { once.Do(func() { unlockFile(); store.mu.Unlock() }) }
			defer unlockStore()
			admission := &schedulingAdmissionContext{Context: context.Background(), checked: make(chan struct{})}
			done := make(chan error, 1)
			go func() {
				_, release, _, err := a.prepareWorkerResumeWithAdmission(admission, context.Background(), child)
				if release != nil {
					release()
				}
				done <- err
			}()
			select {
			case <-admission.checked:
			case <-time.After(5 * time.Second):
				t.Fatal("resume never entered with its original candidate snapshot")
			}
			if change == "cancelled" {
				if _, err := store.updateLocked(paused.RunID, cancelRunSnapshot); err != nil {
					t.Fatal(err)
				}
			}
			expected, err := store.updateLocked(id, func(s *Snapshot) error {
				task, err := planTask(s, paused.TaskID)
				if err != nil {
					return err
				}
				for i := range s.Workers {
					if s.Workers[i].ID != paused.ID {
						continue
					}
					if change == "cancelled" {
						s.Workers[i].Status, task.Status = "cancelled", "cancelled"
					} else {
						// The old execution is retained as history; a replacement
						// must obtain a new claim rather than resume this snapshot.
						s.Workers[i].Status = "superseded"
						task.Status, task.WorkerID, task.ChildRunID = "pending", "", ""
					}
					task.LeaseUntil = time.Time{}
					refreshFrontier(&s.Plan)
					return nil
				}
				return errors.New("fixture lost B")
			})
			if err != nil {
				t.Fatal(err)
			}
			unlockStore()
			select {
			case err := <-done:
				var changed *schedulingCandidateChangedError
				var blockers []DispatchBlocker
				if !errors.As(err, &changed) || changed.TaskID != paused.TaskID || !collectDispatchBlockers(err, paused.TaskID, &blockers) || len(blockers) != 1 || blockers[0].Kind != "candidate_changed" {
					t.Fatalf("%s B became a fatal resume error: %+v %v", change, blockers, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("stale resume did not return after the Store fence opened")
			}
			after, err := store.Observe(id)
			if err != nil || after.Run.Status != StatusRunning || len(after.Workers) != 2 || after.Workers[0].ID != live.ID || after.Workers[0].Status != "running" || after.Workers[1].Visit != paused.Visit || valueHash(after.Workers) != valueHash(expected.Workers) || valueHash(after.Plan) != valueHash(expected.Plan) || a.HasActiveWorkers() {
				t.Fatalf("stale resume advanced a visit or interrupted parent/A: %+v %v", after, err)
			}
			select {
			case <-provider.entered:
				t.Fatal("stale B reached its provider")
			default:
			}
		})
	}
}

func savedWorkerReportFixture(t *testing.T, store *Store, id string, bilingual bool) Snapshot {
	t.Helper()
	child, err := store.Update(id, func(s *Snapshot) error {
		if bilingual {
			archiveConclusionChains(s)
			pinFinalBusinessReport(s)
			var documents []reportDeliveryDocument
			var submission reportSubmission
			for _, candidate := range deliveryReportCandidates(s) {
				body := u7Text
				body.SourceDigest = candidate.digest()
				documents = append(documents, reportDeliveryDocument{Kind: candidate.source.Kind, SubjectID: candidate.source.SubjectID, SourceDigest: body.SourceDigest})
				if candidate.source.Kind == "final" {
					submission.ReportText = body
				} else {
					submission.Documents = append(submission.Documents, reportTranslation{Kind: candidate.source.Kind, SubjectID: candidate.source.SubjectID, ReportText: body})
				}
			}
			if submission.SourceDigest == "" {
				t.Fatal("fixture lacks a final business source")
			}
			instruction, err := json.Marshal(documents)
			if err != nil {
				return err
			}
			reply, err := json.Marshal(map[string]reportSubmission{"trace_report": submission})
			if err != nil {
				return err
			}
			s.Messages = append(s.Messages, Message{Role: "user", Content: reportDeliveryInstruction + string(instruction)}, Message{Role: "assistant", ReportOnly: true, Content: string(reply)})
			s.ReportDelivery = &ReportDeliveryState{FinalSourceDigest: submission.SourceDigest, DocumentsDigest: valueHash(documents)}
			applyReportTranslations(s)
			refreshResult(s)
		}
		if s.ReportDelivery == nil {
			s.ReportDelivery = &ReportDeliveryState{}
		}
		s.ReportDelivery.Pending = true
		s.Run.Status, s.Run.PauseReason = StatusPaused, "report_translation_missing"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return child
}

func TestReportOnlyResumeAdmissionCancelled(t *testing.T) {
	for _, phase := range []string{"translation_pending", "missing_cas_file"} {
		t.Run(phase, func(t *testing.T) {
			a, store, id, w, calls := reportWorkerFixture(t, "json", nil)
			child := savedWorkerReportFixture(t, store, w.RunID, phase == "missing_cas_file")
			parent, err := store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			if !reportDeliveryPending(&child) || !reportPause(child.Run) {
				t.Fatalf("fixture lacks historical report scheduling state: %+v", child.Run)
			}
			var missing string
			if phase == "missing_cas_file" {
				if !store.ReportFilesComplete(&child) || len(child.Reports) == 0 || len(child.Reports[len(child.Reports)-1].Files) != 2 {
					t.Fatal("fixture did not finish its pinned report files")
				}
				ref := child.Reports[len(child.Reports)-1].Files[1]
				missing = filepath.Join(store.root, "artifacts", ref.Hash)
				if err := os.Remove(missing); err != nil {
					t.Fatal(err)
				}
			}
			unlockChild, err := store.AcquireRunLock(w.RunID)
			if err != nil {
				t.Fatal(err)
			}
			defer unlockChild()
			observe := observeReportReads(t, store, []Snapshot{parent, child})
			before, beforeCalls := observe(), calls.Load()
			// Report repair owns the file fence directly, without Store.mu.
			unlockFile, err := store.acquireStoreLock()
			if err != nil {
				t.Fatal(err)
			}
			var once sync.Once
			unlockStore := func() { once.Do(unlockFile) }
			defer unlockStore()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			admission := &schedulingAdmissionContext{Context: ctx, checked: make(chan struct{})}
			done := make(chan struct {
				err      error
				admitted bool
			}, 1)
			go func() {
				workerCtx, release, _, err := a.prepareWorkerResumeWithAdmission(admission, context.Background(), child)
				admitted := workerCtx != nil || release != nil
				if release != nil {
					release()
				}
				done <- struct {
					err      error
					admitted bool
				}{err, admitted}
			}()
			select {
			case <-admission.checked:
			case <-time.After(5 * time.Second):
				t.Fatal("report resume never entered before the Store file fence")
			}
			cancel()
			unlockStore()
			select {
			case result := <-done:
				if !errors.Is(result.err, context.Canceled) || result.admitted {
					t.Fatalf("cancelled report admission opened a lifecycle: admitted=%v err=%v", result.admitted, result.err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("report resume did not return after cancelled admission")
			}
			if calls.Load() != beforeCalls || a.HasActiveWorkers() || !reflect.DeepEqual(before, observe()) {
				t.Fatal("cancelled report resume changed run/report receipts, CAS files, or started a worker/provider")
			}
			if missing != "" {
				if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("cancelled report admission repaired a CAS object: %v", err)
				}
			}
		})
	}
}

func TestReportRepairCancelledAfterAdmission(t *testing.T) {
	a, store, _, w, calls := reportWorkerFixture(t, "json", nil)
	child := savedWorkerReportFixture(t, store, w.RunID, true)
	if len(child.Reports) == 0 || len(child.Reports[len(child.Reports)-1].Files) != 2 {
		t.Fatal("fixture lacks bilingual pinned files")
	}
	ref := child.Reports[len(child.Reports)-1].Files[1]
	missing := filepath.Join(store.root, "artifacts", ref.Hash)
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	observe := observeReportReads(t, store, []Snapshot{child})
	before, beforeCalls := observe(), calls.Load()
	ctx, cancel := context.WithCancel(context.Background())
	// The caller already passed its admission checks; cancellation arrives as
	// control enters file validation, before the missing CAS object is written.
	cancel()
	complete, err := store.deliveryFiles(ctx, &child, true)
	if complete || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled delivery repaired files: complete=%v err=%v", complete, err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled delivery created its missing CAS object: %v", err)
	}
	if !reflect.DeepEqual(before, observe()) || calls.Load() != beforeCalls || a.HasActiveWorkers() {
		t.Fatal("cancelled repair changed receipts or opened a lifecycle")
	}
}
