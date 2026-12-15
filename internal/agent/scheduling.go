package agent

// Sources: Muteki c60c8fee coordinator_schedule_dispatch.py:30-45,89-140,185-201
// (AGPL-3.0). Trace keeps its own Store transaction and explicit resource keys;
// missing prerequisites never create a child, and storage failures are not gaps.
import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"trace/internal/worker"
)

// ARTEX community 6997a466 task_control.go keeps terminal lifecycle changes
// behind explicit admission. Metadata edits never implicitly reopen execution.
func (a *Agent) checkTaskAdmissionLocked(s *Snapshot) error {
	if workerParentStopped(s.Run) {
		return fmt.Errorf("parent run is stopped: %s", s.Run.Status)
	}
	return a.checkWorkerAncestors(s)
}

type TaskBlockedError struct {
	TaskID          string   `json:"task_id"`
	MissingToolIDs  []string `json:"missing_tool_ids,omitempty"`
	MissingAssetIDs []string `json:"missing_asset_ids,omitempty"`
}

func (e *TaskBlockedError) Error() string {
	return fmt.Sprintf("task %s blocked: required tools %v; required assets %v", e.TaskID, e.MissingToolIDs, e.MissingAssetIDs)
}

type schedulingCandidateChangedError struct{ TaskID string }

func (e *schedulingCandidateChangedError) Error() string {
	return "scheduling candidate changed: " + e.TaskID + "; observe the current plan"
}

type ResourceBusyError struct{ TaskID, OwnerTaskID, Key string }

func (e *ResourceBusyError) Error() string {
	return fmt.Sprintf("task %s waits for resource %s held by %s", e.TaskID, e.Key, e.OwnerTaskID)
}

func sameTaskSchedulingContract(a, b PlanTask) bool {
	if !slices.Equal(a.ContextEvidenceIDs, b.ContextEvidenceIDs) {
		return false
	}
	return a.EstimatedSeconds == b.EstimatedSeconds && a.ExpectedProgress == b.ExpectedProgress &&
		slices.Equal(a.HandoffTaskIDs, b.HandoffTaskIDs) && slices.Equal(a.ResourceKeys, b.ResourceKeys) &&
		slices.Equal(a.RequiredToolIDs, b.RequiredToolIDs) &&
		slices.Equal(a.RequiredAssetIDs, b.RequiredAssetIDs) &&
		slices.Equal(a.ExpectedArtifacts, b.ExpectedArtifacts)
}

func taskOwnsResources(s *Snapshot, task PlanTask) bool {
	if task.Status == "running" || task.Status == "uncertain" {
		return true
	}
	for _, w := range s.Workers {
		if w.TaskID == task.ID && (w.Status == "running" || w.CleanupStatus != "completed") {
			return true
		}
	}
	return false
}

func (r *ToolRegistry) claimControl(name, adapter string) bool {
	return (name == "task_claim" || name == "task_complete") && r.registeredBuiltin(name, adapter)
}

func (r *ToolRegistry) unresolvedExecution(action Action) bool {
	if toolCleanupError(Snapshot{Actions: []Action{action}}) != nil {
		return true
	}
	if !r.requiresExecutionOwnership(action.Name, action.Adapter) || r.claimControl(action.Name, action.Adapter) {
		return false
	}
	return action.Status == "started" || action.Status == "uncertain" || action.Status == "result_ready"
}

// worker.Run returns terminal status only after waiting for the process and
// finishing its resource domain; cleanup failures are persisted separately.
func settledExecResourceOwner(actions []Action, action Action, runID string) bool {
	if action.Adapter != "exec" || action.Name != "exec" || action.Status != "uncertain" ||
		action.RequestID == "" || action.CallID == "" || action.FinishedAt.IsZero() || action.Result == nil ||
		action.ResourceRoot == "" || action.ResourceRootIdentity == "" || action.ResourceOwner == "" ||
		action.ResourceOwner != worker.ResourceOwner(runID, action.RequestID, action.CallID) ||
		action.Result.WorkerResourceOwner != action.ResourceOwner || action.Result.WorkerPID <= 0 ||
		action.ExecutorOwnershipError != "" || action.ResourceCleanupError != "" || action.Result.WorkerCleanupError != "" ||
		action.ResourceCleanupStatus != "" && action.ResourceCleanupStatus != "completed" {
		return false
	}
	matches := 0
	for _, recorded := range actions {
		if recorded.RequestID == action.RequestID && recorded.CallID == action.CallID {
			matches++
		}
	}
	if matches != 1 {
		return false
	}
	switch action.Result.WorkerStatus {
	case worker.StatusCompleted, worker.StatusFailed, worker.StatusCancelled, worker.StatusTimedOut, worker.StatusUncertain:
		return true
	default:
		return false
	}
}

func (a *Agent) taskResourcesLocked(s *Snapshot, candidate PlanTask) error {
	return a.claimResourcesLocked(context.Background(), s, candidate, false, false)
}

// local is set only by localWorkerClaimLocked in this Store transaction. It
// reuses the current executor, not an ancestor's permission to start a child.
func (a *Agent) claimResourcesLocked(ctx context.Context, s *Snapshot, candidate PlanTask, local, child bool) error {
	root, _, err := a.resolveTreeRootLocked(s)
	if err != nil {
		return err
	}
	// Retained effects need reconciliation. An independent child may start
	// alongside the exact Action currently owned by this tool invocation.
	for _, action := range s.Actions {
		if a.registry.unresolvedExecution(action) {
			if settledExecResourceOwner(s.Actions, action, s.Run.ID) {
				continue
			}
			if child {
				live, err := a.liveContinuedTool(ctx, s, action)
				if err != nil {
					return err
				}
				if live {
					continue
				}
			}
			return &ExecutionIsolationError{Owner: s.Run.ID}
		}
	}
	if len(candidate.ResourceKeys) == 0 {
		return nil
	}
	nodes, err := a.workerTreeLocked(root, s)
	if err != nil {
		return err
	}
	for _, node := range nodes {
		for _, owner := range node.Plan.Tasks {
			if node.Run.ID == s.Run.ID && owner.ID == candidate.ID {
				continue
			}
			for _, key := range candidate.ResourceKeys {
				if !hasString(owner.ResourceKeys, key) {
					continue
				}
				if local && node.Run.ID == s.Run.ParentRunID && owner.ID == s.Run.ParentTaskID {
					break
				}
				held := taskOwnsResources(node, owner)
				if !held && owner.ChildRunID == "" {
					held = localWorkSourceUnresolved(node, owner)
				}
				if !held && owner.ChildRunID != "" {
					source, err := a.store.loadLocked(owner.ChildRunID)
					if err != nil && !errors.Is(err, os.ErrNotExist) {
						return fmt.Errorf("read resource owner %s/%s: %w", node.Run.ID, owner.ID, err)
					}
					held = err != nil || unresolvedWorkActions(&source)
				}
				if held {
					return &ResourceBusyError{candidate.ID, node.Run.ID + "/" + owner.ID, key}
				}
				break
			}
		}
	}
	return nil
}

// Must run under Store.Update; loadLocked avoids a second lock acquisition.
func (a *Agent) taskPrerequisitesLocked(s *Snapshot, task PlanTask) (*TaskBlockedError, error) {
	gap := &TaskBlockedError{TaskID: task.ID}
	for _, id := range task.RequiredToolIDs {
		if _, ok := a.registry.Lookup(id); !ok {
			gap.MissingToolIDs = append(gap.MissingToolIDs, id)
		}
	}
	for _, id := range task.RequiredAssetIDs {
		asset := contextAsset(s, id)
		if asset == nil || asset.Scope == "excluded" {
			gap.MissingAssetIDs = append(gap.MissingAssetIDs, id)
			continue
		}
		if asset.SourceRunID == "" || asset.SourceRunID == s.Run.ID {
			continue
		}
		registered := false
		for _, w := range s.Workers {
			registered = registered || w.RunID == asset.SourceRunID
		}
		if !registered {
			gap.MissingAssetIDs = append(gap.MissingAssetIDs, id)
			continue
		}
		source, err := a.store.loadLocked(asset.SourceRunID)
		if errors.Is(err, os.ErrNotExist) {
			gap.MissingAssetIDs = append(gap.MissingAssetIDs, id)
			continue
		}
		if err != nil {
			return nil, err
		}
		if source.Run.Deleted || source.Run.ParentRunID != s.Run.ID {
			gap.MissingAssetIDs = append(gap.MissingAssetIDs, id)
		}
	}
	if len(gap.MissingToolIDs)+len(gap.MissingAssetIDs) == 0 {
		return nil, nil
	}
	return gap, nil
}

// An observation of this pass, not persisted task or retry state.
type FrontierDispatchResult struct {
	Workers        []AgentWorker     `json:"workers"`
	Blockers       []DispatchBlocker `json:"blockers,omitempty"`
	State          string            `json:"state"`
	nestedCapacity *WorkerCapacityError
}

type DispatchBlocker struct {
	TaskID string `json:"task_id"`
	Kind   string `json:"kind"`
	WakeOn string `json:"wake_on"`
	Detail string `json:"detail"`
}

func dispatchPrerequisiteWait(err error) bool {
	return collectDispatchBlockers(err, "", nil)
}

// Inspect every joined cause. A prerequisite alongside a storage or cleanup
// failure must surface as a failure, even if one leaf is a capacity error.
func collectDispatchBlockers(err error, taskID string, out *[]DispatchBlocker) bool {
	var kind, wake string
	switch e := err.(type) {
	case *WorkerCapacityError:
		if out == nil {
			return false // handled separately from a skippable single-task prerequisite
		}
		*out = append(*out, DispatchBlocker{taskID, "capacity", "tree_capacity_change", fmt.Sprintf("root %s: %d occupied, capacity %d", e.RootRunID, e.Active, e.Capacity)})
		return true
	case *TaskBlockedError:
		kind, wake = "prerequisite", "required_tool_or_asset_change"
	case *ResourceBusyError, *ExecutionIsolationError:
		kind, wake = "resource_busy", "owner_or_cleanup_change"
	case *HandoffNotReadyError:
		kind, wake = "handoff", "source_checkpoint"
	case *CheckpointWindowError:
		kind, wake = "budget_window", "explicit_budget_or_plan_change"
	case *schedulingCandidateChangedError:
		kind, wake = "candidate_changed", "plan_or_worker_change"
	case *TreeBudgetError:
		kind, wake = "tree_budget", "explicit_budget_or_plan_change"
	case *WorkAlreadyResolvedError:
		kind, wake = "already_verified", "none"
	case interface{ Unwrap() []error }:
		causes := e.Unwrap()
		for _, cause := range causes {
			if !collectDispatchBlockers(cause, taskID, out) {
				return false
			}
		}
		return len(causes) > 0
	case interface{ Unwrap() error }:
		return collectDispatchBlockers(e.Unwrap(), taskID, out)
	default:
		return false
	}
	if out != nil {
		*out = append(*out, DispatchBlocker{taskID, kind, wake, err.Error()})
	}
	return true
}
