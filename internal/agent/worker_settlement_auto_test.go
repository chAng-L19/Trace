package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func failedParentSettlementFixture(t *testing.T) (*Agent, *Store, string, AgentWorker) {
	t.Helper()
	a, store, id, w := settlementFixture(t)
	restore, failed := settlementRenameFailure(t, store, id)
	err := settlementOperation(t, a, store, id, w, func(s *Snapshot) { s.Run.Status = StatusCompleted })
	restore()
	if err == nil || !*failed {
		t.Fatal("missing actual parent rename failure")
	}
	return a, store, id, w
}

func TestWorkerSettlementWaitAutomaticallyRecovers(t *testing.T) {
	a, store, id, _ := failedParentSettlementFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	recovered, err := a.WaitWorkers(ctx, id, 30)
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Plan.Tasks[0].Status != "completed" || occupiedWorkerSlots(&recovered) != 0 {
		t.Fatal("wait did not repair durable parent settlement")
	}
	if err = a.StopWorkers(context.Background()); err != nil {
		t.Fatal(err)
	}
	child, err := store.Load(recovered.Workers[0].RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(child.Actions) != 0 || len(child.Requests) != 0 {
		t.Fatal("reconciliation replayed model or action")
	}
}

func TestWorkerSettlementParentLoopAutomaticallyRecovers(t *testing.T) {
	a, store, id, w := failedParentSettlementFixture(t)
	calls := 0
	a.provider = settlementProviderFunc(func(_ context.Context, req ModelRequest) (ModelResponse, error) {
		calls++
		parent, err := store.Load(id)
		if err != nil {
			return ModelResponse{}, err
		}
		if parent.Plan.Tasks[0].Status != "completed" || parent.Workers[0].CleanupStatus != "completed" {
			t.Fatal("parent provider saw stale running worker")
		}
		_, err = a.Pause(id)
		return ModelResponse{}, err
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := a.Run(ctx, id); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("unexpected parent requests: %d", calls)
	}
	child, err := store.Load(w.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(child.Actions) != 0 || len(child.Requests) != 0 {
		t.Fatal("parent checkpoint replayed child")
	}
}

func TestWorkerSettlementAutoRecoveryFailureIsObservable(t *testing.T) {
	a, store, id, _ := failedParentSettlementFixture(t)
	restore, failed := settlementRenameFailure(t, store, id)
	_, err := a.WaitWorkers(context.Background(), id, 30)
	restore()
	if err == nil || !*failed {
		t.Fatal("wait swallowed actual recovery persistence failure")
	}
	if err = a.StopWorkers(context.Background()); err == nil {
		t.Fatal("pending fault disappeared before commit")
	}
	if _, err = a.WaitWorkers(context.Background(), id, 30); err != nil {
		t.Fatal(err)
	}
	if err = a.StopWorkers(context.Background()); err != nil {
		t.Fatal("successful automatic commit retained pending", err)
	}
}

func TestWorkerSettlementAutoRecoveryMissingReceiptStaysUnknown(t *testing.T) {
	a, store, id, w := settlementFixture(t)
	cause := errors.New("receipt fsync failure")
	a.recordWorkerSettlementError(id, w, cause)
	_, err := a.WaitWorkers(context.Background(), id, 30)
	var pending *workerSettlementPendingError
	if !errors.As(err, &pending) || !errors.Is(err, cause) {
		t.Fatalf("missing receipt failure hidden: %v", err)
	}
	if _, err = store.Update(id, func(s *Snapshot) error { s.Plan.Tasks[0].LeaseUntil = time.Now().Add(-time.Second); return nil }); err != nil {
		t.Fatal(err)
	}
	a.workers = newWorkerLifecycle() // Restart: no in-memory receipt error survives.
	recovered, err := a.WaitWorkers(context.Background(), id, 30)
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Workers[0].CleanupStatus != "unknown" || occupiedWorkerSlots(&recovered) != 1 {
		t.Fatal("idle lock was substituted for cleanup proof")
	}
}

func TestWorkerSettlementCheckpointDoesNotWriteActiveWorkers(t *testing.T) {
	a, store, id, w := settlementFixture(t)
	unlock, err := store.AcquireRunLock(w.RunID)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	writes := 0
	store.mu.Lock()
	store.beforePersist = func(string) { writes++ }
	store.mu.Unlock()
	for i := 0; i < 4; i++ {
		if err = a.reconcileWorkerSettlements(id); err != nil {
			t.Fatal(err)
		}
	}
	store.mu.Lock()
	store.beforePersist = nil
	store.mu.Unlock()
	if writes != 0 {
		t.Fatalf("normal active checkpoint rewrote state: %d", writes)
	}
}

func TestWorkerSettlementLocalTaskRecoveryAfterHeartbeatDelay(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, state := range []string{"active", "idle", "old_visit"} {
			t.Run(backend+"/"+state, func(t *testing.T) {
				a, store := treeCapacityAgent(t, backend, MockProvider{})
				id := createTestRun(t, a)
				if _, err := a.SetPlan(id, []PlanTask{{ID: "work", Goal: "one worker"}}); err != nil {
					t.Fatal(err)
				}
				local, w := capacityFixtureChild(t, a, id, "work")
				if _, err := a.SetPlan(w.RunID, []PlanTask{{ID: "local", Goal: "continue in the same worker"}}); err != nil {
					t.Fatal(err)
				}
				if _, err := local.ClaimTask(w.RunID, "local", w.ID, 30); err != nil {
					t.Fatal(err)
				}
				if state != "idle" {
					unlock, err := store.AcquireRunLock(w.RunID)
					if err != nil {
						t.Fatal(err)
					}
					defer unlock()
				}
				parent, err := store.Update(id, func(s *Snapshot) error {
					s.Plan.Tasks[0].LeaseUntil = time.Now().UTC().Add(-time.Minute)
					if state == "old_visit" {
						s.Workers[0].Visit++
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				before, err := store.Update(w.RunID, func(s *Snapshot) error {
					s.Plan.Tasks[0].LeaseUntil = time.Now().UTC().Add(-time.Minute)
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				recovered, err := a.RecoverWorkers(w.RunID)
				want := "uncertain"
				if state == "active" {
					want = "running"
				}
				if err != nil || recovered.Plan.Tasks[0].Status != want || recovered.Plan.Tasks[0].WorkerID != w.ID || recovered.Plan.Tasks[0].LocalWorkerVisit != w.Visit {
					t.Fatalf("heartbeat delay changed current local execution ownership: %+v %v", recovered.Plan, err)
				}
				if valueHash(before.Actions) != valueHash(recovered.Actions) || len(before.Requests) != len(recovered.Requests) || len(before.Evidence) != len(recovered.Evidence) {
					t.Fatal("local recovery replayed execution or fabricated evidence")
				}
				afterParent, err := store.Load(id)
				if err != nil || valueHash(parent.Workers) != valueHash(afterParent.Workers) || valueHash(parent.Plan) != valueHash(afterParent.Plan) {
					t.Fatalf("local recovery changed the parent visit: %+v %v", afterParent.Workers, err)
				}
			})
		}
	}
}

func TestContinuedDispatchRecoversWorkerSettlement(t *testing.T) {
	a, store, id, workers := workerWaitFixture(t, "sqlite", 1)
	a.provider = successProvider{}
	w := workers[0]
	if _, err := a.UpdatePlan(id, []PlanTask{{ID: "next", Goal: "dependent work", Dependencies: []string{w.TaskID}}}, "append"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	if err := a.setContinuedDispatch(ctx, id, "next", true); err != nil {
		t.Fatal(err)
	}
	// Hold the child lock across the failed publication, as dispatchTask does.
	// No parent scheduling event is committed between startup and unlock.
	unlock, err := store.AcquireRunLock(w.RunID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	stop, err := a.startContinuedDispatch(ctx, id)
	if err != nil || stop == nil {
		t.Fatalf("listener did not start: %v", err)
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Error(err)
		}
		if err := a.StopWorkers(ctx); err != nil {
			t.Error(err)
		}
	})
	db, err := store.sqliteDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(fmt.Sprintf("CREATE TRIGGER reject_settlement BEFORE INSERT ON events WHEN NEW.run_id = '%s' BEGIN SELECT RAISE(ABORT, 'parent settlement failed'); END", id)); err != nil {
		t.Fatal(err)
	}
	_, err = a.runChildOperation(ctx, id, w, func(_ *Agent, _ context.Context, runID string) (Snapshot, error) {
		return store.Update(runID, func(s *Snapshot) error { s.Run.Status = StatusCompleted; return nil })
	})
	var pending *workerSettlementPendingError
	if !errors.As(err, &pending) {
		t.Fatalf("missing parent commit failure: %v", err)
	}
	if _, err := db.Exec("DROP TRIGGER reject_settlement"); err != nil {
		t.Fatal(err)
	}
	before, err := store.Load(id)
	if err != nil || before.Workers[0].SettledVisit != nil || occupiedWorkerSlots(&before) != 1 || len(before.Plan.Frontier) != 0 {
		t.Fatalf("failed publication unexpectedly released the dependency: %+v %v", before.Plan, err)
	}
	child, err := store.Load(w.RunID)
	if err != nil || !child.WorkerSettlement.matches(id, w) || child.WorkerSettlement.CleanupStatus != "completed" {
		t.Fatalf("missing durable cleanup: %+v %v", child.WorkerSettlement, err)
	}
	unlock()
	unlock = nil
	recovered := awaitContinuedTask(t, store, id, "next")
	first := recovered.Workers[0]
	if recovered.Plan.Tasks[0].Status != "completed" || first.CleanupStatus != "completed" || first.SettledVisit == nil || *first.SettledVisit != w.Visit || len(recovered.Workers) != 2 || recovered.Workers[1].TaskID != "next" {
		t.Fatalf("continued dispatch did not settle the original visit before refilling: %+v", recovered.Workers)
	}
	after, err := store.Load(w.RunID)
	if err != nil || valueHash(child) != valueHash(after) || len(after.Actions)+len(after.Requests) != 0 {
		t.Fatalf("continued settlement rewrote or replayed the original child: %v", err)
	}
}

func TestContinuedDispatchReportsSettlementFailure(t *testing.T) {
	for _, failure := range []string{"rename", "directory_sync"} {
		t.Run(failure, func(t *testing.T) {
			a, store, id, _ := failedParentSettlementFixture(t)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := a.setContinuedDispatch(ctx, id, "next", true); err != nil {
				t.Fatal(err)
			}
			original := errors.New("current listener directory sync failure")
			var restoreRename func()
			var failed *bool
			if failure == "rename" {
				restoreRename, failed = settlementRenameFailure(t, store, id)
			} else {
				store.syncDirectory = func(string) error { return original }
			}
			var restored sync.Once
			restore := func() {
				restored.Do(func() {
					store.mu.Lock()
					store.beforePersist = nil
					store.syncDirectory = nil
					store.mu.Unlock()
					if restoreRename != nil {
						restoreRename()
					}
				})
			}
			defer restore()
			attempt := make(chan struct{})
			var attempted sync.Once
			failRename := store.beforePersist
			store.beforePersist = func(got string) {
				if got == id {
					attempted.Do(func() { close(attempt) })
				}
				if failRename != nil {
					failRename(got)
				}
			}
			stop, err := a.startContinuedDispatch(ctx, id)
			if err != nil || stop == nil {
				t.Fatalf("listener did not start: %v", err)
			}
			select {
			case <-attempt:
			case <-ctx.Done():
				err := stop()
				t.Fatalf("listener never attempted the injected publication: %v", err)
			}
			err = stop()
			restore()
			pending := a.StopWorkers(context.Background())
			if failure == "rename" {
				var rename *os.LinkError
				if !*failed || !errors.As(err, &rename) || rename.Op != "rename" || rename.New != filepath.Join(store.root, id+".json") || !errors.Is(pending, rename) || errors.Is(err, ErrSnapshotPublished) {
					t.Fatalf("listener lost this rename error: listener=%v pending=%v", err, pending)
				}
			} else if !errors.Is(err, original) || !errors.Is(err, ErrSnapshotPublished) || !errors.Is(pending, original) || !errors.Is(pending, ErrSnapshotPublished) {
				t.Fatalf("listener lost this published sync error: listener=%v pending=%v", err, pending)
			}
			parent, err := store.Load(id)
			wantSlots := 1
			if failure == "directory_sync" {
				wantSlots = 0 // Rename published the settlement, not another dispatch.
			}
			if err != nil || occupiedWorkerSlots(&parent) != wantSlots || len(parent.Workers) != 1 || parent.Plan.Tasks[1].ChildRunID != "" {
				t.Fatalf("failed recovery admitted dependent work: %+v %v", parent.Plan, err)
			}
			if err := a.reconcileWorkerSettlements(id); err != nil {
				t.Fatal(err)
			}
			if err := a.StopWorkers(context.Background()); err != nil {
				t.Fatalf("successful persistence confirmation left the current error pending: %v", err)
			}
		})
	}
}

func TestWorkerSettlementCheckpointRechecksDescendant(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, id, workers := workerWaitFixture(t, backend, 1)
			middle := workers[0]
			leaf := nestedSettlementWorker(t, a, store, middle.RunID)
			if err := settlementOperation(t, a, store, middle.RunID, leaf, func(s *Snapshot) {
				s.Run.Status = StatusWaitingTool
				s.Actions = []Action{{RequestID: "history", CallID: "unknown", Adapter: "mcp", Status: "uncertain"}}
			}); err != nil {
				t.Fatal(err)
			}
			// DescendantSettlementPending remains on the original receipt even
			// after the parent has verified that visit's cleanup.
			if _, err := store.Update(middle.RunID, func(s *Snapshot) error {
				s.Run.Status = StatusWaitingTool
				s.WorkerSettlement = &WorkerSettlement{ParentRunID: id, TaskID: middle.TaskID, WorkerID: middle.ID, RunID: middle.RunID, Visit: middle.Visit, CleanupStatus: "completed", CleanupVersion: 1, DescendantSettlementPending: true, ObservedAt: time.Now().UTC()}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			root, err := a.RecoverWorkers(id)
			if err != nil || root.Workers[0].SettledVisit == nil || root.Workers[0].Status != "uncertain" || root.Workers[0].CleanupStatus != "completed" {
				t.Fatalf("missing settled middle visit: %+v %v", root.Workers, err)
			}
			// Only the leaf changes. Its parent commit is missing.
			cancelled, err := store.Update(leaf.RunID, cancelRunSnapshot)
			if err != nil {
				t.Fatal(err)
			}
			var writes []string
			store.beforePersist = func(runID string) { writes = append(writes, runID) }
			defer func() { store.beforePersist = nil }()
			for range 3 {
				if err := a.reconcileWorkerSettlements(id); err != nil {
					t.Fatal(err)
				}
			}
			mid, err := store.Load(middle.RunID)
			if err != nil || mid.Workers[0].Status != "cancelled" || mid.Plan.Tasks[0].Status != "cancelled" || len(writes) != 1 || writes[0] != middle.RunID {
				t.Fatalf("expected only the missing leaf settlement: writes=%v workers=%+v err=%v", writes, mid.Workers, err)
			}
			after, err := store.Load(id)
			if err != nil || valueHash(after) != valueHash(root) || occupiedWorkerSlots(&after) != 1 {
				t.Fatalf("descendant recovery changed the root reservation: %+v %v", after.Workers, err)
			}
			child, err := store.Load(leaf.RunID)
			if err != nil || valueHash(child) != valueHash(cancelled) || child.Actions[0].Status != "uncertain" {
				t.Fatalf("descendant recovery changed unknown execution: %+v %v", child.Actions, err)
			}
		})
	}
}

func TestWorkerSettlementCheckpointSkipsUnchangedVisit(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, change := range []string{"completed", "cancelled", "cleanup", "paused_to_completed"} {
			t.Run(backend+"/"+change, func(t *testing.T) {
				a, store, id, workers := workerWaitFixture(t, backend, 1)
				w := workers[0]
				initial, slots := "uncertain", 1
				err := settlementOperation(t, a, store, id, w, func(s *Snapshot) {
					s.Run.Status = StatusWaitingTool
					switch change {
					case "paused_to_completed":
						s.Run.Status, s.Run.PauseReason = StatusPaused, "operator_pause"
						initial, slots = "paused", 0
					case "cleanup", "cancelled":
						action := Action{RequestID: "history", CallID: "unknown", Name: "exec", Adapter: "exec", Status: "uncertain", ResourceCleanupStatus: "completed"}
						if change == "cleanup" {
							action.ResourceCleanupStatus = "uncertain"
						}
						s.Actions = []Action{action}
					}
				})
				var cleanup *workerToolCleanupError
				if change == "cleanup" && !errors.As(err, &cleanup) || change != "cleanup" && err != nil {
					t.Fatalf("unexpected initial settlement: %v", err)
				}
				before, err := store.Load(id)
				if err != nil || before.Workers[0].SettledVisit == nil || *before.Workers[0].SettledVisit != w.Visit || before.Workers[0].Status != initial {
					t.Fatalf("fixture has no settled %s visit: %+v %v", initial, before.Workers, err)
				}
				writes := 0
				store.mu.Lock()
				store.beforePersist = func(string) { writes++ }
				store.mu.Unlock()
				t.Cleanup(func() {
					store.mu.Lock()
					store.beforePersist = nil
					store.mu.Unlock()
				})
				for range 4 {
					if err := a.reconcileWorkerSettlements(id); err != nil {
						t.Fatal(err)
					}
				}
				after, err := store.Load(id)
				if err != nil || writes != 0 || valueHash(before) != valueHash(after) || occupiedWorkerSlots(&after) != slots {
					t.Fatalf("unchanged settlement rewrote state or released unknown work: writes=%d err=%v", writes, err)
				}
				changed, err := store.Update(w.RunID, func(s *Snapshot) error {
					switch change {
					case "completed", "paused_to_completed":
						s.Run.Status, s.Run.PauseReason = StatusCompleted, ""
					case "cancelled":
						s.Run.Status = StatusCancelled
					case "cleanup":
						s.Actions[0].ResourceCleanupStatus = "completed"
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				writes = 0
				if err := a.reconcileWorkerSettlements(id); err != nil {
					t.Fatal(err)
				}
				after, err = store.Load(id)
				wantStatus, wantSlots := "completed", 0
				switch change {
				case "cancelled":
					wantStatus = "cancelled"
				case "cleanup":
					wantStatus, wantSlots = "uncertain", 1
				}
				if err != nil || writes == 0 || after.Workers[0].Status != wantStatus || after.Workers[0].CleanupStatus != "completed" || after.Plan.Tasks[0].Status != wantStatus || occupiedWorkerSlots(&after) != wantSlots {
					t.Fatalf("changed settlement did not recover: workers=%+v plan=%+v writes=%d err=%v", after.Workers, after.Plan, writes, err)
				}
				writes = 0
				for range 4 {
					if err := a.reconcileWorkerSettlements(id); err != nil {
						t.Fatal(err)
					}
				}
				if writes != 0 {
					t.Fatalf("recovered visit still produces empty writes: %d", writes)
				}
				child, err := store.Load(w.RunID)
				if err != nil || valueHash(child.Actions) != valueHash(changed.Actions) || len(child.Requests)+len(child.Evidence) != 0 || child.Result.Status == "success" {
					t.Fatalf("checkpoint replayed unknown work: actions=%+v requests=%d err=%v", child.Actions, len(child.Requests), err)
				}
			})
		}
	}
}
