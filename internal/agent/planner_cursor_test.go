package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestPlainRootRequestKeepsReadWithoutPlanner(t *testing.T) {
	a, _ := newTestAgent(t, MockProvider{})
	id := createTestRun(t, a)
	req, err := a.preparePiRequest(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if req.PlannerThrough != 0 || strings.Contains(requestRuntimeObservations(id, req), "Planner observations (data):") {
		t.Fatal("plain root request unexpectedly received a planner section or cursor")
	}
	for _, tool := range req.Tools {
		if tool.Function.Name == "read" {
			return
		}
	}
	t.Fatal("plain root request lost its direct read tool")
}

// Muteki c60c8fee coordinator_reason.py binds decisions to the input watermark,
// not later graph changes. Trace already archives that boundary per request.
func TestPlannerSetPlanKeepsUnseenFactBatch(t *testing.T) {
	for _, succeeded := range []bool{false, true} {
		t.Run(fmt.Sprint(succeeded), func(t *testing.T) {
			a, store := newTestAgent(t, successProvider{})
			id := createTestRun(t, a)
			tasks := []PlanTask{{ID: "task", Goal: "work"}}
			if _, err := a.SetPlan(id, tasks); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Update(id, func(s *Snapshot) error {
				for i := 0; i < 25; i++ {
					addEvent(s, "worker_finished", fmt.Sprintf("cursor-fact-%02d", i), nil)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			_, through, err := a.plannerContextAt(id)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = store.Update(id, func(s *Snapshot) error {
				s.Requests = append(s.Requests, ModelRequest{ID: "cursor-request", PlannerThrough: through})
				response := ResponseRecord{RequestID: "cursor-request"}
				if !succeeded {
					response.Error = "provider interrupted"
				}
				s.Responses = append(s.Responses, response)
				addEvent(s, "worker_finished", "cursor-late-fact", nil)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err = a.SetPlan(id, tasks); err != nil {
				t.Fatal(err)
			}
			text, retryThrough, err := a.plannerContextAt(id)
			if err != nil {
				t.Fatal(err)
			}
			if succeeded {
				if strings.Contains(text, "cursor-fact-19") || !strings.Contains(text, "cursor-fact-20") || !strings.Contains(text, "cursor-fact-24") || !strings.Contains(text, "cursor-late-fact") {
					t.Fatalf("plan update skipped unseen observations: %s", text)
				}
			} else if retryThrough != through || !strings.Contains(text, "cursor-fact-00") || !strings.Contains(text, "cursor-fact-19") || strings.Contains(text, "cursor-fact-20") {
				t.Fatalf("plan update acknowledged failed request: through=%d want=%d text=%s", retryThrough, through, text)
			}
		})
	}
}

// New roots coordinate before dispatch; delegated Workers retain execution.
func TestPlannerRequestRoleFollowsDelegation(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store := treeCapacityAgent(t, backend, MockProvider{})
			root, err := a.Create("coordinate collection")
			if err != nil {
				t.Fatal(err)
			}
			id := root.Run.ID
			if _, err := a.SetPlan(id, []PlanTask{{ID: "collect", Goal: "collect a local fixture", ResourceKeys: []string{"fixture:one"}}}); err != nil {
				t.Fatal(err)
			}
			request := func(agent *Agent, run, prompt string) string {
				t.Helper()
				req, err := agent.preparePiRequest(context.Background(), run)
				if err != nil || len(req.Messages) == 0 || req.Messages[0].Role != "system" || !strings.HasPrefix(req.Messages[0].Content, prompt) || req.PromptHash != promptHash(prompt) {
					t.Fatalf("request for %s lost its role prompt: hash=%s err=%v", run, req.PromptHash, err)
				}
				text := requestRuntimeObservations(run, req)
				_, planner, ok := strings.Cut(text, "Planner observations (data): ")
				if !ok {
					t.Fatalf("request for %s lacks planner observations", run)
				}
				return planner
			}
			if root.Run.Responsibility != ResponsibilityCoordinator || len(root.Workers) != 0 {
				t.Fatal("root must be a coordinator before first dispatch")
			}
			first := request(a, id, a.prompt)
			if !strings.Contains(first, "worker_wait") || !strings.Contains(first, "fixture:one") {
				t.Fatal("first root request lost scheduling guidance or declared resource")
			}
			local, worker := capacityFixtureChild(t, a, id, "collect")
			delegated := request(a, id, a.prompt)
			for _, ownerField := range []string{"fixture:one", worker.ID, worker.RunID} {
				if !strings.Contains(delegated, ownerField) {
					t.Fatalf("delegated request missing owner field %q", ownerField)
				}
			}
			if _, err := local.SetPlan(worker.RunID, []PlanTask{{ID: "read", Goal: "read the assigned fixture"}}); err != nil {
				t.Fatal(err)
			}
			child, err := store.Load(worker.RunID)
			if err != nil || child.Run.Responsibility != ResponsibilityWorker || child.Run.ParentRunID != id || child.Run.ParentTaskID != "collect" || child.Prompt == root.Prompt {
				t.Fatalf("assigned child lost worker identity: %+v %v", child.Run, err)
			}
			childPlan := request(local, worker.RunID, local.workerPrompt)
			if !strings.Contains(childPlan, "read the assigned fixture") {
				t.Fatal("worker request lost its own plan")
			}
			// Compare role guidance without the changing JSON plan and fact payload.
			workerGuidance, _, _ := strings.Cut(childPlan, "\n")
			for _, rootPlan := range []string{first, delegated} {
				rootGuidance, _, _ := strings.Cut(rootPlan, "\n")
				if rootGuidance == workerGuidance {
					t.Fatal("coordinator and assigned worker received identical planner guidance")
				}
			}
			saved, err := store.Load(id)
			if err != nil || len(saved.Plan.Tasks) != 1 || len(saved.Workers) != 1 {
				t.Fatalf("missing delegated task or worker: %v", err)
			}
			task := saved.Plan.Tasks[0]
			if saved.Run.Responsibility != ResponsibilityCoordinator || task.Status != "running" || task.WorkerID != worker.ID || task.ChildRunID != worker.RunID || len(task.ResourceKeys) != 1 || task.ResourceKeys[0] != "fixture:one" || saved.Workers[0].RunID != worker.RunID {
				t.Fatal("projecting parent or child requests changed the active owner")
			}
		})
	}
}
