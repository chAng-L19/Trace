package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestBuiltinSchemasUseEmptyRequiredArrays(t *testing.T) {
	for _, tool := range builtinDefinitions() {
		params, ok := tool.Function.Parameters.(map[string]any)
		if !ok {
			t.Fatalf("%s parameters are not an object", tool.Function.Name)
		}
		if required, ok := params["required"].([]string); !ok || required == nil {
			t.Fatalf("%s required must be a non-nil array, got %#v", tool.Function.Name, params["required"])
		}
		wire, err := json.Marshal(tool)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Function struct {
				Parameters struct {
					Required json.RawMessage `json:"required"`
				} `json:"parameters"`
			} `json:"function"`
		}
		if err := json.Unmarshal(wire, &schema); err != nil {
			t.Fatal(err)
		}
		var encodedRequired []any
		if err := json.Unmarshal(schema.Function.Parameters.Required, &encodedRequired); err != nil || encodedRequired == nil {
			t.Fatalf("%s wire required must be an array, got %s", tool.Function.Name, schema.Function.Parameters.Required)
		}
	}
}

func TestEvidenceMethodGuidancePreservesOptionalSchema(t *testing.T) {
	for _, tool := range evidenceChainDefinitions() {
		if tool.Function.Name != "evidence_chain_create" {
			continue
		}
		params := tool.Function.Parameters.(map[string]any)
		if got := params["required"].([]string); strings.Join(got, ",") != "name,summary,steps" {
			t.Fatalf("method guidance changed legacy required fields: %v", got)
		}
		properties := params["properties"].(map[string]any)
		for field, terms := range map[string][]string{
			"applicability": {"fingerprints", "versions", "prerequisites", "exclusion conditions"},
			"lesson":        {"effective and ineffective routes", "verification steps", "success and failure criteria", "unresolved questions"},
			"variant":       {"approach or revision", "derived_from"},
		} {
			schema, ok := properties[field].(map[string]string)
			if !ok || schema["type"] != "string" {
				t.Fatalf("%s lost its existing string contract", field)
			}
			for _, term := range terms {
				if !strings.Contains(schema["description"], term) {
					t.Fatalf("%s guidance missing from tool schema: %s", field, term)
				}
			}
		}
		step := properties["steps"].(map[string]any)["items"].(map[string]any)
		if strings.Join(step["required"].([]string), ",") != "evidence_id" {
			t.Fatal("method guidance changed legacy source step requirements")
		}
		return
	}
	t.Fatal("evidence_chain_create missing")
}

func TestBuiltinSchedulingSchemasAndDispatchReceipt(t *testing.T) {
	a, _ := newTestAgent(t, successProvider{})
	props := func(name string) map[string]any {
		t.Helper()
		tool, ok := a.registry.Lookup(name)
		if !ok {
			t.Fatalf("missing builtin %s", name)
		}
		return tool.Definition.Function.Parameters.(map[string]any)["properties"].(map[string]any)
	}
	for name, field := range map[string]string{"worker_wait": "seconds", "task_claim": "lease_seconds"} {
		schema := props(name)[field].(map[string]any)
		if schema["maximum"] != maxBudgetSeconds || schema["type"] != "integer" {
			t.Fatalf("%s.%s: %v", name, field, schema)
		}
	}
	task := props("plan")["tasks"].(map[string]any)["items"].(map[string]any)
	policy := task["properties"].(map[string]any)["report_policy"].(map[string]any)
	if strings.Join(task["required"].([]string), ",") != "id" || strings.Join(policy["enum"].([]string), ",") != "all,final,on_request" {
		t.Fatalf("unexpected plan policy or required fields: %v %v", policy, task["required"])
	}

	id := createTestRun(t, a)
	if _, err := a.SetPlan(id, []PlanTask{{ID: "draft", Goal: "write outline"}, {ID: "review", Goal: "review outline", Dependencies: []string{"draft"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ClaimTask(id, "draft", "editor", 30); err != nil {
		t.Fatal(err)
	}
	value, err := a.builtin(context.Background(), id, ToolCall{Name: "worker_dispatch", Arguments: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := value.(FrontierDispatchResult)
	if !ok || got.State != "blocked" || len(got.Workers) != 0 || len(got.Blockers) != 1 || got.Blockers[0].TaskID != "review" || got.Blockers[0].Kind != "dependency" {
		t.Fatalf("lost frontier state: %+v", value)
	}
}

func TestBuiltinWorkerWaitSchemaIsEnforcedByAgentLoop(t *testing.T) {
	for _, tc := range []struct {
		args  string
		valid bool
	}{
		{`{}`, true},
		{`{"seconds":15}`, true},
		{`{"seconds":16}`, true},
		{`{"seconds":300}`, true},
		{`{"seconds":301}`, true},
		{fmt.Sprintf(`{"seconds":%d}`, maxBudgetSeconds), true},
		{fmt.Sprintf(`{"seconds":%d}`, maxBudgetSeconds+1), false},
	} {
		t.Run(tc.args, func(t *testing.T) {
			args := tc.args
			p := manualProvider(ToolCall{ID: "wait-limit", Name: "worker_wait", Arguments: args})
			a, _ := newTestAgent(t, p)
			snap, err := a.Run(piMigrationContext(t), createTestRun(t, a))
			if err != nil || snap.Run.Status != StatusCompleted || len(snap.Requests) != 2 || len(pendingToolCalls(&snap)) != 0 {
				t.Fatalf("wait did not return through the agent loop: status=%s requests=%d err=%v", snap.Run.Status, len(snap.Requests), err)
			}
			if len(snap.Evidence) != 1 {
				t.Fatalf("missing wait or validation result: %+v", snap.Evidence)
			}
			var result ToolResult
			if err := json.Unmarshal([]byte(snap.Evidence[0].Content), &result); err != nil {
				t.Fatal(err)
			}
			if tc.valid {
				if result.Error != "" || len(snap.Actions) != 1 || snap.Actions[0].Arguments != args || !strings.Contains(result.Stdout, `"wait_reason":"idle"`) {
					t.Fatalf("valid idle wait did not execute and return immediately: actions=%+v result=%+v", snap.Actions, result)
				}
				return
			}
			if len(snap.Actions) != 0 || result.ExitCode != -1 || !strings.Contains(result.Error, fmt.Sprintf("must be <= %d", maxBudgetSeconds)) || !strings.Contains(result.Error, args) || snap.Evidence[0].Type != "manual_observation" || snap.Evidence[0].Verification == "verified" {
				t.Fatalf("over-limit wait crossed the builtin boundary: actions=%+v result=%+v", snap.Actions, result)
			}
		})
	}
}
