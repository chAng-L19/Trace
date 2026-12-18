package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

var errDispatchInterrupted = errors.New("dispatcher stopped during preparation")

// DispatchTask reserves one child identity before publishing or executing it.
// Adapted from Muteki graph_intents.py owner-fenced admission and ARTEX goals.go.
func (a *Agent) DispatchTask(ctx context.Context, id, taskID string) (AgentWorker, error) {
	return a.dispatchTask(ctx, ctx, id, taskID)
}

func (a *Agent) dispatchTask(ctx, lifetime context.Context, id, taskID string) (AgentWorker, error) {
	return a.dispatchTaskWithClaim(ctx, ctx, lifetime, id, taskID)
}

// A normal foreground return stops new claims. Once the reservation is durable,
// preparation still follows the caller's cancellation and the worker lifecycle.
func (a *Agent) dispatchTaskWithClaim(claim, ctx, lifetime context.Context, id, taskID string) (AgentWorker, error) {
	if err := claim.Err(); err != nil {
		return AgentWorker{}, err
	}
	workerCtx, release, err := a.workers.begin(lifetime)
	if err != nil {
		return AgentWorker{}, err
	}
	launched := false
	defer func() {
		if !launched {
			release()
		}
	}()
	if err := workerCtx.Err(); err != nil {
		return AgentWorker{}, err
	}
	wid, err := newID()
	if err != nil {
		return AgentWorker{}, err
	}
	childID, err := newID()
	if err != nil {
		return AgentWorker{}, err
	}
	snap, unlock, err := a.reserveDispatchTask(claim, id, taskID, wid, childID)
	if err != nil {
		return AgentWorker{}, err
	}
	defer func() {
		if !launched {
			unlock()
		}
	}()
	abort := func(cause error) (AgentWorker, error) {
		return AgentWorker{}, errors.Join(cause, a.abortDispatchPreparation(id, taskID, wid, childID, cause))
	}
	task, _ := planTask(&snap, taskID)
	workerContext, err := a.newWorkerContext(&snap, *task)
	if err != nil {
		return abort(err)
	}
	workerContext.WorkerID, workerContext.RunID = wid, childID
	workerContext.MethodCandidates = a.recallWorkerMethods(&snap, task.Goal)
	inputs, err := taskInputAttachments(&snap, task.InputAttachmentIDs)
	if err != nil {
		return abort(err)
	}
	stageModel, err := a.stageModelSelection(*task)
	if err != nil {
		return abort(err)
	}
	_, err = a.CreateConfigured(task.Goal, RunConfiguration{runID: childID, workerTask: task, workerContext: workerContext, Requirements: task.Requirements, ModelSelection: stageModel, inheritedRun: &snap.Run, TreeBudget: &TreeBudget{}, role: "worker"}, inputs...)
	if err != nil {
		return abort(err)
	}
	w := AgentWorker{ID: wid, TaskID: taskID, RunID: childID, Status: "running", CleanupStatus: "pending", StartedAt: time.Now().UTC(), Visit: 1}
	err = a.registerPreparedWorker(ctx, workerCtx, id, w, workerContext)
	if err != nil {
		return abort(err)
	}
	launched = true
	go func() { defer release(); defer unlock(); a.runChild(workerCtx, id, w) }()
	return w, nil
}

// Publish the parent reservation and acquire the child's nonblocking lock under
// one Store fence. A failed publication creates no lock; recovery cannot see a
// committed reservation before its dispatcher owns the lock. A crash between
// the two leaves the ordinary, recoverable preparing reservation.
func (a *Agent) reserveDispatchTask(ctx context.Context, id, taskID, wid, childID string) (Snapshot, func(), error) {
	store := a.store
	started := time.Now()
	store.mu.Lock()
	store.diagnostics.record(storeMutexWait, started, 0)
	defer store.mu.Unlock()
	release, err := store.acquireStoreLock()
	if err != nil {
		return Snapshot{}, nil, err
	}
	defer release()
	snap, err := a.claimTaskWithChild(ctx, id, taskID, wid, 30, childID, store.updateLocked)
	if err != nil {
		return Snapshot{}, nil, err
	}
	unlock, err := store.AcquireRunLock(childID)
	if err != nil {
		return Snapshot{}, nil, fmt.Errorf("lock reserved child %s for %s/%s: %w", childID, id, taskID, err)
	}
	return snap, unlock, nil
}

// Registration rechecks the child under the same Store fence as publication.
func (a *Agent) registerPreparedWorker(ctx, lifetime context.Context, id string, w AgentWorker, workerContext *WorkerContext) error {
	if a.beforeDispatchRegistration != nil {
		a.beforeDispatchRegistration(ctx, id)
	}
	_, err := a.store.Update(id, func(s *Snapshot) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if ctx.Value(continuedDispatchKey{}) == true && !hasString(s.Plan.ContinuousDispatch, w.TaskID) {
			return &schedulingCandidateChangedError{TaskID: w.TaskID}
		}
		if err := a.checkTaskAdmissionLocked(s); err != nil {
			return err
		}
		t, err := planTask(s, w.TaskID)
		if err != nil {
			return err
		}
		if t.WorkerID != w.ID || t.ChildRunID != w.RunID || t.Status != "running" || t.DispatchPhase != "preparing" {
			return fmt.Errorf("dispatch identity changed")
		}
		child, err := a.store.loadRawLocked(w.RunID)
		if err != nil {
			return err
		}
		if child.Run.Deleted || child.Run.ParentRunID != id || child.Run.ParentTaskID != w.TaskID || child.WorkerContext == nil || child.WorkerContext.WorkerID != w.ID || child.WorkerContext.RunID != w.RunID {
			return fmt.Errorf("dispatch child identity changed before registration")
		}
		if child.Run.Status != StatusCreated {
			return fmt.Errorf("dispatch child is no longer ready: %s", child.Run.Status)
		}
		blocked, err := a.taskPrerequisitesLocked(s, *t)
		if err != nil {
			return err
		}
		if blocked != nil {
			return blocked
		}
		if err := a.checkContinuationsLocked(s, *t); err != nil {
			return err
		}
		if err := a.claimResourcesLocked(ctx, s, *t, false, true); err != nil {
			return err
		}
		if err := a.checkWorkerCapacityLocked(s, 0); err != nil {
			return err
		}
		if err := a.checkDispatchWindowLocked(s); err != nil {
			return err
		}
		if err := a.validateHandoffManifestLocked(s, *t, workerContext.Handoffs); err != nil {
			return err
		}
		// StopWorkers cancels the worker lifetime, not necessarily the caller.
		if err := errors.Join(ctx.Err(), lifetime.Err()); err != nil {
			return err
		}
		t.DispatchPhase = ""
		t.LeaseUntil = time.Now().UTC().Add(30 * time.Second)
		s.Workers = append(s.Workers, w)
		addEvent(s, "task_dispatch_settled", "任务派发准备已结算", *t)
		addEvent(s, "worker_started", "子智能 worker 已启动", w)
		return nil
	})
	return err
}

// The caller owns the child's execution lock. Parent and child commits are
// recoverable stages, not a cross-snapshot atomic transaction.
func (a *Agent) abortDispatchPreparation(id, taskID, workerID, childID string, cause error) error {
	_, err := a.store.Update(id, func(s *Snapshot) error {
		task, err := planTask(s, taskID)
		if err != nil {
			return err
		}
		if task.WorkerID != workerID || task.ChildRunID != childID || task.DispatchPhase != "preparing" || task.Status != "running" {
			return fmt.Errorf("dispatch identity changed before abort")
		}
		for _, w := range s.Workers {
			if w.ID == workerID || w.RunID == childID {
				return fmt.Errorf("dispatch already registered; recover its worker")
			}
		}
		explicitCancellation := false
		child, loadErr := a.store.loadRawLocked(childID)
		if loadErr != nil && !errors.Is(loadErr, os.ErrNotExist) {
			return loadErr
		}
		if loadErr == nil {
			if child.Run.Deleted || child.Run.ParentRunID != id || child.Run.ParentTaskID != taskID || child.WorkerContext == nil || child.WorkerContext.WorkerID != workerID || child.WorkerContext.RunID != childID {
				return fmt.Errorf("dispatch child identity changed")
			}
			if len(child.Requests) > 0 || len(child.Actions) > 0 || len(child.Workers) > 0 || len(child.Evidence) > 0 || len(pendingToolCalls(&child)) > 0 || toolCleanupError(child) != nil || child.Run.Status != StatusCreated && child.Run.Status != StatusCancelled {
				task.Status, task.Error = "uncertain", "dispatch preparation contains execution state; inspect before recovery"
				task.DispatchPhase = ""
				addEvent(s, "task_dispatch_settled", "任务派发准备需要人工核查", *task)
				addEvent(s, "worker_dispatch_uncertain", task.Error, *task)
				return nil
			}
			cancellation := map[string]string{"reason": "dispatch_preparation_aborted", "parent_run_id": id, "task_id": taskID, "worker_id": workerID, "child_run_id": childID}
			if child.Run.Status == StatusCancelled {
				explicitCancellation = true
				for i := len(child.Events) - 1; i >= 0; i-- {
					if child.Events[i].Type == "run_cancelled" {
						explicitCancellation = valueHash(child.Events[i].Data) != valueHash(cancellation)
						break
					}
				}
			}
			if child.Run.Status != StatusCancelled {
				child.Run.Status = StatusCancelled
				child.Run.UpdatedAt = time.Now().UTC()
				addEvent(&child, "run_cancelled", "未启动的派发已中止", cancellation)
				if err := a.store.saveLocked(child); err != nil {
					return err
				}
			}
		}
		previousWorker, previousRun := task.WorkerID, task.ChildRunID
		task.Status = "failed"
		if errors.Is(cause, errDispatchInterrupted) || errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) || errors.Is(cause, errWorkerCapacity) || dispatchPrerequisiteWait(cause) || isStopped(s.Run.Status) {
			task.Status = "pending"
		}
		if explicitCancellation {
			task.Status = "cancelled"
		}
		task.WorkerID, task.ChildRunID, task.DispatchPhase = "", "", ""
		task.LeaseUntil = time.Time{}
		task.Error = cause.Error()
		refreshFrontier(&s.Plan)
		addEvent(s, "task_dispatch_settled", "任务派发准备已收口", *task)
		addEvent(s, "worker_dispatch_aborted", "未启动的派发已收口", map[string]string{"task_id": taskID, "worker_id": previousWorker, "run_id": previousRun, "error": cause.Error()})
		return nil
	})
	return err
}
