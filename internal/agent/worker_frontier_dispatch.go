package agent

// Sapper 7b75e6f lib/sapper.py frontier and Cairn 8e7e0ea scheduler/loop.py
// select ready work after settlement. Trace reuses its committed plan and
// ClaimTask/worker lifecycle; notifications carry no dispatch authority.
import (
	"context"
	"slices"
	"time"
)

type continuedDispatchKey struct{}
type continuedToolKey struct{}
type continuedToolSource struct {
	RequestID, CallID string
	StartedAt         time.Time
	Owners            []executorOwner
}

// Only the newly admitted executor supplies this in-memory identity. Saved
// started/uncertain Actions and a new listener alone never establish liveness.
func (a *Agent) liveContinuedTool(ctx context.Context, s *Snapshot, action Action) (bool, error) {
	source, ok := ctx.Value(continuedToolKey{}).(continuedToolSource)
	if !ok || ctx.Err() != nil || source.RequestID == "" || source.CallID == "" || action.RequestID != source.RequestID || action.CallID != source.CallID || !action.StartedAt.Equal(source.StartedAt) || action.Status != "started" || action.Result != nil || action.ExecutorOwnershipError != "" || action.ResourceCleanupError != "" || action.ResourceCleanupStatus != "" {
		return false, nil
	}
	current, err := a.executorOwnershipLocked(s, false)
	if err != nil {
		return false, err
	}
	if len(source.Owners) == 0 || !slices.Equal(source.Owners, current) {
		return false, &ExecutionIsolationError{Owner: s.Run.ID}
	}
	return true, nil
}

func filterContinuedFrontier(plan PlanState, candidates []string) []string {
	selected := make([]string, 0, len(candidates))
	for _, id := range candidates {
		if hasString(plan.ContinuousDispatch, id) {
			selected = append(selected, id)
		}
	}
	return selected
}

func (a *Agent) setContinuedDispatch(ctx context.Context, id, taskID string, enabled bool) error {
	_, err := a.store.Update(id, func(s *Snapshot) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := a.checkTaskAdmissionLocked(s); err != nil {
			return err
		}
		selected := []string{}
		if enabled {
			if taskID != "" {
				if _, err := planTask(s, taskID); err != nil {
					return err
				}
				selected = append(selected, taskID)
			} else {
				for _, task := range s.Plan.Tasks {
					if !taskDone(task) && !taskDisposed(task) {
						selected = append(selected, task.ID)
					}
				}
			}
		}
		s.Plan.ContinuousDispatch = selected
		addEvent(s, "worker_dispatch_intent_updated", "持续派发范围已保存", map[string]any{"task_ids": selected})
		return nil
	})
	return err
}

// Avoid a full admission attempt when the root's own running children already
// fill the tree. Every actual claim still checks the entire current tree.
func (a *Agent) continueObservedFrontier(claim, prepare context.Context, current Observation) (bool, error) {
	if len(current.Plan.ContinuousDispatch) == 0 || workerParentStopped(current.Run) {
		return false, nil
	}
	for _, id := range current.Plan.ContinuousDispatch {
		task, err := planTask(&Snapshot{Plan: current.Plan}, id)
		if err == nil && (task.Status == "blocked_capability" || hasString(current.Plan.Frontier, id)) {
			result, err := a.dispatchObservedFrontier(claim, prepare, context.Background(), current, true)
			return len(result.Workers) > 0, err
		}
	}
	return false, nil
}

// Joining the listener drains a reserved preparation, but closes admission
// immediately. Cancelling parent also interrupts the preparation itself.
func (a *Agent) startContinuedDispatch(parent context.Context, id string) (func() error, error) {
	return a.startContinuedDispatchWithPreparation(parent, parent, id)
}

func (a *Agent) startContinuedDispatchWithPreparation(parent, prepare context.Context, id string) (func() error, error) {
	changes, unsubscribe := a.store.SubscribeScheduling(id)
	before, err := a.store.Observe(id)
	if err != nil {
		unsubscribe()
		return nil, err
	}
	if len(before.Plan.ContinuousDispatch) == 0 || workerParentStopped(before.Run) {
		unsubscribe()
		return nil, nil
	}
	var rootChanges <-chan struct{}
	var rootUnsubscribe func()
	if before.Run.ParentTaskID != "" && before.Run.ParentRunID != "" {
		capacity, err := a.runtimeWorkerCapacityContext(parent, id)
		if err != nil {
			unsubscribe()
			return nil, err
		}
		rootChanges, rootUnsubscribe = a.store.SubscribeScheduling(capacity.RootRunID)
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan error, 1)
	go func() {
		defer unsubscribe()
		if rootUnsubscribe != nil {
			defer rootUnsubscribe()
		}
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				done <- ctx.Err()
				return
			default:
			}
			// A child receipt can outlive a failed parent commit, with no
			// scheduling hint or ready frontier until the receipt is applied.
			if err := a.reconcileWorkerSettlements(id); err != nil {
				done <- err
				return
			}
			current, err := a.store.Observe(id)
			if err != nil {
				done <- err
				return
			}
			if ctx.Err() != nil || workerParentStopped(current.Run) || len(current.Plan.ContinuousDispatch) == 0 {
				done <- nil
				return
			}
			if _, err := a.continueObservedFrontier(ctx, prepare, current); err != nil {
				done <- err
				return
			}
			select {
			case <-ctx.Done():
				done <- ctx.Err()
				return
			case <-changes:
			case <-rootChanges:
			case <-ticker.C:
			}
		}
	}()
	return func() error {
		cancel()
		err := <-done
		if parent.Err() == nil && piCancellationOnly(err, ctx) {
			return nil
		}
		return err
	}, nil
}
