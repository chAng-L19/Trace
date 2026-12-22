package web

import (
	"encoding/json"
	"testing"

	"trace/internal/agent"
)

func TestActivityPhaseIndependentOfVisibleActions(t *testing.T) {
	s, a := fixture(t, nil)
	root, err := a.Create("phase")
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Store().Update(root.Run.ID, func(v *agent.Snapshot) error {
		v.Run.Status = agent.StatusWaitingTool
		v.Messages = []agent.Message{{ID: "old", Role: "user", Content: "earlier"}, {ID: "latest", Role: "assistant", RequestID: "current", ToolCalls: []agent.ToolCall{{ID: "call", Name: "read", Arguments: `{}`}}}}
		v.Requests = []agent.ModelRequest{{ID: "current"}}
		v.Responses = []agent.ResponseRecord{{RequestID: "current"}}
		v.Actions = []agent.Action{{RequestID: "current", CallID: "call", Name: "read", Status: "result_ready", Result: &agent.ToolResult{Stdout: "saved"}}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"?view=workspace&activity=true&workers=false", "/messages?before=latest&limit=1", "/messages?limit=1"} {
		w := request(t, s.Handler(), "GET", "/api/runs/"+root.Run.ID+suffix, nil, 200)
		var view struct {
			Phase   agent.ActivityPhase `json:"current_phase"`
			Actions []agent.Action      `json:"actions"`
			Page    agent.MessagePage   `json:"messages_page"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		if view.Phase.Phase != "result_ready" {
			t.Fatalf("%s: %+v", suffix, view.Phase)
		}
		if view.Page.HasAfter {
			if len(view.Actions) != 0 {
				t.Fatal("old page retained an off-page result")
			}
		} else if len(view.Actions) != 1 || view.Actions[0].Result == nil || view.Actions[0].Result.Stdout != "saved" {
			t.Fatal("latest page lost its original result")
		}
	}
}
