package agent

import (
	"context"
	"fmt"
)

func (a *Agent) finishPiTurn(ctx context.Context, id string, request ModelRequest, response ModelResponse) (bool, error) {
	snap, err := a.store.Update(id, func(s *Snapshot) (updateErr error) {
		if isStopped(s.Run.Status) || s.Run.Status == StatusFailed || s.Run.Status == StatusCompleted {
			return nil
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		defer func() {
			if updateErr == nil && ctx.Err() != nil {
				updateErr = context.Cause(ctx)
			}
		}()
		if len(pendingToolCalls(s)) > 0 {
			return nil
		}
		if len(response.ToolCalls) > 0 {
			return nil
		}
		requestID := request.ID
		delivering := reportDeliveryPending(s)
		if !delivering {
			for _, event := range s.Events {
				if event.Type == "plan_updated" && event.Sequence > request.PlannerThrough && !request.CreatedAt.IsZero() && event.CreatedAt.After(request.CreatedAt) {
					s.Run.Status = StatusRunning
					addEvent(s, "completion_deferred", "模型请求后计划已更新，交回本轮新事实", map[string]int{"plan_sequence": event.Sequence})
					return nil
				}
			}
			steered := consumeMailbox(s, "steer")
			followed := consumeMailbox(s, "follow_up")
			if steered || followed {
				s.Run.Status = StatusRunning
				return nil
			}
			pending, err := a.pendingWorkerInput(s)
			if err != nil {
				return err
			}
			if pending {
				s.Run.Status = StatusRunning
				addEvent(s, "completion_deferred", "Worker 消息待处理，继续运行", nil)
				return nil
			}
		}
		s.Run.Status = StatusCompleted
		s.Run.Error = ""
		if workerReportOnly(ctx) {
			refreshResult(s)
			if !workerReportSourceCurrent(ctx, s) || !businessResultReady(s) {
				return fmt.Errorf("report delivery business source changed during translation")
			}
			if continueForReport(s) || isStopped(s.Run.Status) {
				return nil
			}
			if pending, err := a.deferForChildReportDelivery(s); err != nil || pending {
				if pending {
					s.Run.Status, s.Run.PauseReason = StatusPaused, "child_report_delivery_pending"
				}
				return err
			}
			if ready, err := a.finalReportFilesLocked(s); err != nil || !ready {
				return err
			}
			addEvent(s, "run_completed", "报告补交已完成；保留原业务 visit 与排队输入", map[string]string{"request_id": requestID, "prompt_hash": s.Run.PromptHash})
			return nil
		}
		if source, ok := ctx.Value(reportResumeKey{}).(string); ok {
			refreshResult(s)
			if workerBusinessSourceHash(s) != source {
				return fmt.Errorf("report delivery business source changed during translation")
			}
			if continueForReport(s) || isStopped(s.Run.Status) {
				return nil
			}
			if pending, err := a.deferForChildReportDelivery(s); err != nil || pending {
				if pending {
					s.Run.Status, s.Run.PauseReason = StatusPaused, "child_report_delivery_pending"
				}
				return err
			}
			if ready, err := a.finalReportFilesLocked(s); err != nil || !ready {
				return err
			}
			addEvent(s, "run_completed", "报告补交已完成；保留排队业务输入供独立恢复处理", map[string]string{"request_id": requestID, "prompt_hash": s.Run.PromptHash})
			return nil
		}
		if !delivering {
			if continueForEvidence(s) {
				return nil
			}
		} else {
			if pending, err := a.deferForChildReportDelivery(s); err != nil || pending {
				return err
			}
			if continueForReport(s) || isStopped(s.Run.Status) {
				return nil
			}
			if ready, err := a.finalReportFilesLocked(s); err != nil || !ready {
				return err
			}
		}
		// Sources may have been revoked while translation was pending. Once
		// delivery clears, apply the original business audit before terminating.
		if delivering && continueForEvidence(s) {
			return nil
		}
		// A report-only turn may have just completed delivery. Deliver any
		// queued business input only after the report gate is gone.
		if delivering {
			if a.reportWorkerVisit(s) {
				addEvent(s, "run_completed", "报告补交已完成；保留排队业务输入供独立恢复处理", map[string]string{"request_id": requestID, "prompt_hash": s.Run.PromptHash})
				return nil
			}
			steered := consumeMailbox(s, "steer")
			followed := consumeMailbox(s, "follow_up")
			if steered || followed {
				s.Run.Status = StatusRunning
				return nil
			}
			pending, err := a.pendingWorkerInput(s)
			if err != nil {
				return err
			}
			if pending {
				s.Run.Status = StatusRunning
				addEvent(s, "completion_deferred", "报告交付完成，继续处理待投递 Worker 消息", nil)
				return nil
			}
		}
		addEvent(s, "run_completed", "模型回复已保存", map[string]string{"request_id": requestID, "prompt_hash": s.Run.PromptHash})
		return nil
	})
	if err != nil {
		return false, err
	}
	if err := a.publishWorkerResult(id); err != nil {
		return false, err
	}
	return isStopped(snap.Run.Status) || snap.Run.Status == StatusCompleted || snap.Run.Status == StatusFailed, nil
}

// The Store callback owns source verification. Archive a newly completed body
// before checking files; an old receipt with missing bytes still needs repair.
func (a *Agent) finalReportFilesLocked(s *Snapshot) (bool, error) {
	if err := a.store.archiveReports(s); err != nil {
		return false, err
	}
	if a.store.ReportFilesComplete(s) {
		return true, nil
	}
	pauseReportDelivery(s, "report_delivery_error", "saved report files are missing or do not match their pinned receipt; explicitly repair report files before resuming delivery")
	return false, nil
}

// A coordinator which ends its turn yields to live children, rather than
// spending another model turn on the same incomplete-completion audit.
func (a *Agent) waitPiWorkers(ctx context.Context, id string) error {
	s, err := a.store.Load(id)
	if err != nil {
		return err
	}
	if s.Run.Status != StatusRunning || reportDeliveryPending(&s) || s.Run.BudgetCheckpoint != nil || planDispositionFailure(&s) != "" || len(pendingToolCalls(&s)) > 0 || runningChildCount(s.Workers) == 0 {
		return nil
	}
	for _, m := range s.Mailbox {
		if m.Pending() && (m.Kind == "steer" || m.Kind == "follow_up") {
			return nil
		}
	}
	if pending, err := a.pendingWorkerInput(&s); err != nil || pending {
		return err
	}
	baseline := Observation{Run: s.Run, Plan: s.Plan, Workers: s.Workers}
	for {
		var reason string
		if _, err := a.waitWorkersSince(ctx, id, 300, &reason, &baseline); err != nil {
			return err
		}
		if reason != "timeout" {
			return nil
		}
	}
}
