package agent

// This is a local observation, not a cached admission decision. Claim and
// registration recheck all ancestor budgets under the existing Store lock.
func schedulingWindow(s *Snapshot) map[string]any {
	view := map[string]any{
		"scope":    "local run; dispatch also checks every worker ancestor",
		"limited":  s.Run.Budget.MaxSeconds > 0,
		"guidance": "Respect operator priority. At each available slot or new observation, reconsider unvisited work and checkpointed work using observed progress, dependencies and the remaining global window; do not keep a stale initial ranking or let unproductive revisits starve executable first visits. Prefer a concrete next step over an unsupported success estimate. Estimate seconds for the next observable stage, not a new worker solving limit. Estimates inform planning; only the explicit time budget closes dispatch. expected_progress is not business success; acceptance requirements and cleanup remain independently verified.",
	}
	if s.Run.Budget.MaxSeconds > 0 {
		remaining := remainingBudget(s)
		reserve := checkpointReserve(s.Run.Budget)
		view["remaining_millis"] = max(int64(0), remaining.Milliseconds())
		view["checkpoint_reserve_millis"] = reserve.Milliseconds()
		view["available_millis"] = max(int64(0), (remaining - reserve).Milliseconds())
	}
	if s.Run.BudgetCheckpoint != nil {
		view["checkpoint"] = s.Run.BudgetCheckpoint
	}
	return view
}
