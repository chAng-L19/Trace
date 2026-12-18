package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

type executorOwner struct {
	RunID       string `json:"run_id"`
	ParentRunID string `json:"parent_run_id"`
	TaskID      string `json:"task_id"`
	WorkerID    string `json:"worker_id"`
	Visit       uint64 `json:"visit"`
}

type executorLifecycle struct {
	owner executorOwner
	done  <-chan struct{}
}

// Only runChildOperation binds this proof while its caller owns the Run lock.
func (a *Agent) bindExecutorLifecycle(ctx context.Context, parentID string, w AgentWorker) {
	a.executorLifecycles = append(slices.Clone(a.executorLifecycles), executorLifecycle{
		owner: executorOwner{w.RunID, parentID, w.TaskID, w.ID, w.Visit},
		done:  ctx.Done(),
	})
}

func (a *Agent) executorLifecycleOwnsLocked(owner executorOwner, child *Snapshot) (bool, error) {
	if child.Run.Status != StatusRunning && child.Run.Status != StatusWaitingTool {
		return false, nil
	}
	return a.executorLifecycleLockHeldLocked(owner)
}

func (a *Agent) executorLifecycleLockHeldLocked(owner executorOwner) (bool, error) {
	for _, lifecycle := range a.executorLifecycles {
		if lifecycle.owner != owner || lifecycle.done == nil {
			continue
		}
		select {
		case <-lifecycle.done:
			return false, nil
		default:
		}
		unlock, err := a.store.AcquireRunLock(owner.RunID)
		if err == nil {
			unlock()
			return false, nil
		}
		if !errors.Is(err, ErrRunLockBusy) {
			return false, fmt.Errorf("check executor lifecycle lock: %w", err)
		}
		select {
		case <-lifecycle.done:
			return false, nil
		default:
			return true, nil
		}
	}
	return false, nil
}

// Called only inside the Action's Store.Update, never around external I/O.
func (a *Agent) executorOwnershipLocked(s *Snapshot, claimControl bool) ([]executorOwner, error) {
	if s.Run.ParentTaskID == "" {
		if a.workerRunID != "" || a.workerVisit != 0 {
			return nil, fmt.Errorf("executor worker lifecycle does not own run %s", s.Run.ID)
		}
		root := executorOwner{RunID: s.Run.ID}
		var claims int
		var leaseUntil time.Time
		for _, task := range s.Plan.Tasks {
			if task.ChildRunID == "" && task.Status == "running" {
				claims++
				leaseUntil = task.LeaseUntil
				root.TaskID, root.WorkerID, root.Visit = task.ID, task.WorkerID, task.LocalWorkerVisit
				if err := a.executorContinuationSourcesLocked(s, task, s.Run.ID); err != nil {
					return nil, err
				}
			}
		}
		// The Action is bound to a task only for a unique local claim. A lease
		// heartbeat changes its deadline, not its identity.
		if claims > 1 && !claimControl {
			return nil, &ExecutionIsolationError{Owner: s.Run.ID}
		}
		if claims != 1 {
			root = executorOwner{RunID: s.Run.ID}
		} else if root.WorkerID == "" || !leaseUntil.After(time.Now()) {
			return nil, &ExecutionIsolationError{Owner: s.Run.ID + "/" + root.TaskID}
		}
		return []executorOwner{root}, nil
	}
	if a.workerRunID != s.Run.ID || a.workerVisit == 0 {
		return nil, fmt.Errorf("executor requires the current worker lifecycle identity")
	}
	var owners []executorOwner
	seen := map[string]bool{s.Run.ID: true}
	child := s
	for child.Run.ParentTaskID != "" {
		manifest := child.WorkerContext
		if manifest == nil || manifest.WorkerID == "" || manifest.RunID != child.Run.ID || manifest.ParentRunID != child.Run.ParentRunID || manifest.TaskID != child.Run.ParentTaskID {
			return nil, fmt.Errorf("executor worker context does not match run %s", child.Run.ID)
		}
		if seen[child.Run.ParentRunID] {
			return nil, fmt.Errorf("executor worker ancestry contains a cycle")
		}
		seen[child.Run.ParentRunID] = true
		parent, err := a.store.loadRawLocked(child.Run.ParentRunID)
		if err != nil {
			return nil, fmt.Errorf("load executor ancestor: %w", err)
		}
		if workerParentStopped(parent.Run) && !reportPause(parent.Run) || child.Run.Deleted {
			return nil, fmt.Errorf("executor worker ancestor or run %s is stopped", child.Run.ID)
		}
		var current AgentWorker
		for _, w := range parent.Workers {
			if w.ID == manifest.WorkerID && w.RunID == child.Run.ID && w.TaskID == child.Run.ParentTaskID {
				current = w
				break
			}
		}
		visit := current.Visit
		if child == s {
			visit = a.workerVisit
		}
		parentTask, err := planTask(&parent, child.Run.ParentTaskID)
		if err != nil {
			return nil, err
		}
		_, active := localWorkerIdentity(&parent, child, manifest.WorkerID, visit)
		if !active {
			if !taskDone(*parentTask) || parentTask.WorkerID != manifest.WorkerID || parentTask.ChildRunID != child.Run.ID || current.Visit != visit || !reportBusinessContinuing(parent.Run.ID, current, child) {
				return nil, fmt.Errorf("executor worker visit or ownership changed for run %s", child.Run.ID)
			}
		} else if !parentTask.LeaseUntil.After(time.Now()) {
			owner := executorOwner{child.Run.ID, parent.Run.ID, child.Run.ParentTaskID, manifest.WorkerID, visit}
			// A delayed heartbeat cannot revoke the exact live, locked visit.
			owned, err := a.executorLifecycleOwnsLocked(owner, child)
			if err != nil {
				return nil, err
			}
			if !owned {
				return nil, fmt.Errorf("executor worker lease expired for run %s (worker %s visit %d, lease_until %s); current active lifecycle and run lock are not proven", owner.RunID, owner.WorkerID, owner.Visit, parentTask.LeaseUntil.UTC().Format(time.RFC3339Nano))
			}
		}
		if err := a.executorContinuationSourcesLocked(&parent, *parentTask, s.Run.ID); err != nil {
			return nil, err
		}
		for _, task := range child.Plan.Tasks {
			if task.LocalExecution && (task.Status == "running" || task.Status == "uncertain") {
				if err := a.executorContinuationSourcesLocked(child, task, s.Run.ID); err != nil {
					return nil, err
				}
			}
			if task.LocalExecution && (task.Status == "running" || task.Status == "uncertain") && (task.WorkerID != manifest.WorkerID || task.LocalWorkerVisit != visit) {
				return nil, fmt.Errorf("executor local task %s belongs to a previous worker visit", task.ID)
			}
		}
		owners = append(owners, executorOwner{child.Run.ID, parent.Run.ID, child.Run.ParentTaskID, manifest.WorkerID, visit})
		child = &parent
	}
	return owners, nil
}

type ExecutionIsolationError struct{ Owner string }

func (e *ExecutionIsolationError) Error() string {
	return fmt.Sprintf("execution claim is unavailable or ambiguous for %s", e.Owner)
}

func (a *Agent) revalidateExecutorOwnershipLocked(s *Snapshot, action *Action, admitted []executorOwner, result *ToolResult) {
	// worker.Run waits and finishes the owned domain before returning a terminal
	// receipt. Record that cleanup independently of the executor lease and effects.
	if result.WorkerCleanupError == "" && terminalExecReceipt(s.Run.ID, action, result) {
		action.ResourceCleanupStatus = "completed"
	}
	current, err := a.executorOwnershipLocked(s, a.registry.claimControl(action.Name, action.Adapter))
	if err == nil && s.Run.ParentTaskID == "" && a.registry.claimControl(action.Name, action.Adapter) && len(admitted) == 1 && admitted[0].RunID == s.Run.ID {
		// Claim and completion change the root's bound task by design. The
		// transactional claim checks still apply.
		return
	}
	if err == nil && !slices.Equal(admitted, current) {
		err = fmt.Errorf("executor claim or worker ancestry changed during execution")
	}
	if err == nil {
		return
	}
	// A local fence cannot recall a sent request. Keep its raw receipt and
	// record the ownership hold independently of process cleanup.
	result.OutcomeUncertain = true
	action.ExecutorOwnershipError = "executor ownership is unconfirmed; in-flight external effects require verification: " + err.Error()
	addEvent(s, "action_executor_changed", "Worker 执行归属未确认；保留外部观察与占用，待核对", map[string]any{
		"call_id": action.CallID, "request_id": action.RequestID, "owners": admitted, "error": err.Error(),
	})
}
