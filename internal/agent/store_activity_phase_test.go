package agent

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestActivityPhaseMatchesTreeAcrossPages(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			store, parent, id, _ := progressTreeFixture(t, backend)
			at := time.Unix(1700000000, 0).UTC()
			call := ToolCall{ID: "same", Name: "read", Arguments: `{}`}
			ready := Action{CallID: call.ID, Name: call.Name, Status: "result_ready", Result: &ToolResult{Stdout: "original"}}
			updateTreeRun(t, store, id, func(s *Snapshot) {
				s.Run.Status = StatusWaitingTool
				s.Requests = []ModelRequest{{ID: "old"}, {ID: "new"}}
				s.Responses = []ResponseRecord{{RequestID: "old"}, {RequestID: "new"}}
				s.Messages = []Message{
					{ID: "first", Role: "assistant", RequestID: "old", ToolCalls: []ToolCall{call}},
					{ID: "reply", Role: "tool", ToolCallID: call.ID},
					{ID: "last", Role: "assistant", RequestID: "new", ToolCalls: []ToolCall{call}},
				}
				ready.RequestID = "old"
				s.Actions = []Action{ready}
			})
			check := func(want string) *ActivityPhase {
				t.Helper()
				p, err := store.ActivityWorkspace(id)
				if err != nil {
					t.Fatal(err)
				}
				old, err := store.MessageWorkspace(context.Background(), id, MessagePageQuery{Before: "last", Limit: 1})
				if err != nil {
					t.Fatal(err)
				}
				_, nodes := treeRows(t, store, parent)
				if len(nodes) == 0 || p.CurrentPhase == nil || p.CurrentPhase.Phase != want || !reflect.DeepEqual(p.CurrentPhase, old.CurrentPhase) || nodes[0].Phase != want {
					t.Fatalf("want %s; current=%+v old=%+v tree=%+v", want, p.CurrentPhase, old.CurrentPhase, nodes)
				}
				if len(old.Snapshot.Messages) != 1 || old.Snapshot.Messages[0].ID != "reply" || len(old.Snapshot.Actions) == 0 || old.Snapshot.Actions[0].Status != "result_ready" {
					t.Fatal("old window or original action changed")
				}
				return p.CurrentPhase
			}
			check("waiting_tool")
			updateTreeRun(t, store, id, func(s *Snapshot) {
				ready.RequestID = "new"
				s.Actions = append(s.Actions, ready)
				// The latest model request need not own the latest tool batch.
				s.Requests = append(s.Requests, ModelRequest{ID: "review", Purpose: "evidence_review"})
				s.Responses = append(s.Responses, ResponseRecord{RequestID: "review"})
			})
			check("result_ready").Phase = "mutated"
			check("result_ready")
			updateTreeRun(t, store, id, func(s *Snapshot) {
				s.Messages = append(s.Messages, Message{Role: "tool", ToolCallID: call.ID})
			})
			check("waiting_tool")
			updateTreeRun(t, store, id, func(s *Snapshot) { s.Run.Status = StatusRunning })
			check("running")
			if backend == "sqlite" {
				cached := store.activityCache.entries[id]
				updateTreeRun(t, store, id, func(s *Snapshot) { s.Run.UpdatedAt = at })
				check("running")
				if store.activityCache.entries[id] != cached {
					t.Fatal("telemetry-only update discarded the activity cache")
				}
			}
			updateTreeRun(t, store, id, func(s *Snapshot) { s.Run.Status = StatusWaitingTool })
			check("waiting_tool")
			updateTreeRun(t, store, id, func(s *Snapshot) {
				s.Run.Status = StatusRunning
				s.Requests = append(s.Requests, ModelRequest{ID: "next", CreatedAt: at})
			})
			model := check("model")
			if model.StartedAt == nil || !model.StartedAt.Equal(at) || len(model.Tools) != 0 {
				t.Fatalf("model: %+v", model)
			}
			updateTreeRun(t, store, id, func(s *Snapshot) {
				s.Actions = append(s.Actions, Action{RequestID: "next", CallID: "wait", Status: "started", Name: "worker_wait", StartedAt: at}, Action{RequestID: "next", CallID: "active", Status: "running", Name: "write"})
			})
			tools := check("tool")
			if !tools.WaitingForWorkers || tools.StartedAt == nil || !tools.StartedAt.Equal(at) || !slices.Equal(tools.Tools, []string{"write"}) {
				t.Fatalf("in-flight only: %+v", tools)
			}
			updateTreeRun(t, store, id, func(s *Snapshot) { s.Run.Status = StatusPaused })
			check("paused")
		})
	}
}
