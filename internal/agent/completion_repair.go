package agent

import (
	"time"
)

func deferResultReferenceRepair(s *Snapshot, reasons []string) bool {
	if !resultFormatRepairOnly(s) {
		return false
	}
	final, _ := finalReportContent(s)
	if claim := traceResultClaim(final); claim == nil || claim.Status != "success" {
		return false
	}
	if reason := budgetReason(s, "model"); reason != "" {
		pauseBudget(s, reason)
		return true
	}
	// Each repair uses the same pi conversation and explicit run budget. A
	// repeated formatting error is feedback, not an implicit retry limit.
	s.Run.Status, s.Run.PauseReason = StatusRunning, ""
	s.Messages = append(s.Messages, Message{Role: "user", Content: "Runtime completion audit: the required outcome observations and answer values already validate; only the listed result references need correction. Repair the result JSON using the existing evidence ledger. Do not repeat target requests to fix bookkeeping or omitted top-level references. Keep the original user requirements and required reports. " + resultValidationRepairContext(s), CreatedAt: time.Now().UTC()})
	addEvent(s, "completion_reference_repair", "复用已有观察修复结果引用", map[string]any{"reasons": reasons, "validation_issues": s.Result.ValidationIssues})
	return true
}
