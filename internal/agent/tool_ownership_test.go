package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestExecutionOwnershipIsIndependentOfRole(t *testing.T) {
	a, _ := newTestAgent(t, MockProvider{})
	if !a.registry.permitsRunTool(Run{Responsibility: ResponsibilityWorker}, "exec", "exec") || !a.registry.requiresExecutionOwnership("exec", "exec") {
		t.Fatal("role permission waived the execution fence")
	}
	for _, tc := range []struct {
		name, adapter string
		want          bool
	}{
		{"verification_status", "builtin", false},
		{"verification_status", "mcp", true},
		{"new_builtin", "builtin", true},
		{"task_claim", "builtin", true},
		{"exec", "exec", true},
	} {
		if got := a.registry.requiresExecutionOwnership(tc.name, tc.adapter); got != tc.want {
			t.Errorf("%s/%s ownership=%t, want %t", tc.name, tc.adapter, got, tc.want)
		}
	}
	a.registry.tools["verification_status"] = RegisteredTool{Adapter: "mcp"}
	if !a.registry.requiresExecutionOwnership("verification_status", "builtin") {
		t.Fatal("adapter mismatch bypassed ownership")
	}
	delete(a.registry.tools, "verification_status")
	if !a.registry.requiresExecutionOwnership("verification_status", "builtin") {
		t.Fatal("unregistered name bypassed ownership")
	}
}

func TestCoordinatorHostReadRunsWithoutDispatch(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, _ := responsibilityAgent(t, backend, MockProvider{})
			path := filepath.Join(t.TempDir(), "preflight.txt")
			if err := os.WriteFile(path, []byte("fixture-host-ready"), 0600); err != nil {
				t.Fatal(err)
			}
			root, err := a.Create("inspect local preflight input")
			if err != nil {
				t.Fatal(err)
			}
			args, _ := json.Marshal(map[string]any{"path": path, "limit": 128})
			call := ToolCall{ID: "local-preflight", Name: "read", Arguments: string(args)}
			if !a.registry.permitsRunCall(root.Run, call, "builtin") || !a.registry.requiresExecutionOwnership(call.Name, "builtin") {
				t.Fatal("registered read lost its execution fence")
			}
			for _, adapter := range []string{"local", "mcp", "exec"} {
				if a.registry.permitsRunCall(root.Run, call, adapter) {
					t.Fatalf("wrong adapter admitted: %s", adapter)
				}
			}
			responsibilityPending(t, a, root.Run.ID, call)
			s, err := a.executePendingTool(context.Background(), root.Run.ID, call)
			if err != nil || len(s.Workers) != 0 || len(s.Plan.Tasks) != 0 || len(s.Actions) != 1 || s.Actions[0].Arguments != call.Arguments || s.Actions[0].Result == nil || !strings.Contains(s.Actions[0].Result.Stdout, "fixture-host-ready") {
				t.Fatalf("direct read lost receipt: %+v err=%v", s.Actions, err)
			}
		})
	}
}

func TestCoordinatorNetworkPreflightReturnsActualHealth(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("server Linux execution fixture")
	}
	for _, backend := range []string{"json", "sqlite"} {
		for _, status := range []int{200, 503} {
			t.Run(backend+"/"+strconv.Itoa(status), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
				defer server.Close()
				script := "import urllib.request,urllib.error,sys\ntry:\n r=urllib.request.urlopen(" + strconv.Quote(server.URL) + ",timeout=3); print(r.status);sys.exit(0)\nexcept urllib.error.HTTPError as e:\n print(e.code);sys.exit(1)"
				command := "python3 -c '" + script + "'"
				provider := &scriptedProvider{responses: []ModelResponse{{ToolCalls: []ToolCall{{ID: "health", Name: "exec", Arguments: string(mustResponsibilityJSON(t, map[string]any{"command": command, "timeout_seconds": 5}))}}}, {Content: "Preflight observation retained."}}}
				a, _ := responsibilityAgent(t, backend, provider)
				run, err := a.CreateConfigured("Check the fixture network health", RunConfiguration{ReportPolicy: "on_request"})
				if err != nil {
					t.Fatal(err)
				}
				result, err := a.Run(context.Background(), run.Run.ID)
				if err != nil || len(result.Actions) != 1 || len(result.Workers) != 0 || len(result.Plan.Tasks) != 0 || result.Actions[0].Result == nil {
					t.Fatalf("preflight was delegated or has no receipt: %+v %v", result.Actions, err)
				}
				action := result.Actions[0]
				want := 0
				if status != 200 {
					want = 1
				}
				if action.Status != "completed" || action.Result.OutcomeUncertain || action.Result.ExitCode != want || strings.TrimSpace(action.Result.Stdout) != strconv.Itoa(status) {
					t.Fatalf("health was inferred instead of observed: %+v result=%+v", action, action.Result)
				}
				if !responsibilityHasTool(provider.requests[0], "exec") {
					t.Fatal("coordinator request did not expose exec")
				}
			})
		}
	}
}

func TestCoordinatorPreflightKeepsIndependentWorkerOwnership(t *testing.T) {
	for _, state := range []string{"running", "uncertain"} {
		t.Run(state, func(t *testing.T) {
			a, store := responsibilityAgent(t, "json", MockProvider{})
			run, err := a.Create("Check preflight without taking an owner")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Update(run.Run.ID, func(s *Snapshot) error {
				s.Plan.Tasks = []PlanTask{{ID: "owned", Goal: "retained work", Status: state, WorkerID: "worker", ChildRunID: "child"}}
				if state == "running" {
					s.Workers = []AgentWorker{{ID: "worker", TaskID: "owned", RunID: "child", Status: "running", CleanupStatus: "pending", Visit: 1}}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			call := ToolCall{ID: "preflight", Name: "exec", Arguments: "{}"}
			responsibilityPending(t, a, run.Run.ID, call)
			ran := false
			s, err := a.executeAction(context.Background(), run.Run.ID, call.ID, "exec", nil, func() ToolResult { ran = true; return ToolResult{Stdout: "local health"} })
			if err != nil || !ran || len(s.Actions) != 1 || s.Actions[0].Result.OutcomeUncertain {
				t.Fatalf("independent preflight blocked: ran=%t actions=%+v err=%v", ran, s.Actions, err)
			}
			if s.Plan.Tasks[0].Status != state || s.Plan.Tasks[0].WorkerID != "worker" || s.Plan.Tasks[0].ChildRunID != "child" || state == "running" && s.Workers[0].Status != "running" {
				t.Fatal("preflight changed the retained Worker ownership")
			}
		})
	}
}
