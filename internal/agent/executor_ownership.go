package agent

import (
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

// Called only inside the Action's Store.Update, never around external I/O.
func (a *Agent) executorOwnershipLocked(s *Snapshot, claimControl bool) ([]executorOwner, error) {
	if s.Run.ParentTaskID == "" {
		if a.workerRunID != "" || a.workerVisit != 0 {
			return nil, fmt.Errorf("executor worker lifecycle does not own run %s", s.Run.ID)
		}
		if err := a.checkRootExecutionIsolationLocked(s); err != nil {
			return nil, err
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
		_, active := localWorkerOwner(&parent, child, manifest.WorkerID, visit)
		if !active {
			task, err := planTask(&parent, child.Run.ParentTaskID)
			if err != nil || !taskDone(*task) || task.WorkerID != manifest.WorkerID || task.ChildRunID != child.Run.ID || current.Visit != visit || !reportBusinessContinuing(parent.Run.ID, current, child) {
				return nil, fmt.Errorf("executor worker visit or ownership changed for run %s", child.Run.ID)
			}
		}
		parentTask, err := planTask(&parent, child.Run.ParentTaskID)
		if err != nil {
			return nil, err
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

// A plan key is a declaration, not confinement of an opaque command. Until an
// adapter binds its actual write target, do not overlap root effects with a
// live worker or a worker whose effects or resource cleanup are unknown.
func (a *Agent) checkRootExecutionIsolationLocked(root *Snapshot) error {
	check := func(node *Snapshot) error {
		registered := make(map[string]string, len(node.Workers))
		for _, w := range node.Workers {
			if workerUnsettled(node, w) {
				return &ExecutionIsolationError{Owner: node.Run.ID + "/" + w.TaskID}
			}
			registered[w.RunID] = w.TaskID
		}
		for _, t := range node.Plan.Tasks {
			// This includes the durable reservation before the Worker is registered.
			if t.Status == "uncertain" || t.Status == "running" && (node != root || t.ChildRunID != "") || t.ChildRunID != "" && registered[t.ChildRunID] != t.ID {
				return &ExecutionIsolationError{Owner: node.Run.ID + "/" + t.ID}
			}
		}
		if node != root && unresolvedWorkActions(node) {
			return &ExecutionIsolationError{Owner: node.Run.ID}
		}
		return nil
	}
	if err := check(root); err != nil || len(root.Workers) == 0 {
		return err
	}
	nodes, err := a.workerTreeLocked(root, root)
	if err != nil {
		return err
	}
	for _, node := range nodes[1:] {
		if err := check(node); err != nil {
			return err
		}
	}

	return nil
}

type ExecutionIsolationError struct{ Owner string }

func (e *ExecutionIsolationError) Error() string {
	return fmt.Sprintf("unscoped execution cannot overlap execution or unresolved cleanup owned by %s", e.Owner)
}

func (a *Agent) revalidateExecutorOwnershipLocked(s *Snapshot, action *Action, admitted []executorOwner, result *ToolResult) {
	current, err := a.executorOwnershipLocked(s, a.registry.claimControl(action.Name, action.Adapter))
	if err == nil && s.Run.ParentTaskID == "" && a.registry.claimControl(action.Name, action.Adapter) && len(admitted) == 1 && admitted[0].RunID == s.Run.ID {
		// Claim and completion change the root's bound task by design. The
		// root/worker isolation above and the transactional claim checks still apply.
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
	action.ExecutorOwnershipError = "executor ownership changed; in-flight external effects require verification: " + err.Error()
	addEvent(s, "action_executor_changed", "Worker 执行代次已变化；保留外部观察与占用，待核对", map[string]any{
		"call_id": action.CallID, "request_id": action.RequestID, "owners": admitted, "error": err.Error(),
	})
}
