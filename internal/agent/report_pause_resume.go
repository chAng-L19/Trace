package agent

// Operator control still stops every worker. Only explicit Run may recover the
// child-report phase recorded by that same pause transaction.
func childReportResumePending(s *Snapshot) bool {
	if waitingForChildReports(s.Run) {
		return true
	}
	if s.Run.Deleted || s.Run.Status != StatusPaused || s.Run.PauseReason != "operator_pause" {
		return false
	}
	for i := len(s.Events) - 1; i >= 0; i-- {
		event := s.Events[i]
		switch event.Type {
		case "run_paused":
			data, ok := event.Data.(map[string]any)
			return ok && event.Sequence > 0 && data["report_pause_reason"] == "child_report_delivery_pending"
		case "run_started", "run_completed", "run_cancelled", "run_failed":
			return false
		}
	}
	return false
}
