package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"trace/internal/mcp"
)

func addLargeDirectory(a *Agent) {
	for i := 0; i < 60; i++ {
		d := ToolDefinition{Type: "function"}
		d.Function.Name = fmt.Sprintf("large-%02d", i)
		d.Function.Description = "bulk unrelated capability " + strings.Repeat("schema detail ", 400)
		d.Function.Parameters = map[string]any{"type": "object"}
		a.registry.tools[d.Function.Name] = RegisteredTool{Definition: d, Adapter: "mcp", ServerName: "bulk", RemoteName: d.Function.Name}
	}
}

func TestToolProjectionSearchSelectHTTPAndResume(t *testing.T) {
	server, calls, _ := integrationServer(t, "success")
	toolID := mcp.ToolID("fixture", "echo")
	args, _ := json.Marshal(map[string]any{"ids": []string{toolID}})
	p := &scriptedProvider{responses: []ModelResponse{
		{ToolCalls: []ToolCall{{ID: "find", Name: "tool_search", Arguments: `{"query":"fixture echo"}`}}},
		{ToolCalls: []ToolCall{{ID: "select", Name: "tool_select", Arguments: string(args)}}},
		{ToolCalls: []ToolCall{{ID: "execute", Name: toolID, Arguments: `{"message":"selected"}`}}},
		{Content: "complete"},
	}}
	a, store := newTestAgent(t, p)
	addIntegrationMCP(t, a, mcp.Config{Name: "fixture", URL: server.URL})
	addLargeDirectory(a)
	all := len(a.registry.Definitions())
	if EstimateContextTokens(nil, a.registry.Definitions()) <= 250000 {
		t.Fatal("fixture directory too small")
	}
	start, err := a.CreateConfigured("projection", RunConfiguration{role: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	id := start.Run.ID
	two := 2
	a.ConfigureBudget(BudgetOverride{MaxModelRequests: &two})
	s, err := a.Run(context.Background(), id)
	if err != nil || s.Run.Status != StatusPaused || s.Run.ToolSelection == nil || len(s.Run.ToolSelection.IDs) != 1 || s.Run.ToolSelection.IDs[0] != toolID {
		t.Fatalf("selection not persisted: %v %+v", err, s.Run)
	}
	if len(s.Requests[0].Tools) >= len(builtinDefinitions()) || !responsibilityHasTool(s.Requests[0], "tool_select") || responsibilityHasTool(s.Requests[0], toolID) || len(a.registry.Definitions()) != all {
		t.Fatal("full registry mutated or large schemas leaked")
	}
	if !strings.Contains(s.Actions[0].Result.Stdout, toolID) || calls.Load() != 0 {
		t.Fatal("search did not discover stable ID or executed remote prematurely")
	}
	restarted, _ := New(store, p, "")
	addIntegrationMCP(t, restarted, mcp.Config{Name: "fixture", URL: server.URL})
	addLargeDirectory(restarted)
	twenty := 20
	restarted.ConfigureBudget(BudgetOverride{MaxModelRequests: &twenty})
	s, err = restarted.Run(context.Background(), id)
	if err != nil || s.Run.Status != StatusCompleted || calls.Load() != 1 {
		t.Fatalf("selected MCP call did not execute once: %v %+v", err, s.Run)
	}
	if len(s.Requests[2].Tools) != 1+len(s.Requests[0].Tools) || !responsibilityHasTool(s.Requests[2], toolID) {
		t.Fatal("selected schema not restored after restart")
	}
	for _, req := range s.Requests {
		if req.ContextTokens > 250000-16384 {
			t.Fatal("unbounded projected request")
		}
	}
	actual := s.Actions[2]
	if actual.Name != toolID || actual.RemoteName != "echo" || actual.ServerName != "fixture" {
		t.Fatal("tool provenance lost")
	}
	branch, err := restarted.Branch(id, s.Messages[len(s.Messages)-1].ID)
	if err != nil || branch.Run.ToolSelection == nil || branch.Run.ToolSelection.IDs[0] != toolID {
		t.Fatal("branch lost tool selection")
	}
}

func TestToolProjectionFirstAddPreservesAutoDirectory(t *testing.T) {
	for _, name := range []string{"fits", "union_over_budget"} {
		t.Run(name, func(t *testing.T) {
			p := &scriptedProvider{responses: []ModelResponse{
				{ToolCalls: []ToolCall{{ID: "add", Name: "tool_select", Arguments: `{"ids":["assets"]}`}}},
				{Content: "done"},
			}}
			a, _ := newTestAgent(t, p)
			server, _, _ := integrationServer(t, "success")
			addIntegrationMCP(t, a, mcp.Config{Name: "fixture", URL: server.URL})
			echo := mcp.ToolID("fixture", "echo")
			s, err := a.CreateConfigured("inspect asset coverage", RunConfiguration{role: "worker", Budget: &Budget{MaxModelRequests: 2}})
			if err != nil {
				t.Fatal(err)
			}
			fits := name == "fits"
			if !fits {
				// Either schema fits alone; their combined wire text exceeds the input limit.
				for _, id := range []string{echo, "assets"} {
					tool := a.registry.tools[id]
					tool.Definition.Function.Description += strings.Repeat("x", contextInputLimit(s.Run.Context)/2)
					a.registry.tools[id] = tool
				}
			}
			s, err = a.Run(context.Background(), s.Run.ID)
			if err != nil || len(p.requests) != 2 || len(s.Actions) != 1 || s.Actions[0].Result == nil {
				t.Fatalf("provider requests=%d actions=%d pause=%s err=%v", len(p.requests), len(s.Actions), s.Run.PauseReason, err)
			}
			first, next := p.requests[0], p.requests[1]
			if !responsibilityHasTool(first, echo) || responsibilityHasTool(first, "assets") {
				t.Fatal("expected an auto-visible echo and a deferred assets schema")
			}
			for _, tool := range first.Tools {
				if !responsibilityHasTool(next, tool.Function.Name) {
					t.Fatalf("first add withdrew %q from next provider request", tool.Function.Name)
				}
			}
			added := 0
			if fits {
				added = 1
			}
			if len(next.Tools) != len(first.Tools)+added || responsibilityHasTool(next, "assets") != fits {
				t.Fatalf("next provider schema count=%d, want %d; assets should be present=%t", len(next.Tools), len(first.Tools)+added, fits)
			}
			var selections int
			for _, event := range s.Events {
				if event.Type == "tools_selected" {
					selections++
				}
			}
			if selections != added {
				t.Fatalf("persisted %d selection events, want %d", selections, added)
			}
			result := s.Actions[0].Result
			if fits {
				if result.ExitCode != 0 || s.Run.ToolSelection == nil || s.Run.ToolSelection.MCPServers[echo] != "fixture" {
					t.Fatalf("add failed or lost MCP ownership: result=%+v selection=%+v", result, s.Run.ToolSelection)
				}
				return
			}
			if result.ExitCode == 0 || !strings.Contains(result.Error, "exceed context budget") || s.Run.ToolSelection != nil {
				t.Fatalf("over-budget add must fail without changing auto: result=%+v selection=%+v", result, s.Run.ToolSelection)
			}
			replaced, err := a.SelectTools(s.Run.ID, []string{"assets"}, true)
			if err != nil || replaced.Run.ToolSelection == nil || !slices.Equal(replaced.Run.ToolSelection.IDs, []string{"assets"}) {
				t.Fatalf("explicit replacement should fit: selection=%+v err=%v", replaced.Run.ToolSelection, err)
			}
		})
	}
}

func TestToolProjectionSelectionErrorsAreAtomic(t *testing.T) {
	a, store := newTestAgent(t, successProvider{})
	addLargeDirectory(a)
	start, err := a.CreateConfigured("projection", RunConfiguration{role: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	id := start.Run.ID
	if _, err := a.SelectTools(id, []string{"large-00"}, true); err != nil {
		t.Fatal(err)
	}
	before, _ := store.Load(id)
	for _, ids := range [][]string{{"does-not-exist"}, {"exec"}} {
		if _, err := a.SelectTools(id, ids, true); err == nil {
			t.Fatal("invalid selection accepted")
		}
	}
	var all []string
	for i := 0; i < 60; i++ {
		all = append(all, fmt.Sprintf("large-%02d", i))
	}
	if _, err := a.SelectTools(id, all, true); err == nil {
		t.Fatal("over-budget selection accepted")
	}
	after, _ := store.Load(id)
	b, _ := json.Marshal(before)
	c, _ := json.Marshal(after)
	if string(b) != string(c) {
		t.Fatal("failed selection changed snapshot")
	}
	page, err := a.SearchTools("bulk", 55, 10)
	if err != nil || page.Total != 60 || len(page.Tools) != 5 || page.NextOffset != 60 {
		t.Fatal("search pagination dropped capabilities")
	}
	s, err := a.SelectTools(id, []string{}, true)
	if err != nil || len(s.Run.ToolSelection.IDs) != 0 {
		t.Fatal("selection clear failed")
	}
	defs, _, err := a.modelTools(&s, "")
	if err != nil || len(defs) >= len(builtinDefinitions()) || !responsibilityHasTool(ModelRequest{Tools: defs}, "tool_search") {
		t.Fatal("clear did not preserve discovery tools")
	}
}

func TestToolProjectionMissingSelectedRegistryPauses(t *testing.T) {
	a, store := newTestAgent(t, successProvider{})
	addLargeDirectory(a)
	start, err := a.Create("resume with stored tool selection")
	if err != nil {
		t.Fatal(err)
	}
	id := start.Run.ID
	if _, err := a.SelectTools(id, []string{"large-00"}, true); err != nil {
		t.Fatal(err)
	}
	restarted, _ := New(store, successProvider{}, "")
	s, err := restarted.Run(context.Background(), id)
	if err != nil || s.Run.Status != StatusPaused || len(s.Requests) != 0 || !strings.Contains(s.Run.PauseReason, "no longer registered") {
		t.Fatal("missing selected identity silently dropped")
	}
}

func TestOnDemandBuiltinDiscoverySelectionAndRestart(t *testing.T) {
	a, store := newTestAgent(t, successProvider{})
	s, err := a.Create("inspect asset coverage")
	if err != nil {
		t.Fatal(err)
	}
	id := s.Run.ID
	before := len(a.registry.Definitions())
	defs, _, err := a.modelTools(&s, "")
	if err != nil || responsibilityHasTool(ModelRequest{Tools: defs}, "assets") || !responsibilityHasTool(ModelRequest{Tools: defs}, "session_read") {
		t.Fatal("unexpected initial schema set", err)
	}
	matches, err := a.SearchTools("assets", 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range matches.Tools {
		found = found || m.ID == "assets" && m.Adapter == "builtin"
	}
	if !found {
		t.Fatal("builtin missing from search")
	}
	if _, err := a.SelectTools(id, []string{"assets"}, true); err != nil {
		t.Fatal(err)
	}
	restart, err := New(store, successProvider{}, "")
	if err != nil {
		t.Fatal(err)
	}
	s, err = store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	q, err := restart.preparePiRequest(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !responsibilityHasTool(q, "assets") || responsibilityHasTool(q, "asset_relate") || q.ContextManifest == nil || len(restart.registry.Definitions()) != before || !hasString(s.Run.ToolSelection.IDs, "assets") {
		t.Fatal("request, manifest, full registry or saved selection lost")
	}
}

func TestOnDemandSelectionStartsNextRequest(t *testing.T) {
	const args = "{ }"
	p := &scriptedProvider{responses: []ModelResponse{
		{ToolCalls: []ToolCall{{ID: "select", Name: "tool_select", Arguments: `{"ids":["assets"]}`}, {ID: "early", Name: "assets", Arguments: args}}},
		{ToolCalls: []ToolCall{{ID: "selected", Name: "assets", Arguments: args}}},
	}}
	a, _ := newTestAgent(t, p)
	two := 2
	a.ConfigureBudget(BudgetOverride{MaxModelRequests: &two})
	s, err := a.Create("inspect asset coverage")
	if err != nil {
		t.Fatal(err)
	}
	s, err = a.Run(context.Background(), s.Run.ID)
	if err != nil || len(s.Requests) != 2 {
		t.Fatalf("requests=%d, status=%s, err=%v", len(s.Requests), s.Run.Status, err)
	}
	if responsibilityHasTool(s.Requests[0], "assets") || !responsibilityHasTool(s.Requests[1], "assets") {
		t.Fatal("selection changed wrong request")
	}
	if _, ok := a.registry.Lookup("assets"); !ok {
		t.Fatal("missing registration")
	}
	observations := map[string]Evidence{}
	for _, e := range s.Evidence {
		observations[e.CallID] = e
	}
	if early := observations["early"]; early.Type != "runtime_observation" || early.Verification == "verified" {
		t.Fatalf("unselected call treated as executed: %+v", early)
	}
	if selected := observations["selected"]; selected.Type != "tool_execution" || verifyEvidence(&s, &selected) != "verified" {
		t.Fatalf("selected call lacks execution source: %+v", selected)
	}
	for _, action := range s.Actions {
		if action.CallID == "early" {
			t.Fatal("unselected call created an action")
		}
		if action.CallID == "selected" && (action.Arguments != args || !actionMatchesResponse(&s, action)) {
			t.Fatal("original call arguments differ from archived response")
		}
	}
}
