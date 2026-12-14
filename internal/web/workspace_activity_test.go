package web

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"trace/internal/agent"
)

func TestActivityWorkspaceHTTPUsesBoundedWindowAndRealTotals(t *testing.T) {
	s, a := fixture(t, nil)
	snap, err := a.Create("activity")
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Store().Update(snap.Run.ID, func(v *agent.Snapshot) error {
		v.Messages = nil
		for i := 0; i < 100; i++ {
			id := fmt.Sprint("r", i)
			v.Messages = append(v.Messages, agent.Message{Role: "assistant", RequestID: id, Content: id})
			v.Requests = append(v.Requests, agent.ModelRequest{ID: id})
			v.Responses = append(v.Responses, agent.ResponseRecord{RequestID: id})
			v.Actions = append(v.Actions, agent.Action{RequestID: id, CallID: "same", Status: "completed", Result: &agent.ToolResult{}})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	w := request(t, s.Handler(), "GET", "/api/runs/"+snap.Run.ID+"?view=workspace&activity=true", nil, 200)
	var raw map[string]json.RawMessage
	if err = json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["result"]; ok {
		t.Fatal("display asserted unvalidated result")
	}
	if _, ok := raw["coverage"]; ok {
		t.Fatal("display asserted source coverage")
	}
	var got struct {
		Messages []agent.Message   `json:"messages"`
		Actions  []agent.Action    `json:"actions"`
		Page     agent.MessagePage `json:"messages_page"`
		Totals   map[string]int    `json:"totals"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) != 40 || len(got.Actions) != 40 || got.Page.Total != 100 || got.Page.Start != 60 || !got.Page.HasBefore || got.Totals["actions"] != 100 || got.Totals["artifacts"] != 0 {
		t.Fatalf("bad activity page: %+v", got)
	}
	full := request(t, s.Handler(), "GET", "/api/runs/"+snap.Run.ID+"?view=workspace", nil, 200)
	if err = json.Unmarshal(full.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["coverage"]; !ok {
		t.Fatal("full workspace lost validation")
	}
}

func TestActivityPagePreservesCrossPageToolOwnerAndPreview(t *testing.T) {
	s, a := fixture(t, nil)
	snap, err := a.Create("tool history")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("正文", 1000)
	_, err = a.Store().Update(snap.Run.ID, func(v *agent.Snapshot) error {
		v.Messages = nil
		for _, id := range []string{"old", "latest"} {
			call := agent.ToolCall{ID: "shared", Name: "exec", Arguments: id}
			v.Messages = append(v.Messages, agent.Message{ID: id, Role: "assistant", RequestID: id, ToolCalls: []agent.ToolCall{call}}, agent.Message{ID: id + "-reply", Role: "tool", ToolCallID: call.ID, Content: body})
			v.Requests = append(v.Requests, agent.ModelRequest{ID: id, Messages: []agent.Message{{Content: body}}})
			v.Responses = append(v.Responses, agent.ResponseRecord{RequestID: id})
			v.Actions = append(v.Actions, agent.Action{RequestID: id, CallID: call.ID, Result: &agent.ToolResult{Stdout: body}})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/runs/" + snap.Run.ID + "/messages"
	request(t, s.Handler(), "GET", base+"?call=shared&limit=1", nil, 400)
	w := request(t, s.Handler(), "GET", base+"?before=latest&limit=1", nil, 200)
	var got workspaceView
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	page := got.MessagesPage
	if page.Total != 4 || page.Start != 1 || page.End != 2 || !page.HasBefore || !page.HasAfter || page.Newest != "old-reply" || len(got.Messages) != 1 {
		t.Fatalf("wrong page: %+v", page)
	}
	m := got.Messages[0]
	if m.RequestID != "old" || !m.Preview || m.ContentBytes != len(body) || len(m.Content) == 0 || len(m.Content) > 4096 {
		t.Fatal("tool preview lost its off-page assistant or original length")
	}
	if len(got.Requests) != 2 || got.Requests[0].ID != "old" || got.Requests[1].ID != "latest" || len(got.Requests[0].MessageRefs) != 0 || len(got.Requests[0].Messages) != 0 {
		t.Fatal("page and latest request identities or raw-detail boundary changed")
	}
	if len(got.Actions) != 1 || got.Actions[0].RequestID != "old" || got.Actions[0].Result == nil || len(got.Actions[0].Result.Stdout) > 4096 {
		t.Fatal("reused tool ID crossed request boundaries")
	}
}
