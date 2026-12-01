package agent

import (
	"encoding/json"
	"fmt"

	"trace/internal/worker"
)

// Role describes responsibility, while registration and execution ownership
// independently govern calls. Selection only controls schema projection.
func (r *ToolRegistry) permitsRunTool(run Run, name, adapter string) bool {
	if run.Responsibility != "" && run.Responsibility != ResponsibilityWorker && run.Responsibility != ResponsibilityCoordinator {
		return false
	}
	tool, ok := r.Lookup(name)
	return ok && tool.Adapter == adapter
}

func (r *ToolRegistry) permitsRunCall(run Run, call ToolCall, adapter string) bool {
	return r.permitsRunTool(run, call.Name, adapter)
}

// Action ownership depends on the actual registered adapter and operation, not
// on which run roles may call it. Unknown and external tools require a fence.
func (r *ToolRegistry) requiresExecutionOwnership(name, adapter string) bool {
	return !r.registeredCoordinationTool(name, adapter)
}

func (r *ToolRegistry) registeredCoordinationTool(name, adapter string) bool {
	return coordinatorBuiltin(name) && r.registeredBuiltin(name, adapter)
}

func (r *ToolRegistry) registeredBuiltin(name, adapter string) bool {
	if adapter != "builtin" {
		return false
	}
	tool, ok := r.Lookup(name)
	return ok && tool.Adapter == "builtin"
}

func coordinatorBuiltin(name string) bool {
	switch name {
	case "tool_search", "tool_select", "search_sources", "skills_list",
		"artifact_read", "session_read",
		"plan", "task_dispose", "task_retry",
		"worker_dispatch", "worker_status", "worker_history", "worker_wait",
		"worker_message", "worker_resume", "worker_cancel", "worker_recover",
		"assets", "asset_upsert", "asset_relate",
		"verification_status", "request_input", "evidence_check",
		"finding_submit", "finding_review", "finding_retest",
		"evidence_chain_create", "evidence_chain_read", "evidence_chain_reference", "evidence_chain_search":
		return true
	}
	return false
}

func (a *Agent) runToolDefinitions(run Run, definitions []ToolDefinition) []ToolDefinition {
	out := make([]ToolDefinition, 0, len(definitions))
	for _, d := range definitions {
		tool, _ := a.registry.Lookup(d.Function.Name)
		if a.registry.permitsRunTool(run, d.Function.Name, tool.Adapter) {
			if run.Responsibility == ResponsibilityCoordinator && (d.Function.Name == "write" || d.Function.Name == "edit" || d.Function.Name == "read_skill") && (run.ToolSelection == nil || !hasString(run.ToolSelection.IDs, d.Function.Name)) {
				continue
			}
			out = append(out, d)
		}
	}
	return out
}

// Admission shares the existing intent/result ledger. Historical intents take
// precedence over role policy and must never become new attempts or denials.
func (a *Agent) toolAdmissionObservation(s *Snapshot, call ToolCall, adapter string) (bool, error) {
	if observed, err := appendHistoricalToolObservation(s, call, ""); observed || err != nil {
		return observed, err
	}
	if a.registry.permitsRunCall(s.Run, call, adapter) {
		return false, nil
	}
	result := ToolResult{ExitCode: -1, WorkerStatus: worker.StatusNotStarted,
		Error:      fmt.Sprintf("Run responsibility %q does not permit this call to %q via %q; it was not executed.", s.Run.Responsibility, call.Name, adapter),
		Diagnostic: &ToolDiagnostic{Code: "run_role_restricted", Summary: "This operation is outside the run’s admitted capabilities.", NextAction: "Select a currently registered capability and preserve its actual adapter identity; check execution ownership before taking over work."}}
	raw, err := json.Marshal(result)
	if err != nil {
		return false, err
	}
	appendToolResult(s, call.ID, string(raw), "runtime_observation")
	return true, nil
}

// Check before argument validation and adapter setup as well as at the final
// action boundary. Allowed fresh calls need no extra Store write.
func (a *Agent) observePendingToolAdmission(snap Snapshot, call ToolCall, adapter string) (Snapshot, bool, error) {
	needed := !a.registry.permitsRunCall(snap.Run, call, adapter) || hasHistoricalToolIntent(&snap, call)
	if !needed {
		return snap, false, nil
	}
	observed := false
	snap, err := a.store.Update(snap.Run.ID, func(s *Snapshot) error {
		if isStopped(s.Run.Status) {
			observed = true
			return nil
		}
		pending, ok := pendingToolCalls(s)[call.ID]
		if !ok || pending.Name != call.Name || pending.Arguments != call.Arguments {
			return fmt.Errorf("unknown pending tool call: %s", call.ID)
		}
		var err error
		observed, err = a.toolAdmissionObservation(s, pending, adapter)
		return err
	})
	return snap, observed, err
}

func hasHistoricalToolIntent(s *Snapshot, call ToolCall) bool {
	for _, action := range s.Actions {
		if action.CallID == call.ID && actionRequestMayMatchCurrent(s, action) {
			return true
		}
	}
	return false
}
