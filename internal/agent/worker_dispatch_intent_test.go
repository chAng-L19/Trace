package agent

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestDispatchRegistrationRechecksRequiredAsset(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			ctx := context.Background()
			a, store := treeCapacityAgent(t, backend, successProvider{})
			id := createTestRun(t, a)
			asset := Asset{ID: "document", Kind: "document", Value: "minutes"}
			setScope := func(scope string) {
				t.Helper()
				asset.Scope = scope
				if _, err := a.UpsertAsset(id, asset); err != nil {
					t.Fatal(err)
				}
			}
			setScope("included")
			task := PlanTask{ID: "read", Goal: "Review minutes", RequiredAssetIDs: []string{asset.ID}}
			if _, err := a.SetPlan(id, []PlanTask{task}); err != nil {
				t.Fatal(err)
			}
			childID, err := newID()
			if err != nil {
				t.Fatal(err)
			}
			w := AgentWorker{ID: "preparing-worker", TaskID: task.ID, RunID: childID, Status: "running", Visit: 1}
			parent, unlock, err := a.reserveDispatchTask(ctx, id, task.ID, w.ID, childID)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			task = parent.Plan.Tasks[0]
			manifest, err := a.newWorkerContext(&parent, task)
			if err != nil {
				t.Fatal(err)
			}
			manifest.RunID, manifest.WorkerID = childID, w.ID
			if _, err := a.CreateConfigured(task.Goal, RunConfiguration{runID: childID, workerTask: &task, workerContext: manifest, inheritedRun: &parent.Run, role: "worker"}); err != nil {
				t.Fatal(err)
			}
			setScope("excluded") // After the successful claim, before publication.
			err = a.registerPreparedWorker(ctx, ctx, id, w, manifest)
			var blocked *TaskBlockedError
			if !errors.As(err, &blocked) || !slices.Equal(blocked.MissingAssetIDs, []string{asset.ID}) {
				t.Fatalf("registration should report the excluded asset, got %v", err)
			}
			if err := a.abortDispatchPreparation(id, task.ID, w.ID, childID, err); err != nil {
				t.Fatal(err)
			}
			parent, err = store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			after := parent.Plan.Tasks[0]
			if after.Status != "pending" || after.WorkerID != "" || after.ChildRunID != "" || after.DispatchPhase != "" || occupiedWorkerSlots(&parent) != 0 || len(parent.Workers) != 0 {
				t.Fatalf("preparation still owns the task: %+v", after)
			}
			for _, event := range parent.Events {
				if event.Type == "worker_started" {
					t.Fatal("excluded asset admitted a worker")
				}
			}
			aborted, err := store.Load(childID)
			if err != nil || aborted.Run.Status != StatusCancelled || len(aborted.Requests)+len(aborted.Actions) != 0 {
				t.Fatalf("preparation executed or not retired: status=%s err=%v", aborted.Run.Status, err)
			}
			setScope("included")
			retry, err := a.DispatchTask(ctx, id, task.ID)
			if err != nil || retry.RunID == "" || retry.RunID == childID {
				t.Fatalf("restored asset did not admit a fresh worker: %+v, %v", retry, err)
			}
			if _, err := waitAllTestWorkers(a, ctx, id, 5); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPlanReplaceRevokesRemovedDispatchSelection(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			ctx := context.Background()
			a, store := treeCapacityAgent(t, backend, successProvider{})
			id := createTestRun(t, a)
			keep := PlanTask{ID: "keep", Goal: "Review index"}
			old := PlanTask{ID: "x", Goal: "Review minutes"}
			if _, err := a.SetPlan(id, []PlanTask{keep, old}); err != nil {
				t.Fatal(err)
			}
			if err := a.setContinuedDispatch(ctx, id, "", true); err != nil {
				t.Fatal(err)
			}
			replaced, err := a.SetPlan(id, []PlanTask{keep})
			if err != nil || !slices.Equal(replaced.Plan.ContinuousDispatch, []string{keep.ID}) {
				t.Fatalf("replacement retained stale authority or revoked surviving selection: %v, %v", replaced.Plan.ContinuousDispatch, err)
			}
			// An old snapshot may already contain a dangling ID from before the fix.
			if _, err := store.Update(id, func(s *Snapshot) error {
				s.Plan.ContinuousDispatch = append(s.Plan.ContinuousDispatch, old.ID)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := a.UpdatePlan(id, []PlanTask{{ID: old.ID, Goal: "Translate appendix"}}, "append"); err != nil {
				t.Fatal(err)
			}
			selected := context.WithValue(ctx, continuedDispatchKey{}, true)
			_, err = a.claimTaskWithChild(selected, id, old.ID, "worker", 30, "child", store.Update)
			var changed *schedulingCandidateChangedError
			if !errors.As(err, &changed) {
				t.Fatalf("reused ID must require a new selection: %v", err)
			}
			saved, err := store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			task, err := planTask(&saved, old.ID)
			if err != nil || task.Status != "pending" || task.WorkerID != "" || task.ChildRunID != "" || !slices.Equal(saved.Plan.ContinuousDispatch, []string{keep.ID}) {
				t.Fatalf("unexpected persisted task or selection: %+v, %v, %v", task, saved.Plan.ContinuousDispatch, err)
			}
			for _, event := range saved.Events {
				if event.Type == "task_claimed" {
					t.Fatal("removed selection authorized a claim")
				}
			}
		})
	}
}

func TestContinuousSingleTaskDispatchReceipt(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		state := "dispatched"
		if blocked {
			state = "blocked"
		}
		t.Run(state, func(t *testing.T) {
			a, _ := newTestAgent(t, successProvider{})
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := a.StopWorkers(ctx); err != nil {
					t.Error(err)
				}
			})
			id := createTestRun(t, a)
			task := PlanTask{ID: "index", Goal: "Index minutes"}
			if blocked {
				task.RequiredAssetIDs = []string{"missing"}
			}
			if _, err := a.SetPlan(id, []PlanTask{task}); err != nil {
				t.Fatal(err)
			}
			value, err := a.builtin(context.Background(), id, ToolCall{Name: "worker_dispatch", Arguments: `{"task_id":"index","continuous":true}`})
			if err != nil {
				t.Fatal(err)
			}
			wire, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			var got FrontierDispatchResult
			if err := json.Unmarshal(wire, &got); err != nil {
				t.Fatal(err)
			}
			if got.State != state || got.Workers == nil {
				t.Fatalf("want frontier receipt with state %s and workers array: %s", state, wire)
			}
			if blocked {
				if len(got.Workers) != 0 || len(got.Blockers) != 1 || got.Blockers[0].TaskID != task.ID || got.Blockers[0].Kind != "prerequisite" {
					t.Fatalf("blocked receipt: %s", wire)
				}
			} else if len(got.Workers) != 1 || got.Workers[0].TaskID != task.ID || got.Workers[0].RunID == "" || len(got.Blockers) != 0 {
				t.Fatalf("allowed receipt: %s", wire)
			}
		})
	}
}
