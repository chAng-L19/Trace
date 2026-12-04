package agent

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Lifecycle tests need a settlement barrier, not worker_wait's new first-event
// semantics. Do not consume queued input just to force a wait: delivery itself
// is part of many resume/provenance tests. This is deliberately test-only.
func waitAllTestWorkers(a *Agent, ctx context.Context, id string, seconds int) (Snapshot, error) {
	snapshot, err := observeTestWorkers(a, ctx, id, seconds)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		err = errors.Join(err, a.StopWorkers(cleanup))
		stop()
	}
	return snapshot, err
}

// Provider callbacks must return before outer cleanup joins the worker group.
func observeTestWorkers(a *Agent, ctx context.Context, id string, seconds int) (Snapshot, error) {
	if seconds <= 0 {
		seconds = 30
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
	defer cancel()
	changed, unsubscribe := a.store.SubscribeScheduling(id)
	defer unsubscribe()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		view, err := a.store.Observe(id)
		if err != nil {
			return Snapshot{}, err
		}
		settled := true
		lockBusy := false
		for _, w := range view.Workers {
			if w.Status == "running" {
				settled = false
				break
			}
			unlock, err := a.store.AcquireRunLock(w.RunID)
			if err != nil {
				if !errors.Is(err, ErrRunLockBusy) {
					return Snapshot{}, err
				}
				settled, lockBusy = false, true
				break
			}
			unlock()
		}
		if settled {
			return a.store.Load(id)
		}
		poll := ticker.C
		if lockBusy {
			// Settlement commits before the owner releases its Run lock.
			poll = time.After(25 * time.Millisecond)
		}
		select {
		case <-ctx.Done():
			return Snapshot{}, ctx.Err()
		case <-changed:
		case <-poll:
		}
	}
}

func TestWaitWorkersDurationRange(t *testing.T) {
	a, _ := newTestAgent(t, &blockingProvider{})
	id := createTestRun(t, a)
	for _, seconds := range []int{-1, 0, 1} {
		s, err := a.WaitWorkers(context.Background(), id, seconds)
		if err != nil || s.Run.ID != id {
			t.Fatalf("idle wait(%d): %v", seconds, err)
		}
	}
	if strconv.IntSize < 64 {
		return // All positive int values fit in time.Duration seconds.
	}
	limit := maxBudgetSeconds
	if _, err := a.WaitWorkers(context.Background(), id, int(limit)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.WaitWorkers(context.Background(), id, int(limit+1)); err == nil || !strings.Contains(err.Error(), "duration range") {
		t.Fatalf("overflowing wait did not return a parameter error: %v", err)
	}
}

func TestWaitWorkersTimeoutReturnsLiveSnapshot(t *testing.T) {
	p := &blockingProvider{entered: make(chan struct{}, 1), release: make(chan struct{})}
	a, _ := newTestAgent(t, p)
	id := createTestRun(t, a)
	if _, err := a.SetPlan(id, []PlanTask{{ID: "wait", Goal: "Hold a model response"}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	defer func() { close(p.release); a.StopWorkers(context.Background()) }()
	if _, err := a.DispatchTask(ctx, id, "wait"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var reason string
	s, err := a.waitWorkers(ctx, id, 1, &reason)
	if err != nil || reason != "timeout" || len(s.Workers) != 1 || s.Workers[0].Status != "running" || !a.HasActiveWorkers() {
		t.Fatalf("timer stopped the worker: workers=%+v reason=%q err=%v", s.Workers, reason, err)
	}
}

func TestFiveRealChildrenCapacityAndSlotReuse(t *testing.T) {
	fiveRealChildrenCapacity(t, 256, 32)
}

func fiveRealChildrenCapacity(t *testing.T, historyEvents, payloadWidth int) {
	t.Helper()
	p := &blockingProvider{entered: make(chan struct{}, 6), release: make(chan struct{}, 6)}
	a, store := newTestAgent(t, p)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := a.StopWorkers(ctx); err != nil {
			t.Error(err)
		}
	})
	id := createTestRun(t, a)
	tasks := make([]PlanTask, 6)
	for i := range tasks {
		tasks[i] = PlanTask{ID: fmt.Sprint(i), Goal: "hold independent child"}
	}
	if _, err := a.SetPlan(id, tasks); err != nil {
		t.Fatal(err)
	}
	// TestCapacityMatrix runs this same lifecycle against the original 20k x 600 payload.
	events := make([]Event, historyEvents)
	for i := range events {
		events[i] = Event{Type: "model_stream", Data: map[string]any{"request_id": "historical-fixture", "delta": StreamDelta{Kind: "thinking", Text: fmt.Sprintf("%0*d", payloadWidth, i)}}}
	}
	if err := store.AppendEvents(id, events); err != nil {
		t.Fatal(err)
	}
	// The opt-in capacity scenario retains its original stress deadline.
	timeout := time.Minute
	if historyEvents >= 20000 {
		timeout = 8 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	started := time.Now()
	workers, err := a.DispatchFrontier(ctx, id)
	if err != nil || len(workers) != 5 {
		t.Fatalf("five-child dispatch: %d %v", len(workers), err)
	}
	for i := 0; i < 5; i++ {
		select {
		case <-p.entered:
		case <-ctx.Done():
			t.Fatal("five children did not reach their model requests")
		}
	}
	seen := map[string]bool{}
	for _, w := range workers {
		child, err := store.Load(w.RunID)
		if err != nil || seen[w.RunID] || child.Run.ParentRunID != id || len(child.Requests) != 1 || child.Run.Status != StatusRunning {
			t.Fatalf("not five independent live children: %+v %v", child.Run, err)
		}
		seen[w.RunID] = true
	}
	if _, err := a.DispatchTask(ctx, id, "5"); !errors.Is(err, errWorkerCapacity) {
		t.Fatalf("sixth child admitted: %v", err)
	}
	view, err := store.Observe(id)
	if err != nil || len(view.Workers) != 5 || view.Plan.Tasks[5].Status != "pending" {
		t.Fatalf("sixth admission mutated parent: %+v %v", view.Plan, err)
	}
	p.release <- struct{}{}
	partial, err := a.WaitWorkers(ctx, id, 120)
	if err != nil {
		t.Fatal(err)
	}
	active := 0
	for _, w := range partial.Workers {
		if w.Status == "running" {
			active++
		}
	}
	if active != 4 {
		t.Fatalf("first child did not wake parent with four continuing: %d", active)
	}
	next, err := a.DispatchFrontier(ctx, id)
	if err != nil || len(next) != 1 || next[0].TaskID != "5" || seen[next[0].RunID] {
		t.Fatalf("sixth child did not acquire released slot: %+v %v", next, err)
	}
	select {
	case <-p.entered:
	case <-ctx.Done():
		t.Fatal("sixth child did not reach model")
	}
	close(p.release)
	final, err := waitAllTestWorkers(a, ctx, id, 120)
	if err != nil {
		t.Fatal(err)
	}
	if len(final.Workers) != 6 {
		t.Fatalf("duplicate child count: %d", len(final.Workers))
	}
	for _, task := range final.Plan.Tasks {
		if task.Status != "completed" {
			t.Fatalf("child not settled: %+v", task)
		}
	}
	history := 0
	for _, event := range final.Events {
		data, ok := event.Data.(map[string]any)
		if ok && event.Type == "model_stream" && data["request_id"] == "historical-fixture" {
			history++
		}
	}
	if history != len(events) {
		t.Fatalf("historical events lost: %d, want %d", history, len(events))
	}
	t.Logf("large parent: events=%d children=%d dispatch/settle=%s", len(final.Events), len(final.Workers), time.Since(started))
}

type turnWaitProvider struct {
	requests chan ModelRequest
	calls    int
}

func (p *turnWaitProvider) Complete(ctx context.Context, request ModelRequest) (ModelResponse, error) {
	select {
	case p.requests <- request:
	case <-ctx.Done():
		return ModelResponse{}, ctx.Err()
	}
	p.calls++
	if p.calls == 1 {
		return ModelResponse{Content: "waiting for delegated observations"}, nil
	}
	<-ctx.Done()
	return ModelResponse{}, ctx.Err()
}

func TestPiNaturalTurnWaitsForWorkerProgress(t *testing.T) {
	children := &blockingProvider{entered: make(chan struct{}, 2), release: make(chan struct{}, 2)}
	a, store := newTestAgent(t, children)
	id := createTestRun(t, a)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	defer func() { close(children.release); a.StopWorkers(context.Background()) }()
	if _, err := a.SetPlanCapacity(id, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SetPlan(id, []PlanTask{{ID: "one", Goal: "first observation"}, {ID: "two", Goal: "second observation"}}); err != nil {
		t.Fatal(err)
	}
	for _, task := range []string{"one", "two"} {
		if _, err := a.DispatchTask(ctx, id, task); err != nil {
			t.Fatal(err)
		}
		select {
		case <-children.entered:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	baseline, err := store.Observe(id)
	if err != nil {
		t.Fatal(err)
	}
	parent := *a
	provider := &turnWaitProvider{requests: make(chan ModelRequest, 2)}
	parent.provider = provider
	done := make(chan struct{})
	go func() { defer close(done); parent.runPi(ctx, id) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("parent model loop did not stop")
		}
	}()
	select {
	case <-provider.requests:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-provider.requests:
		t.Fatal("parent requested another model turn without worker progress")
	case <-time.After(250 * time.Millisecond):
	}
	children.release <- struct{}{}
	select {
	case request := <-provider.requests:
		found := false
		for _, m := range request.Messages {
			found = found || strings.Contains(m.Content, "worker_message")
		}
		if !found {
			t.Fatal("woken model did not receive the child result")
		}
	case <-ctx.Done():
		t.Fatal("first child completion did not wake the model")
	}
	view, err := store.Observe(id)
	if err != nil || runningChildCount(view.Workers) != 1 {
		t.Fatalf("parent waited for every child: %+v %v", view.Workers, err)
	}
	// The same completion must remain visible even if it commits before a
	// waiter subscribes and its inbox has already been delivered by Prepare.
	waitCtx, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	var reason string
	if _, err := a.waitWorkersSince(waitCtx, id, 5, &reason, &baseline); err != nil || reason != "state_changed" {
		t.Fatalf("completion before subscription was lost: %q %v", reason, err)
	}
}

func TestPiNaturalTurnWaitControl(t *testing.T) {
	for _, control := range []string{"steer", "follow_up", "pause", "cancel"} {
		t.Run(control, func(t *testing.T) {
			a, store, id, child := settlementFixture(t)
			unlock, err := store.AcquireRunLock(child.RunID)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- a.waitPiWorkers(ctx, id) }()
			// Wait for the subscription, so the control arrives during the wait.
			for {
				store.eventViewMu.Lock()
				entry := store.scheduling[id]
				waiting := entry != nil && len(entry.readers) > 0
				store.eventViewMu.Unlock()
				if waiting {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal("natural turn never subscribed")
				case <-time.After(time.Millisecond):
				}
			}
			switch control {
			case "steer", "follow_up":
				_, err = a.QueueMessage(id, control, "operator instruction")
			case "pause":
				_, err = store.Update(id, func(s *Snapshot) error {
					s.Run.Status, s.Run.PauseReason = StatusPaused, "operator_pause"
					addEvent(s, "run_paused", "operator pause", nil)
					return nil
				})
			case "cancel":
				cancel()
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if control == "cancel" && !errors.Is(err, context.Canceled) || control != "cancel" && err != nil {
					t.Fatalf("wait control: %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("natural wait missed operator control")
			}
		})
	}
}

func addNaturalWaitWorker(t *testing.T, a *Agent, store *Store, id string, task PlanTask) AgentWorker {
	t.Helper()
	if _, err := a.UpdatePlan(id, []PlanTask{task}, "append"); err != nil {
		t.Fatal(err)
	}
	wid, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.ClaimTask(id, task.ID, wid, 30); err != nil {
		t.Fatal(err)
	}
	child, err := a.CreateConfigured(task.Goal, RunConfiguration{role: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(child.Run.ID, func(s *Snapshot) error {
		s.RootContract = nil
		s.Run.ParentRunID, s.Run.ParentTaskID = id, task.ID
		s.Run.Status = StatusRunning
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w := AgentWorker{ID: wid, TaskID: task.ID, RunID: child.Run.ID, Status: "running", CleanupStatus: "pending", Visit: 1, StartedAt: time.Now().UTC()}
	if _, err := store.Update(id, func(s *Snapshot) error {
		current, err := planTask(s, task.ID)
		if err != nil {
			return err
		}
		current.ChildRunID = w.RunID
		s.Workers = append(s.Workers, w)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return w
}

func awaitNaturalWaitSubscription(t *testing.T, ctx context.Context, store *Store, id string, done <-chan error) {
	t.Helper()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		store.eventViewMu.Lock()
		entry := store.scheduling[id]
		waiting := entry != nil && len(entry.readers) > 0
		store.eventViewMu.Unlock()
		if waiting {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("natural wait ended before subscribing: %v", err)
		case <-ctx.Done():
			t.Fatal("natural wait never subscribed")
		case <-ticker.C:
		}
	}
}

func TestPiNaturalWaitSettledReportLock(t *testing.T) {
	for _, signal := range []string{"steer", "follow_up", "frontier", "failed", "completed"} {
		t.Run(signal, func(t *testing.T) {
			a, store, id, live := settlementFixture(t)
			if _, err := a.SetPlanCapacity(id, 2); err != nil {
				t.Fatal(err)
			}
			report := addNaturalWaitWorker(t, a, store, id, PlanTask{ID: "report", Goal: "settled business awaiting report delivery"})
			if err := settlementOperation(t, a, store, id, report, func(s *Snapshot) { s.Run.Status = StatusCompleted }); err != nil {
				t.Fatal(err)
			}
			if err := a.DeliverWorkerMessages(id); err != nil {
				t.Fatal(err)
			}
			// The business visit is settled; a report continuation still owns its lock.
			unlockReport, err := store.AcquireRunLock(report.RunID)
			if err != nil {
				t.Fatal(err)
			}
			defer unlockReport()
			unlockLive, err := store.AcquireRunLock(live.RunID)
			if err != nil {
				t.Fatal(err)
			}
			defer unlockLive()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- a.waitPiWorkers(ctx, id); close(done) }()
			defer func() {
				cancel()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Error("natural wait did not stop")
				}
			}()
			awaitNaturalWaitSubscription(t, ctx, store, id, done)
			terminal := signal == "failed" || signal == "completed"
			if !terminal {
				if _, err := a.runChildOperation(context.Background(), id, live, func(_ *Agent, _ context.Context, runID string) (Snapshot, error) {
					return store.Update(runID, func(s *Snapshot) error { s.Run.Status = StatusCompleted; return nil })
				}); err != nil {
					t.Fatal(err)
				}
				unlockLive()
			}
			switch signal {
			case "steer", "follow_up":
				_, err = a.QueueMessage(id, signal, "operator input after last business worker settled")
			case "frontier":
				_, err = a.UpdatePlan(id, []PlanTask{{ID: "independent", Goal: "new executable work"}}, "append")
			default:
				_, err = store.Update(id, func(s *Snapshot) error {
					if signal == "failed" {
						s.Run.Status, s.Run.Error = StatusFailed, "fixture terminal failure"
						addEvent(s, "run_failed", s.Run.Error, nil)
					} else {
						s.Run.Status = StatusCompleted
						addEvent(s, "run_completed", "fixture terminal completion", nil)
					}
					return nil
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("settled report lock suppressed %s: %v", signal, err)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("settled report lock suppressed %s", signal)
			}
			view, err := store.Observe(id)
			wantRunning := 0
			if terminal {
				wantRunning = 1 // Terminal parent control must interrupt a still-live A.
			}
			if err != nil || runningChildCount(view.Workers) != wantRunning {
				t.Fatalf("unexpected business worker lifecycle: %+v %v", view.Workers, err)
			}
			unlock, err := store.AcquireRunLock(report.RunID)
			if unlock != nil {
				unlock()
			}
			if !errors.Is(err, ErrRunLockBusy) {
				t.Fatalf("fixture lost the report continuation lock: %v", err)
			}
		})
	}
}

func TestPiNaturalWaitDispatchesReadyWork(t *testing.T) {
	for _, window := range []string{"already_ready", "task_during_model", "capacity_during_model", "worker_budget", "report_pause"} {
		t.Run(window, func(t *testing.T) {
			a, store, id, live := settlementFixture(t)
			unlock, err := store.AcquireRunLock(live.RunID)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			capacity := 2
			if window == "capacity_during_model" {
				capacity = 1
			}
			if _, err := a.SetPlanCapacity(id, capacity); err != nil {
				t.Fatal(err)
			}
			task := PlanTask{ID: "independent", Goal: "start without waiting for the first child", ReportPolicy: "on_request"}
			if window != "task_during_model" {
				if _, err := a.UpdatePlan(id, []PlanTask{task}, "append"); err != nil {
					t.Fatal(err)
				}
			}
			if window == "worker_budget" {
				if _, err := store.Update(id, func(s *Snapshot) error {
					s.Run.TreeBudget = TreeBudget{MaxWorkers: 1}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			defer func() { cancel(); a.StopWorkers(context.Background()); a.CloseMCP() }()
			requests := make(chan ModelRequest, 1)
			childStopped := make(chan struct{})
			a.provider = settlementProviderFunc(func(ctx context.Context, request ModelRequest) (ModelResponse, error) {
				child := false
				for _, m := range request.Messages {
					child = child || strings.HasPrefix(m.Content, "Worker task context (")
				}
				if child {
					defer close(childStopped)
					select {
					case requests <- request:
					case <-ctx.Done():
						return ModelResponse{}, ctx.Err()
					}
					<-ctx.Done()
					return ModelResponse{}, ctx.Err()
				}
				var changeErr error
				if window == "task_during_model" {
					_, changeErr = a.UpdatePlan(id, []PlanTask{task}, "append")
				} else if window == "capacity_during_model" {
					_, changeErr = a.SetPlanCapacity(id, 2)
				}
				return ModelResponse{Content: "waiting for existing work"}, changeErr
			})
			turns := &piTurns{a: a, id: id}
			if window == "task_during_model" || window == "capacity_during_model" {
				if err := turns.Prepare(ctx); err != nil {
					t.Fatal(err)
				}
				turn, err := turns.Model(ctx)
				if err != nil || len(turn.Calls) != 0 {
					t.Fatalf("request-window fixture did not naturally end: %+v %v", turn, err)
				}
			}
			done := make(chan error, 1)
			go func() {
				if window == "already_ready" || window == "worker_budget" {
					done <- a.waitPiWorkers(ctx, id)
				} else {
					_, err := turns.Finish(ctx)
					done <- err
				}
				close(done)
			}()
			defer func() { cancel(); <-done }()
			if window == "worker_budget" {
				awaitNaturalWaitSubscription(t, ctx, store, id, done)
				select {
				case <-requests:
					t.Fatal("worker ceiling admitted an independent child")
				case err := <-done:
					t.Fatalf("worker budget ended the natural wait: %v", err)
				case <-time.After(2500 * time.Millisecond):
				}
				view, err := store.Observe(id)
				if err != nil || view.Run.Status != StatusRunning || len(view.Workers) != 1 || view.Workers[0].ID != live.ID || view.Workers[0].Status != "running" {
					t.Fatalf("worker budget interrupted existing business: %+v %v", view, err)
				}
				pending, err := planTask(&Snapshot{Plan: view.Plan}, task.ID)
				if err != nil || pending.Status != "pending" || pending.ChildRunID != "" {
					t.Fatalf("worker budget consumed the pending task: %+v %v", pending, err)
				}
				return
			}
			select {
			case <-requests:
			case <-ctx.Done():
				t.Fatalf("%s: independent child never reached its provider", window)
			}
			if window == "report_pause" {
				if _, err := store.Update(id, func(s *Snapshot) error {
					s.Run.Status, s.Run.PauseReason = StatusPaused, "report_translation_missing"
					addEvent(s, "run_paused", "report-only pause", nil)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				cancel()
				select {
				case <-childStopped:
					t.Fatal("report pause cancelled an admitted business worker")
				case <-time.After(250 * time.Millisecond):
				}
			}
			view, err := store.Observe(id)
			if err != nil || len(view.Workers) != 2 || view.Workers[0].ID != live.ID || view.Workers[0].Status != "running" || view.Workers[1].TaskID != task.ID || view.Workers[1].Status != "running" {
				t.Fatalf("%s: ready work was not dispatched beside the live child: %+v %v", window, view.Workers, err)
			}
		})
	}
}

func TestPiNaturalWaitResumesDirectedInput(t *testing.T) {
	for _, input := range []string{"reply", "child_follow_up", "child_steer", "resolved"} {
		t.Run(input, func(t *testing.T) {
			a, store, id, live := settlementFixture(t)
			unlock, err := store.AcquireRunLock(live.RunID)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			if _, err := a.SetPlanCapacity(id, 2); err != nil {
				t.Fatal(err)
			}
			paused := addNaturalWaitWorker(t, a, store, id, PlanTask{ID: "input", Goal: "continue with directed operator input"})
			if err := settlementOperation(t, a, store, id, paused, func(s *Snapshot) {
				s.Run.Status, s.Run.PauseReason = StatusPaused, "waiting_input: decision"
			}); err != nil {
				t.Fatal(err)
			}
			help, err := a.SendWorkerMessageRelated(id, paused.ID, "parent", "need a decision", "help", "")
			if err != nil {
				t.Fatal(err)
			}
			helpID := help.WorkerMessages[len(help.WorkerMessages)-1].ID
			if err := a.DeliverWorkerMessages(id); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			defer func() { cancel(); a.StopWorkers(context.Background()); a.CloseMCP() }()
			requests := make(chan ModelRequest, 1)
			a.provider = settlementProviderFunc(func(ctx context.Context, request ModelRequest) (ModelResponse, error) {
				select {
				case requests <- request:
				case <-ctx.Done():
					return ModelResponse{}, ctx.Err()
				}
				<-ctx.Done()
				return ModelResponse{}, ctx.Err()
			})
			done := make(chan error, 1)
			go func() { done <- a.waitPiWorkers(ctx, id); close(done) }()
			defer func() { cancel(); <-done }()
			awaitNaturalWaitSubscription(t, ctx, store, id, done)
			const answer = "directed-input-answer"
			if strings.HasPrefix(input, "child_") {
				_, err = a.QueueMessage(paused.RunID, strings.TrimPrefix(input, "child_"), answer)
			} else {
				_, err = a.SendWorkerMessageRelated(id, "parent", paused.ID, answer, input, helpID)
			}
			if err != nil {
				t.Fatal(err)
			}
			if input == "resolved" {
				select {
				case <-requests:
					t.Fatal("resolution notice resumed a waiting-input worker")
				case err := <-done:
					t.Fatalf("resolution notice ended the unchanged natural wait: %v", err)
				case <-time.After(2500 * time.Millisecond):
				}
			} else {
				select {
				case request := <-requests:
					found := false
					for _, m := range request.Messages {
						found = found || m.Role == "user" && strings.Contains(m.Content, answer)
					}
					if !found {
						t.Fatal("resumed worker did not receive its directed input")
					}
				case <-ctx.Done():
					t.Fatal("waiting-input worker did not resume while the other child stayed live")
				}
			}
			view, err := store.Observe(id)
			if err != nil || len(view.Workers) != 2 || view.Workers[0].ID != live.ID || view.Workers[0].Status != "running" {
				t.Fatalf("input handling changed the unrelated live worker: %+v %v", view.Workers, err)
			}
			current := view.Workers[1]
			if current.ID != paused.ID || current.RunID != paused.RunID {
				t.Fatalf("input replaced the original worker: %+v", current)
			}
			if input == "resolved" {
				if current.Status != "paused" || current.CleanupStatus != "completed" || current.Visit != paused.Visit {
					t.Fatalf("resolution changed the paused visit: %+v", current)
				}
			} else if current.Status != "running" || current.CleanupStatus != "pending" || current.Visit != paused.Visit+1 {
				t.Fatalf("input did not resume exactly the next visit: %+v", current)
			}
		})
	}
}
