package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestSchedulingExplicitResourcesAndUnknownCleanup(t *testing.T) {
	a, store := newTestAgent(t, MockProvider{})
	id := createTestRun(t, a)
	tasks := []PlanTask{{ID: "a", Goal: "shared write", ResourceKeys: []string{"file:common"}}, {ID: "b", Goal: "same write", ResourceKeys: []string{"file:common"}}}
	for i := 0; i < 4; i++ {
		tasks = append(tasks, PlanTask{ID: fmt.Sprintf("independent-%d", i), Goal: "independent directory", ResourceKeys: []string{fmt.Sprintf("dir:%d", i)}})
	}
	if _, err := a.SetPlan(id, tasks); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ClaimTask(id, "a", "owner", 30); err != nil {
		t.Fatal(err)
	}
	var busy *ResourceBusyError
	if _, err := a.ClaimTask(id, "b", "other", 30); !errors.As(err, &busy) {
		t.Fatalf("shared write admitted: %v", err)
	}
	for i := 0; i < 4; i++ {
		if _, err := a.ClaimTask(id, fmt.Sprintf("independent-%d", i), fmt.Sprintf("worker-%d", i), 30); err != nil {
			t.Fatal(err)
		}
	}
	child, err := a.Create("cleanup fixture")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Update(child.Run.ID, func(s *Snapshot) error { s.Run.ParentRunID, s.Run.ParentTaskID = id, "a"; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(id, func(s *Snapshot) error {
		s.Plan.Tasks[0].Status = "failed"
		s.Workers = append(s.Workers, AgentWorker{ID: "owner", TaskID: "a", RunID: child.Run.ID, Status: "failed", CleanupStatus: "unknown"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.CompleteTask(id, "independent-0", "worker-0", "completed", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ClaimTask(id, "b", "other", 30); !errors.As(err, &busy) {
		t.Fatalf("unknown cleanup released resource: %v", err)
	}
	if _, err := store.Update(id, func(s *Snapshot) error { s.Workers[0].CleanupStatus = "completed"; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ClaimTask(id, "b", "other", 30); err != nil {
		t.Fatal(err)
	}
}

func TestSchedulingPrerequisitesSkipHeadAndRestore(t *testing.T) {
	p := &blockingProvider{entered: make(chan struct{}, 2), release: make(chan struct{}, 2)}
	a, store := newTestAgent(t, p)
	id := createTestRun(t, a)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := a.StopWorkers(ctx); err != nil {
			t.Error(err)
		}
	})
	tasks := []PlanTask{{ID: "missing", Goal: "requires explicit input", Priority: 10, RequiredAssetIDs: []string{"input"}, RequiredToolIDs: []string{"not-installed"}}, {ID: "ready", Goal: "optional input does not block", AssetIDs: []string{"absent-optional"}}}
	if _, err := a.SetPlan(id, tasks); err != nil {
		t.Fatal(err)
	}
	result, err := a.DispatchFrontierResult(context.Background(), id)
	if err != nil || result.State != "dispatched" || len(result.Workers) != 1 || result.Workers[0].TaskID != "ready" || len(result.Blockers) != 1 || result.Blockers[0].TaskID != "missing" || result.Blockers[0].Kind != "prerequisite" {
		t.Fatalf("frontier omitted ready work or simultaneous blocker: %+v %v", result, err)
	}
	select {
	case <-p.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("independent child did not start")
	}
	s, _ := store.Load(id)
	if s.Plan.Tasks[0].Status != "blocked_capability" || s.Plan.Tasks[0].WorkerID != "" || s.Plan.Tasks[0].ChildRunID != "" || len(s.Workers) != 1 {
		t.Fatalf("preflight claimed/created: %+v", s.Plan)
	}
	if _, err := a.UpsertAsset(id, Asset{ID: "input", Kind: "fixture", Value: "available"}); err != nil {
		t.Fatal(err)
	}
	// Register before the next dispatch, as configuration rebuilding does; no
	// network capability probe or model turn is needed for the blocked task.
	definition := execToolDefinition()
	definition.Function.Name = "not-installed"
	a.registry.tools["not-installed"] = RegisteredTool{Adapter: "builtin", Definition: definition}
	workers, err := a.DispatchFrontier(context.Background(), id)
	if err != nil || len(workers) != 1 || workers[0].TaskID != "missing" {
		t.Fatalf("restore: %+v %v", workers, err)
	}
	child, err := store.Load(workers[0].RunID)
	if err != nil || child.WorkerContext == nil || len(child.WorkerContext.Assets) != 1 || len(child.WorkerContext.RequiredToolIDs) != 1 {
		t.Fatalf("required context missing: %+v %v", child.WorkerContext, err)
	}
}

func TestSchedulingPrerequisiteStoreFailureStopsFrontier(t *testing.T) {
	a, store, id, p := dispatchFailureFixture(t)
	if _, err := a.SetPlan(id, []PlanTask{{ID: "work", Goal: "missing", RequiredToolIDs: []string{"missing"}}, {ID: "next", Goal: "must not start after store failure"}}); err != nil {
		t.Fatal(err)
	}
	var restore func()
	store.beforePersist = func(got string) {
		if got == id && restore == nil {
			restore = dispatchBlockRename(t, store, id)
		}
	}
	workers, err := a.DispatchFrontier(context.Background(), id)
	store.beforePersist = nil
	if restore != nil {
		restore()
	}
	var blocked *TaskBlockedError
	if err == nil || errors.As(err, &blocked) || len(workers) != 0 || p.calls.Load() != 0 {
		t.Fatalf("storage failure swallowed: %v %+v", err, workers)
	}
	s, _ := store.Load(id)
	if s.Plan.Tasks[0].Status != "pending" || len(s.Workers) != 0 {
		t.Fatalf("failed commit became blocker/child: %+v", s.Plan)
	}
}

func TestSchedulingConcurrentResourceClaimOnlyOneOwner(t *testing.T) {
	a, _ := newTestAgent(t, MockProvider{})
	id := createTestRun(t, a)
	if _, err := a.SetPlan(id, []PlanTask{{ID: "a", Goal: "edit", ResourceKeys: []string{"write"}}, {ID: "b", Goal: "edit", ResourceKeys: []string{"write"}}}); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, task := range []string{"a", "b"} {
		wg.Add(1)
		go func(task string) { defer wg.Done(); _, err := a.ClaimTask(id, task, task, 30); results <- err }(task)
	}
	wg.Wait()
	close(results)
	accepted := 0
	for err := range results {
		if err == nil {
			accepted++
		} else {
			var busy *ResourceBusyError
			if !errors.As(err, &busy) {
				t.Fatal(err)
			}
		}
	}
	if accepted != 1 {
		t.Fatalf("accepted %d conflicting claims", accepted)
	}
}

func TestSchedulingResourceResumeAndNestedOwnership(t *testing.T) {
	a, store := newTestAgent(t, MockProvider{})
	id := createTestRun(t, a)
	if _, err := a.SetPlan(id, []PlanTask{{ID: "a", Goal: "write", ResourceKeys: []string{"shared"}}, {ID: "b", Goal: "write", ResourceKeys: []string{"shared"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ClaimTask(id, "a", "a-worker", 30); err != nil {
		t.Fatal(err)
	}
	child := registerBudgetChild(t, a, id, "a", "a-worker")
	if _, err := store.Update(child, func(s *Snapshot) error { s.Run.Status = StatusPaused; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ClaimTask(id, "b", "b-worker", 30); err != nil {
		t.Fatal(err)
	}
	before, err := store.Load(child)
	if err != nil {
		t.Fatal(err)
	}
	_, release, _, err := a.prepareWorkerResume(context.Background(), before)
	if release != nil {
		release()
	}
	var busy *ResourceBusyError
	if !errors.As(err, &busy) {
		t.Fatalf("resumed into owned resource: %v", err)
	}
	if _, err := a.SetPlan(child, []PlanTask{{ID: "nested", Goal: "write", ResourceKeys: []string{"shared"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(child, func(s *Snapshot) error { s.Run.Status = StatusRunning; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ClaimTask(child, "nested", "nested-worker", 30); !errors.As(err, &busy) {
		t.Fatalf("nested write bypassed root owner: %v", err)
	}
	if _, err := a.CompleteTask(id, "b", "b-worker", "completed", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(child, func(s *Snapshot) error { s.Run.Status = StatusPaused; return nil }); err != nil {
		t.Fatal(err)
	}
	before, _ = store.Load(child)
	_, release, w, err := a.prepareWorkerResume(context.Background(), before)
	if release != nil {
		release()
	}
	if err != nil || w.RunID != child || w.ID != "a-worker" || w.Visit != 1 {
		t.Fatalf("resume identity: %+v %v", w, err)
	}
}

func TestFrontierAllBlockedIsNotCompletion(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			p := &dispatchFailureProvider{}
			a, store := treeCapacityAgent(t, backend, p)
			id := createTestRun(t, a)
			_, err := a.SetPlan(id, []PlanTask{
				{ID: "input", Goal: "read document", RequiredAssetIDs: []string{"document"}},
				{ID: "review", Goal: "review document", Dependencies: []string{"input"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				result, err := a.DispatchFrontierResult(context.Background(), id)
				if err != nil || result.State != "blocked" || len(result.Workers) != 0 || len(result.Blockers) != 2 {
					t.Fatalf("silent or partial no-op: %+v %v", result, err)
				}
				byID := map[string]DispatchBlocker{}
				for _, b := range result.Blockers {
					byID[b.TaskID] = b
				}
				if byID["input"].Kind != "prerequisite" || byID["input"].WakeOn != "required_tool_or_asset_change" || byID["review"].Kind != "dependency" || byID["review"].Detail != "input" {
					t.Fatalf("wrong blockers: %+v", result.Blockers)
				}
			}
			s, err := store.Load(id)
			if err != nil || len(s.Workers) != 0 || p.calls.Load() != 0 || s.Plan.Tasks[1].Status != "pending" {
				t.Fatalf("observation started work: %+v %v", s.Plan, err)
			}
		})
	}
}

func TestFrontierJoinedCapacityDoesNotHideStorageFailure(t *testing.T) {
	var blockers []DispatchBlocker
	err := errors.Join(&WorkerCapacityError{}, errors.New("cannot save cleanup receipt"))
	if collectDispatchBlockers(err, "review", &blockers) {
		t.Fatal("a capacity wait masked a hard storage failure")
	}
}

func TestDelegatedLeaseRenewalRequiresVisit(t *testing.T) {
	a, store := newTestAgent(t, MockProvider{})
	root := createTestRun(t, a)
	if _, err := a.SetPlan(root, capacityTasks(1)); err != nil {
		t.Fatal(err)
	}
	_, w := capacityFixtureChild(t, a, root, "0")
	before, err := store.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.ClaimTask(root, w.TaskID, w.ID, 3600); err == nil {
		t.Fatal("worker ID alone renewed a delegated lease")
	}
	stale := w
	stale.Visit++
	if err := a.renewActiveWorkerLease(context.Background(), root, stale); err == nil {
		t.Fatal("different visit renewed a delegated lease")
	}
	after, err := store.Load(root)
	if err != nil || !before.Plan.Tasks[0].LeaseUntil.Equal(after.Plan.Tasks[0].LeaseUntil) {
		t.Fatalf("rejected renewal mutated lease: %v", err)
	}
	if err := a.renewActiveWorkerLease(context.Background(), root, w); err != nil {
		t.Fatalf("current owner and visit could not renew: %v", err)
	}
}

func TestLeaseSecondsDurationBoundary(t *testing.T) {
	last := maxBudgetSeconds
	if int64(int(last+1)) != last+1 {
		t.Skip("overflow seconds cannot be represented by an int on this architecture")
	}
	a, store := newTestAgent(t, MockProvider{})
	id := createTestRun(t, a)
	before, err := a.SetPlan(id, capacityTasks(1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.ClaimTask(id, "0", "owner", int(last+1)); err == nil {
		t.Fatal("overflowing lease started a task")
	}
	after, err := store.Load(id)
	if err != nil || after.Run.EventSeq != before.Run.EventSeq || after.Plan.Tasks[0].Status != "pending" {
		t.Fatalf("overflow changed plan: %+v %v", after.Plan, err)
	}
	s, err := a.ClaimTask(id, "0", "owner", int(last))
	if err != nil {
		t.Fatal(err)
	}
	if !s.Plan.Tasks[0].LeaseUntil.After(time.Now()) {
		t.Fatal("maximum representable lease wrapped")
	}
}

// Signal only after capturing the first Err result: cancellation after checked
// closes must pass the entry check and be caught at the Store admission fence.
type schedulingAdmissionContext struct {
	context.Context
	once    sync.Once
	checked chan struct{}
}

func (c *schedulingAdmissionContext) Err() error {
	err := c.Context.Err()
	c.once.Do(func() { close(c.checked) })
	return err
}

func TestDispatchCandidateChangedPreservesLiveWork(t *testing.T) {
	for _, scenario := range []string{"competing_dispatchers", "deleted_candidate"} {
		t.Run(scenario, func(t *testing.T) {
			a, store, id, live := settlementFixture(t)
			unlockLive, err := store.AcquireRunLock(live.RunID)
			if err != nil {
				t.Fatal(err)
			}
			defer unlockLive()
			p := &blockingProvider{entered: make(chan struct{}, 2), release: make(chan struct{})}
			a.provider = p
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := a.StopWorkers(ctx); err != nil {
					t.Error(err)
				}
				if err := a.CloseMCP(); err != nil {
					t.Error(err)
				}
			})
			// Leave room for two competing admissions so capacity cannot hide a
			// stale candidate after the winning dispatcher publishes B.
			if _, err := a.SetPlanCapacity(id, 3); err != nil {
				t.Fatal(err)
			}
			before, err := a.UpdatePlan(id, []PlanTask{{ID: "b", Goal: "one independent child", ReportPolicy: "on_request"}}, "append")
			if err != nil || !hasString(before.Plan.Frontier, "b") {
				t.Fatalf("B was not an observed ready candidate: %+v %v", before.Plan, err)
			}
			results := make(chan error, 2)
			attempts, wantStarted := 2, 1
			if scenario == "deleted_candidate" {
				if _, err := a.UpdatePlan(id, before.Plan.Tasks[:2], "replace"); err != nil {
					t.Fatal(err)
				}
				attempts, wantStarted = 1, 0
				_, err := a.dispatchTask(context.Background(), context.Background(), id, "b")
				results <- err
			} else {
				store.mu.Lock()
				var once sync.Once
				unlockStore := func() { once.Do(store.mu.Unlock) }
				defer unlockStore()
				checks := make([]<-chan struct{}, attempts)
				for i := range checks {
					admission := &schedulingAdmissionContext{Context: context.Background(), checked: make(chan struct{})}
					checks[i] = admission.checked
					go func() {
						_, err := a.dispatchTask(admission, context.Background(), id, "b")
						results <- err
					}()
				}
				for _, checked := range checks {
					select {
					case <-checked:
					case <-time.After(5 * time.Second):
						t.Fatal("dispatcher did not enter while Store was locked")
					}
				}
				unlockStore()
			}
			started, stale := 0, 0
			for i := 0; i < attempts; i++ {
				select {
				case err := <-results:
					if err == nil {
						started++
						continue
					}
					var changed *schedulingCandidateChangedError
					var blockers []DispatchBlocker
					if !errors.As(err, &changed) || changed.TaskID != "b" || !collectDispatchBlockers(err, "b", &blockers) || len(blockers) != 1 || blockers[0].Kind != "candidate_changed" || blockers[0].WakeOn != "plan_or_worker_change" {
						t.Fatalf("stale candidate became a hard dispatch failure: %+v %v", blockers, err)
					}
					stale++
				case <-time.After(5 * time.Second):
					t.Fatal("competing dispatcher did not return")
				}
			}
			if started != wantStarted || stale != 1 {
				t.Fatalf("candidate outcomes: started=%d stale=%d", started, stale)
			}
			if wantStarted == 1 {
				select {
				case <-p.entered:
				case <-time.After(5 * time.Second):
					t.Fatal("winning B did not reach its provider")
				}
			}
			result, err := a.dispatchFrontierResult(context.Background(), context.Background(), id)
			if err != nil || result.State == "error" || len(result.Workers) != 0 {
				t.Fatalf("reobserving stale frontier failed or relaunched work: %+v %v", result, err)
			}
			view, err := store.Observe(id)
			if err != nil || view.Run.Status != StatusRunning || len(view.Workers) != 1+wantStarted || view.Workers[0].ID != live.ID || view.Workers[0].Visit != live.Visit || view.Workers[0].Status != "running" {
				t.Fatalf("candidate race interrupted parent or A: %+v %v", view, err)
			}
			if wantStarted == 1 && (view.Workers[1].TaskID != "b" || view.Workers[1].Status != "running") {
				t.Fatalf("winner did not own the sole B execution: %+v", view.Workers)
			}
			select {
			case <-p.entered:
				t.Fatal("stale candidate started an extra provider request")
			default:
			}
		})
	}
}

func TestWorkerAdmissionCancelledBehindStoreLock(t *testing.T) {
	for _, operation := range []string{"dispatch", "resume"} {
		t.Run(operation, func(t *testing.T) {
			a, store, id, existing := settlementFixture(t)
			if _, err := a.SetPlanCapacity(id, 2); err != nil {
				t.Fatal(err)
			}
			if operation == "dispatch" {
				if _, err := a.UpdatePlan(id, []PlanTask{{ID: "b", Goal: "cancel before admission", ReportPolicy: "on_request"}}, "append"); err != nil {
					t.Fatal(err)
				}
			} else if err := settlementOperation(t, a, store, id, existing, func(s *Snapshot) {
				s.Run.Status, s.Run.PauseReason = StatusPaused, "waiting_input: decision"
			}); err != nil {
				t.Fatal(err)
			}
			unlockChild, err := store.AcquireRunLock(existing.RunID)
			if err != nil {
				t.Fatal(err)
			}
			defer unlockChild()
			before, err := store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			child, err := store.Load(existing.RunID)
			if err != nil {
				t.Fatal(err)
			}
			p := &blockingProvider{entered: make(chan struct{}, 2), release: make(chan struct{})}
			a.provider = p
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := a.StopWorkers(ctx); err != nil {
					t.Error(err)
				}
				if err := a.CloseMCP(); err != nil {
					t.Error(err)
				}
			})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			admission := &schedulingAdmissionContext{Context: ctx, checked: make(chan struct{})}
			done := make(chan error, 1)
			store.mu.Lock()
			var once sync.Once
			unlockStore := func() { once.Do(store.mu.Unlock) }
			defer unlockStore()
			go func() {
				if operation == "dispatch" {
					_, err := a.dispatchTask(admission, context.Background(), id, "b")
					done <- err
					return
				}
				workerCtx, release, current, err := a.prepareWorkerResumeWithAdmission(admission, context.Background(), child)
				if err == nil {
					// Follow the real resume caller if admission incorrectly succeeds;
					// a leaked execution must remain visible to provider/cleanup checks.
					go func() { defer release(); a.runChild(workerCtx, id, current) }()
				} else if release != nil {
					release()
				}
				done <- err
			}()
			select {
			case <-admission.checked:
			case <-time.After(5 * time.Second):
				t.Fatal("operation did not enter before Store admission")
			}
			// The entry Err result was nil and Store.mu is still ours. Cancel
			// before either operation can acquire it and publish an admission.
			cancel()
			unlockStore()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("%s ignored cancellation at the Store fence: %v", operation, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("cancelled admission did not return")
			}
			cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
			err = a.StopWorkers(cleanup)
			stop()
			if err != nil {
				t.Fatal(err)
			}
			after, err := store.Load(id)
			if err != nil || after.Run.Status != StatusRunning || valueHash(after.Plan) != valueHash(before.Plan) || valueHash(after.Workers) != valueHash(before.Workers) {
				t.Fatalf("cancelled %s committed a claim or visit: workers=%+v plan=%+v err=%v", operation, after.Workers, after.Plan, err)
			}
			currentChild, err := store.Load(existing.RunID)
			if err != nil || currentChild.Run.Status != child.Run.Status || len(currentChild.Requests) != len(child.Requests) || a.HasActiveWorkers() {
				t.Fatalf("cancelled %s changed the child lifecycle: %+v %v", operation, currentChild.Run, err)
			}
			select {
			case <-p.entered:
				t.Fatal("cancelled admission reached the provider")
			default:
			}
		})
	}
}
