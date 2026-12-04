package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestWaitWorkersWakesOnSavedObservationWithoutMessage(t *testing.T) {
	a, store, id, w := settlementFixture(t)
	unlock, err := store.AcquireRunLock(w.RunID)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	written := make(chan error, 1)
	timer := time.AfterFunc(500*time.Millisecond, func() {
		_, err := store.Update(w.RunID, func(s *Snapshot) error {
			s.Run.Status = StatusRunning
			content := strings.Repeat("saved observation", 200)
			appendToolResult(s, "saved-observation", content, "runtime_observation")
			s.WorkerCheckpoint = &WorkerCheckpoint{WorkerHandoff: WorkerHandoff{Progress: "saved progress", NextAction: "continue existing worker", EvidenceIDs: []string{s.Evidence[len(s.Evidence)-1].ID}}}
			return nil
		})
		written <- err
	})
	defer timer.Stop()
	var reason string
	snapshot, err := a.waitWorkers(ctx, id, 6, &reason)
	if err != nil || reason != "state_changed" || len(snapshot.WorkerMessages) != 0 || snapshot.Workers[0].Status != "running" || snapshot.Workers[0].CleanupStatus != "pending" {
		t.Fatalf("saved observation did not wake independently: reason=%q err=%v", reason, err)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	rows, err := a.runningWorkerObservations(ctx, id)
	if err != nil || len(rows) != 1 {
		t.Fatalf("missing saved observation: %+v %v", rows, err)
	}
	row := rows[0]
	if !row.Available || row.RunID != w.RunID || row.EvidenceCount != 1 || row.LatestEvidence == nil || row.LatestEvidence.CallID != "saved-observation" || row.LatestEvidence.Status != "unverified" || !row.LatestEvidence.Truncated || len(row.LatestEvidence.Summary) > 1024 || row.Checkpoint == nil || row.Checkpoint.Progress != "saved progress" {
		t.Fatalf("preview lost source, bounds or verification state: %+v", row)
	}
}

func TestCoordinatorReceivesSavedChildObservationsWithoutQuery(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, _, store, id, w := executorFixture(t, backend)
			unlock, err := store.AcquireRunLock(w.RunID)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			var previous ModelRequest
			for _, fact := range []string{"observed-first", "observed-second"} {
				if _, err := store.Update(w.RunID, func(s *Snapshot) error {
					s.Run.Status = StatusRunning
					appendToolResult(s, fact, fact, "runtime_observation")
					s.WorkerCheckpoint = &WorkerCheckpoint{WorkerHandoff: WorkerHandoff{Progress: fact, NextAction: "continue existing worker"}}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if fact == "observed-second" {
					for _, mode := range []string{"natural", "tool"} {
						ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
						ctx = workerObservationContext(ctx, id, previous)
						var waitErr error
						if mode == "natural" {
							waitErr = a.waitPiWorkers(ctx, id)
						} else {
							var reason string
							_, waitErr = a.waitWorkers(ctx, id, 1, &reason)
							if waitErr == nil && reason != "state_changed" {
								t.Fatalf("pre-wait observation was lost: reason=%q", reason)
							}
						}
						cancel()
						if waitErr != nil {
							t.Fatalf("%s wait missed fact saved during model: %v", mode, waitErr)
						}
					}
				}
				request, err := a.preparePiRequest(context.Background(), id)
				if err != nil {
					t.Fatal(err)
				}
				previous = request
				visible := false
				for _, message := range request.Messages {
					if strings.Contains(message.Content, "Saved child observations") && strings.Contains(message.Content, fact) && strings.Contains(message.Content, w.RunID) && strings.Contains(message.Content, "unverified") {
						visible = true
					}
				}
				if !visible {
					t.Fatalf("saved child fact was not supplied automatically: %s", fact)
				}
			}
			parent, err := store.Load(id)
			if err != nil || len(parent.Actions) != 0 || len(parent.Evidence) != 0 || parent.Workers[0].Status != "running" || parent.Workers[0].CleanupStatus != "pending" {
				t.Fatalf("observation changed owner or manufactured parent evidence: %+v %v", parent.Run, err)
			}
		})
	}
}

func TestPiWaitSeesChildStartedDuringModel(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, mode := range []string{"natural", "recovered_tool"} {
			t.Run(backend+"/"+mode, func(t *testing.T) {
				a, store := responsibilityAgent(t, backend, MockProvider{})
				root, err := a.Create("continue independent research")
				if err != nil {
					t.Fatal(err)
				}
				request, err := a.preparePiRequest(context.Background(), root.Run.ID)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(requestRuntimeObservations(root.Run.ID, request), workerObservationHeader) {
					t.Fatal("initial request unexpectedly had child observations")
				}
				if mode == "recovered_tool" {
					_, err = store.Update(root.Run.ID, func(s *Snapshot) error {
						s.Run.Status = StatusWaitingTool
						s.Messages = append(s.Messages, Message{Role: "assistant", RequestID: request.ID, ToolCalls: []ToolCall{{ID: "wait", Name: "worker_wait", Arguments: `{"seconds":1}`}}})
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
				}
				w := addNaturalWaitWorker(t, a, store, root.Run.ID, PlanTask{ID: "new", Goal: "independent observation"})
				unlock, err := store.AcquireRunLock(w.RunID)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
				if _, err := store.Update(w.RunID, func(s *Snapshot) error {
					appendToolResult(s, "late-fact", "fact saved while parent model ran", "runtime_observation")
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				loop := &piTurns{a: a, id: root.Run.ID, request: request}
				if mode == "natural" {
					end, err := loop.Finish(ctx)
					if err != nil || end {
						t.Fatalf("natural turn missed new child fact: end=%t err=%v", end, err)
					}
					return
				}
				loop.request = ModelRequest{}
				turn, err := loop.Recover(ctx)
				if err != nil || turn == nil || len(turn.Calls) != 1 || loop.request.ID != request.ID {
					t.Fatalf("pending wait lost original request: turn=%+v request=%s err=%v", turn, loop.request.ID, err)
				}
				outcome, err := loop.Execute(ctx, turn.Calls[0], false, false)
				if err != nil || outcome.IsError {
					t.Fatalf("recovered wait failed: %+v %v", outcome, err)
				}
				var result ToolResult
				if err := json.Unmarshal([]byte(outcome.Content), &result); err != nil {
					t.Fatal(err)
				}
				var activity struct {
					WaitReason string `json:"wait_reason"`
				}
				if err := json.Unmarshal([]byte(result.Stdout), &activity); err != nil || activity.WaitReason != "state_changed" {
					t.Fatalf("recovered wait missed saved fact: %+v %v", activity, err)
				}
			})
		}
	}
}
