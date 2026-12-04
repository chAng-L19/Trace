package agent

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// A report-only continuation may expose its business result, but never turns
// an uncertain action or a still-active executor into a settled dependency.
func businessResultReady(s *Snapshot) bool {
	if s == nil || s.Result.Status != "success" || len(pendingToolCalls(s)) > 0 || toolCleanupError(*s) != nil {
		return false
	}
	for _, action := range s.Actions {
		if action.Status == "started" || action.Status == "uncertain" || action.Status == "result_ready" {
			return false
		}
	}
	return true
}

func reportBusinessReady(s *Snapshot) bool {
	return businessResultReady(s) && (reportDeliveryPending(s) || waitingForChildReports(s.Run))
}

func taskAwaitingWorkerSettlement(s *Snapshot, task PlanTask) bool {
	if task.Status == "running" || task.Status == "uncertain" || task.Status == "paused" || task.Status == "failed" {
		return true
	}
	if taskDone(task) {
		for _, w := range s.Workers {
			if w.TaskID == task.ID && w.ID == task.WorkerID && w.RunID == task.ChildRunID && w.Status == "running" {
				return true
			}
		}
	}
	return false
}

// Translation text, report archives and lifecycle telemetry are deliberately
// excluded; all business values, source ledgers and scope remain fixed.
func workerBusinessSourceHash(s *Snapshot) string {
	result := s.Result
	result.Report = nil
	findings := append([]Finding(nil), s.Findings...)
	for i := range findings {
		findings[i].Report = nil
		findings[i].UpdatedAt = time.Time{}
	}
	return valueHash(struct {
		RunID, ParentID, TaskID, Goal, Predicate string
		VerifiedCompletion                       bool
		Scope                                    *EvidenceScope
		Result                                   Result
		Evidence                                 []Evidence
		Actions                                  []Action
		Requirements                             []VerificationRequirement
		Checks                                   []VerificationCheck
		Findings                                 []Finding
	}{s.Run.ID, s.Run.ParentRunID, s.Run.ParentTaskID, s.Run.Goal, s.Run.SuccessContains, s.Run.RequireVerifiedCompletion, executionEvidenceScope(s), result, s.Evidence, s.Actions, s.Requirements, s.Checks, findings})
}

func workerReportCleanupSettled(parent string, w AgentWorker, child *Snapshot) bool {
	return child != nil && !child.Run.Deleted && child.Run.ParentRunID == parent && child.Run.ParentTaskID == w.TaskID &&
		(w.Status == "paused" || w.Status == "failed" || w.Status == "completed") &&
		w.CleanupStatus == "completed" && w.SettledVisit != nil && *w.SettledVisit == w.Visit &&
		child.WorkerSettlement.matches(parent, w) && child.WorkerSettlement.CleanupStatus == "completed" &&
		!child.WorkerSettlement.DescendantCleanupPending && !child.WorkerSettlement.DescendantSettlementPending &&
		len(pendingToolCalls(child)) == 0 && toolCleanupError(*child) == nil
}

// Verified Store loads derive descendant retirement from the actual visit and
// cleanup receipts. Missing report bytes do not participate in this proof.
func pinnedReportBusiness(s *Snapshot) bool {
	return businessResultReady(s) && (len(s.Workers) == 0 || s.delegatedDescendantsRetired) &&
		s.WorkerSettlement != nil && s.WorkerSettlement.BusinessSourceHash == workerBusinessSourceHash(s)
}

func reportBusinessSettled(parent string, w AgentWorker, child *Snapshot) bool {
	if !workerReportCleanupSettled(parent, w, child) || !pinnedReportBusiness(child) {
		return false
	}
	// Child completion and the parent's updated report receipt are separate
	// commits. The original business visit stays settled throughout both.
	if w.Status != "paused" && w.Status != "failed" {
		return false
	}
	if child.Run.Status == StatusCompleted {
		return !reportDeliveryPending(child)
	}
	return waitingForChildReports(child.Run) || reportDeliveryPending(child) && (child.Run.Status == StatusPaused || child.Run.Status == StatusRunning || child.Run.Status == StatusFailed)
}

// Historical report continuations used a separate business visit and cleanup.
func reportBusinessContinuing(parent string, w AgentWorker, child *Snapshot) bool {
	if !businessResultReady(child) || w.Status != "running" || w.CleanupStatus != "pending" || w.SettledVisit == nil || w.Visit != *w.SettledVisit+1 || child.Run.ParentRunID != parent || child.Run.ParentTaskID != w.TaskID {
		return false
	}
	if child.Run.Status != StatusCompleted && !reportDeliveryPending(child) || child.Run.Status == StatusCancelled || child.Run.Status == StatusFailed {
		return false
	}
	previous := w
	previous.Visit = *w.SettledVisit
	receipt := child.WorkerSettlement
	if receipt == nil || receipt.CleanupStatus != "completed" || receipt.BusinessSourceHash != workerBusinessSourceHash(child) || receipt.DescendantCleanupPending || receipt.DescendantSettlementPending {
		return false
	}
	// Child receipt and parent settlement are two durable commits. Accept the
	// new cleanup receipt across that gap only when the executor proved it
	// continued this exact settled business source without any business change.
	if receipt.matches(parent, w) {
		return receipt.BusinessContinuationVisit != nil && *receipt.BusinessContinuationVisit == previous.Visit
	}
	return receipt.matches(parent, previous) && receipt.ReportDeliveryPending
}

func (a *Agent) reportWorkerVisit(child *Snapshot) bool {
	if child.Run.ID != a.workerRunID || child.Run.ParentRunID == "" {
		return false
	}
	parent, err := a.store.loadRawLocked(child.Run.ParentRunID)
	if err != nil || isStopped(parent.Run.Status) {
		return false
	}
	task, err := planTask(&parent, child.Run.ParentTaskID)
	if err != nil || !taskDone(*task) || task.ChildRunID != child.Run.ID {
		return false
	}
	for _, w := range parent.Workers {
		if w.ID == task.WorkerID && w.Visit == a.workerVisit && reportBusinessContinuing(parent.Run.ID, w, child) {
			return true
		}
	}
	return false
}

// Called after the child result commit, while its original execution lock is
// held. A parent write failure leaves the result durable for retry/settlement.
func (a *Agent) publishWorkerResult(id string) error {
	if a.workerRunID != id {
		return nil
	}
	child, err := a.store.Load(id)
	if err != nil || child.Run.ParentRunID == "" || child.Run.ParentTaskID == "" {
		return err
	}
	if child.Run.Status != StatusRunning || !reportBusinessReady(&child) {
		return nil
	}
	unchangedReport := errors.New("child business report unchanged")
	_, err = a.store.Update(child.Run.ParentRunID, func(parent *Snapshot) error {
		if isStopped(parent.Run.Status) || parent.Run.Status == StatusFailed || parent.Run.Status == StatusCompleted {
			return nil
		}
		current, err := a.store.loadLocked(id)
		if err != nil {
			return err
		}
		if current.Run.ParentRunID != parent.Run.ID || current.Run.ParentTaskID != child.Run.ParentTaskID || current.Run.Status != StatusRunning || !reportBusinessReady(&current) {
			return nil
		}
		task, err := planTask(parent, current.Run.ParentTaskID)
		if err != nil || task.Status != "running" || task.ChildRunID != id {
			return nil
		}
		if !taskScopeMatches(&current, *task) || !sameTaskRequirements(current.Requirements, task.Requirements) || !taskRequirementsSatisfied(&current, *task) || task.SuccessContains != "" && !evidenceSupports(&current, current.Result.EvidenceIDs, task.SuccessContains) {
			return nil
		}
		if len(current.Workers) > 0 && !current.delegatedDescendantsRetired {
			return nil
		}
		for _, w := range parent.Workers {
			if w.ID != task.WorkerID || w.TaskID != task.ID || w.RunID != id || w.Visit != a.workerVisit || w.Status != "running" {
				continue
			}
			report := a.storedChildReport(parent.Run.ID, w, &current, "pending", parent.ChildReports...)
			if !appendChildReport(parent, report) {
				// Verified Load already persisted any source revocation. Only
				// this unchanged receipt can skip the callback's full commit.
				return unchangedReport
			}
			addEvent(parent, "worker_result_ready", "子任务核心结果已保存；报告交付与生命周期结算仍待完成", map[string]string{"worker_id": w.ID, "run_id": id, "source_hash": report.SourceHash, "task_id": w.TaskID, "visit": fmt.Sprint(w.Visit)})
			return appendWorkerMessage(parent, w.ID, "parent", childReportMessage(report))
		}
		return nil
	})
	if err == unchangedReport {
		return nil
	}
	return err
}

// A complete body is not a delivery receipt: its pinned bytes must exist.
func (store *Store) reportDeliveryOutstanding(s *Snapshot) bool {
	return reportDeliveryPending(s) || waitingForChildReports(s.Run) || !store.ReportFilesComplete(s)
}

// Caller owns the Store transaction. Reuse archived report/CAS validation;
// no publication flag or fixed child receipt can waive required file outputs.
func (a *Agent) pendingChildReportDeliveryLocked(s *Snapshot, visiting map[string]bool) []string {
	var state childReportWait
	a.collectChildReportDeliveryLocked(s, visiting, &state)
	return state.pending
}

type childReportWait struct {
	pending []string
	active  bool
}

func (a *Agent) collectChildReportDeliveryLocked(s *Snapshot, visiting map[string]bool, state *childReportWait) {
	if visiting[s.Run.ID] {
		state.pending = append(state.pending, "cyclic child report source: "+s.Run.ID)
		return
	}
	visiting[s.Run.ID] = true
	defer delete(visiting, s.Run.ID)
	for _, w := range s.Workers {
		task, err := planTask(s, w.TaskID)
		if err != nil || task.ChildRunID != w.RunID || task.WorkerID != w.ID || taskDisposed(*task) {
			continue
		}
		if w.Status == "running" || w.Status == "starting" || w.Status == "cancelling" {
			state.active = true
		}
		child, err := a.store.loadLocked(w.RunID)
		if err != nil || child.Run.Deleted || child.Run.ParentRunID != s.Run.ID || child.Run.ParentTaskID != w.TaskID {
			state.pending = append(state.pending, "child report source unavailable: "+w.ID)
			continue
		}
		if a.store.reportDeliveryOutstanding(&child) {
			state.pending = append(state.pending, fmt.Sprintf("worker %s (run %s, visit %d): bilingual file reports pending; use worker_resume for the existing report-only continuation", w.ID, w.RunID, w.Visit))
		}
		a.collectChildReportDeliveryLocked(&child, visiting, state)
	}
}

func (a *Agent) storedChildReport(parent string, w AgentWorker, child *Snapshot, cleanup string, prior ...ChildReport) ChildReport {
	r := makeChildReport(parent, w, child, cleanup, a.store.reportDeliveryOutstanding(child))
	if strings.Contains(r.ReportPath, "&source_hash=") {
		raw := renderReportSnapshot(child, nil, ChildReportReceipts(*child, 0))
		fields := childMaskSourceFields(child)
		old, ok := priorChildMaskValues(r, raw, fields, prior, child.Messages)
		if !ok {
			// Retain the business receipt, but do not issue an unverified export.
			r.ReportPath = "/api/runs/" + r.SourceRunID
			return r
		}
		keys := append(a.contextSecrets(), a.store.reportSecretsFor(child, fields)...)
		r.ReportMask = reportMask(raw, secretSpellings(append(keys, old...)), reportCandidate{}, ReportArchive{})
		r.ReportFieldMasks = childMaskFields(raw, fields, r.ReportMask)
		body, _ := applyReportMask(raw, r.ReportMask)
		r.ReportPath += "&view_sha256=" + promptHash(body)
	}
	return r
}

func (a *Agent) deferForChildReportDelivery(s *Snapshot) (bool, error) {
	var state childReportWait
	a.collectChildReportDeliveryLocked(s, map[string]bool{}, &state)
	if len(state.pending) == 0 {
		return false, nil
	}
	s.Run.Status, s.Run.PauseReason = StatusRunning, ""
	if !state.active {
		// No business worker can make progress on these files. Keep the gate
		// durable instead of spending parent model requests on identical waits.
		s.Run.Status, s.Run.PauseReason = StatusPaused, "child_report_delivery_pending"
	}
	message := "Business results are retained; full delivery still requires the current source-bound Chinese and English file reports. Wait for active workers; explicitly resume the existing child for pending reports. Do not repeat target actions. " + strings.Join(state.pending, "; ")
	if len(s.Messages) == 0 || s.Messages[len(s.Messages)-1].Content != message {
		s.Messages = append(s.Messages, Message{Role: "user", Content: message, CreatedAt: time.Now().UTC()})
	}
	addEvent(s, "child_report_delivery_pending", "子任务核心结果已保留；等待报告交付", map[string]any{"pending": state.pending, "active_workers": state.active})
	return true, nil
}
