package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"trace/internal/localtool"
	"trace/internal/mcp"
)

func TestRunResponsibilityRegisteredEntrypointsCheckAdapterAndArguments(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store := responsibilityAgent(t, backend, MockProvider{})
			server, calls, started := integrationServer(t, "success")
			addIntegrationMCP(t, a, mcp.Config{Name: "fixture", URL: server.URL})
			marker := filepath.Join(t.TempDir(), "local-started")
			manifest := localManifest(t, "echo")
			manifest.Name = "browser-fixture"
			manifest.Env["TRACE_AGENT_LOCAL_MARKER"] = marker
			if err := a.AddLocalTools([]localtool.Manifest{manifest}); err != nil {
				t.Fatal(err)
			}
			remoteID := mcp.ToolID("fixture", "echo")
			fixtureCommand := append([]string{manifest.Command}, manifest.Args...)
			for _, test := range []struct {
				name, tool, argumentError string
				run                       func(string, ToolCall) (Snapshot, error)
			}{
				{"manual-exec", "plan", "", func(id string, c ToolCall) (Snapshot, error) {
					return a.ExecuteTool(context.Background(), id, c.ID, fixtureCommand)
				}},
				{"process", "plan", "", func(id string, c ToolCall) (Snapshot, error) {
					return a.executeProcess(context.Background(), id, c.ID, fixtureCommand, "")
				}},
				{"builtin", remoteID, "", func(id string, c ToolCall) (Snapshot, error) { return a.executeBuiltin(context.Background(), id, c) }},
				{"registered-local", manifest.StableID(), "local tool arguments", func(id string, c ToolCall) (Snapshot, error) {
					return a.ExecuteRegistered(context.Background(), id, c.ID, c.Name)
				}},
				{"registered-local-locked", manifest.StableID(), "local tool arguments", func(id string, c ToolCall) (Snapshot, error) {
					return a.executeRegisteredLocked(context.Background(), id, c.ID, c.Name)
				}},
				{"local", "plan", "", func(id string, c ToolCall) (Snapshot, error) {
					return a.executeLocal(context.Background(), id, c, &manifest, fixtureCommand)
				}},
				{"registered-mcp", remoteID, "MCP tool arguments", func(id string, c ToolCall) (Snapshot, error) {
					return a.ExecuteRegistered(context.Background(), id, c.ID, c.Name)
				}},
				{"mcp", remoteID, "MCP tool arguments", func(id string, c ToolCall) (Snapshot, error) {
					return a.ExecuteMCP(context.Background(), id, c.ID, c.Name)
				}},
				{"mcp-locked", remoteID, "MCP tool arguments", func(id string, c ToolCall) (Snapshot, error) {
					return a.executeRegisteredLocked(context.Background(), id, c.ID, c.Name)
				}},
				{"mcp-action", "plan", "", func(id string, c ToolCall) (Snapshot, error) { return a.executeMCP(context.Background(), id, c) }},
				{"unavailable", "future-adapter", "", func(id string, c ToolCall) (Snapshot, error) { return a.recordUnavailableTool(id, c.ID, c.Name) }},
			} {
				t.Run(test.name, func(t *testing.T) {
					root, err := a.Create("check a registered fixture")
					if err != nil {
						t.Fatal(err)
					}
					call := ToolCall{ID: "blocked", Name: test.tool, Arguments: `{}`}
					if test.argumentError != "" {
						call.Arguments = "not-json"
					}
					before := responsibilityPending(t, a, root.Run.ID, call)
					s, err := test.run(root.Run.ID, call)
					if test.name == "manual-exec" {
						if err == nil || !strings.Contains(err.Error(), "--exec requires an admitted exec registration") || !strings.Contains(err.Error(), call.Name) {
							t.Fatalf("expected an exec registration error for %q, got %v", call.Name, err)
						}
						if s.Run.Status != StatusWaitingTool || pendingToolCalls(&s)[call.ID] != call {
							t.Fatal("manual exec rejection did not return the original pending call")
						}
						saved, err := store.Load(root.Run.ID)
						if err != nil {
							t.Fatal(err)
						}
						if saved.Run.Status != StatusWaitingTool || pendingToolCalls(&saved)[call.ID] != call || len(saved.Messages) != len(before.Messages) || len(saved.Actions) != 0 || len(saved.Evidence) != 0 {
							t.Fatal("manual exec rejection consumed the call or persisted side effects")
						}
					} else if test.name == "unavailable" {
						responsibilityNotExecuted(t, s, err)
					} else if test.argumentError == "" {
						responsibilityDenied(t, s, err)
					} else {
						if err == nil || !strings.Contains(err.Error(), test.argumentError+" must be a JSON object") {
							t.Fatalf("wrong validation error: %v", err)
						}
						saved, err := store.Load(root.Run.ID)
						if err != nil || len(saved.Actions) != 0 || len(saved.Evidence) != 0 || pendingToolCalls(&saved)[call.ID] != call {
							t.Fatalf("bad arguments consumed the call or created an action: %v", err)
						}
					}
					if calls.Load() != 0 {
						t.Fatal("coordinator reached MCP server")
					}
					if _, err := os.Stat(marker); !os.IsNotExist(err) {
						t.Fatal("coordinator launched local adapter")
					}
				})
			}
			for _, role := range []string{"coordinator", "worker"} {
				p := &scriptedProvider{responses: []ModelResponse{
					{ToolCalls: []ToolCall{{ID: "echo", Name: remoteID, Arguments: `{}`}}},
				}}
				a.provider = p
				run, err := a.CreateConfigured("check loopback echo", RunConfiguration{role: role, Budget: &Budget{MaxModelRequests: 1}})
				if err != nil {
					t.Fatal(err)
				}
				before := calls.Load()
				s, err := a.Run(piMigrationContext(t), run.Run.ID)
				if err != nil || len(p.requests) != 1 || !responsibilityHasTool(p.requests[0], remoteID) || calls.Load() != before+1 || len(s.Actions) != 1 {
					t.Fatalf("%s echo: requests=%d upstream calls=%d actions=%d err=%v", role, len(p.requests), calls.Load()-before, len(s.Actions), err)
				}
				select {
				case <-started:
				default:
					t.Fatal("missing loopback invocation")
				}
				action := s.Actions[0]
				if action.Adapter != "mcp" || action.Name != remoteID || action.CallID != "echo" || action.Result == nil || action.Result.ExitCode != 0 || !actionMatchesResponse(&s, action) {
					t.Fatalf("%s echo lost its registered source: %+v", role, action)
				}
			}
		})
	}
}

func TestRunResponsibilitySourceSearchSelectionAndPageLimit(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); fmt.Fprint(w, "{}") }))
	defer server.Close()
	for _, backend := range []string{"json", "sqlite"} {
		for _, selected := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/selected=%t", backend, selected), func(t *testing.T) {
				call := ToolCall{ID: "search", Name: "source_search", Arguments: `{"source":"fofa","query":"fixture","page":2}`}
				p := &scriptedProvider{responses: []ModelResponse{{ToolCalls: []ToolCall{call}}}}
				a, _ := responsibilityAgent(t, backend, p)
				if err := a.ConfigureSearchSources(map[string]SearchSourceConfig{"fofa": {Enabled: true, APIKey: "loopback-test-key", BaseURL: server.URL, MaxPages: 1}}); err != nil {
					t.Fatal(err)
				}
				cfg := RunConfiguration{Budget: &Budget{MaxModelRequests: 1}}
				if selected {
					cfg.ToolSchema = ToolSchemaConfig{Mode: "narrow", IDs: []string{call.Name}}
				}
				root, err := a.CreateConfigured("inspect local search limits", cfg)
				if err != nil {
					t.Fatal(err)
				}
				s, err := a.Run(piMigrationContext(t), root.Run.ID)
				if err != nil || len(p.requests) != 1 || responsibilityHasTool(p.requests[0], call.Name) != selected || calls.Load() != 0 || len(s.SearchUsage) != 0 {
					t.Fatalf("selection=%t requests=%d upstream=%d usage=%+v err=%v", selected, len(p.requests), calls.Load(), s.SearchUsage, err)
				}
				if !selected {
					if len(s.Actions) != 0 || len(s.Evidence) != 1 || s.Evidence[0].CallID != call.ID || s.Evidence[0].Type != "runtime_observation" || verifyEvidence(&s, &s.Evidence[0]) != "unverified" {
						t.Fatal("unselected source_search created an action or claimed verified evidence")
					}
					return
				}
				if len(s.Actions) != 1 || s.Actions[0].Result == nil || s.Actions[0].CallID != call.ID || s.Actions[0].Result.ExitCode == 0 {
					t.Fatal("selected source_search did not return its own page-limit receipt")
				}
				var result SourceSearchResult
				if err := json.Unmarshal([]byte(s.Actions[0].Result.Stdout), &result); err != nil || result.Status != "page_limit" || !result.LimitReached || result.Raw != nil {
					t.Fatalf("wrong page-limit receipt: %+v err=%v", result, err)
				}
			})
		}
	}
}

func TestRunResponsibilityPauseReopenResumePreservesRoleAndPrompt(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "resume-note")
			const initial = "original bytes"
			if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
				t.Fatal(err)
			}
			args := string(mustResponsibilityJSON(t, FileRequest{Path: path, Content: "stale write", ExpectedHash: promptHash(initial)}))
			call := ToolCall{ID: "resume-write", Name: "write", Arguments: args}
			a, store := responsibilityAgent(t, backend, &scriptedProvider{responses: []ModelResponse{{ToolCalls: []ToolCall{call}}}})
			root, err := a.Create("apply a conditional edit to the local note")
			if err != nil {
				t.Fatal(err)
			}
			root, err = a.SelectTools(root.Run.ID, []string{call.Name}, false)
			if err != nil {
				t.Fatal(err)
			}
			ctx := piMigrationContext(t)
			// Archive a real provider response at the pre-dispatch boundary;
			// running again must not authorize a stale write after a file change.
			retries := 0
			request, err := a.preparePiConversation(ctx, root.Run.ID, &retries)
			if err != nil {
				t.Fatal(err)
			}
			response, callErr := a.complete(ctx, root.Run.ID, request)
			waiting, _, err := a.settlePiResponse(ctx, root.Run.ID, request, response, callErr, &retries)
			if err != nil || waiting.Run.Status != StatusWaitingTool || len(waiting.Responses) != 1 || len(pendingToolCalls(&waiting)) != 1 {
				t.Fatalf("provider did not leave a durable pending call: run=%+v err=%v", waiting.Run, err)
			}
			paused, err := a.Pause(root.Run.ID)
			if err != nil || paused.Run.Status != StatusPaused {
				t.Fatalf("pending call did not pause: %+v %v", paused.Run, err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := NewStore(store.root)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			saved, err := reopened.Load(root.Run.ID)
			if err != nil || saved.Run.Status != StatusPaused || saved.Run.ToolSelection == nil || !hasString(saved.Run.ToolSelection.IDs, call.Name) || len(saved.Responses) != 1 || saved.Responses[0].RequestID != request.ID || pendingToolCalls(&saved)[call.ID].Arguments != args {
				t.Fatalf("reopen lost the paused provider boundary: %+v %v", saved.Run, err)
			}
			const updated = "updated while paused"
			if err := os.WriteFile(path, []byte(updated), 0600); err != nil {
				t.Fatal(err)
			}
			provider := &scriptedProvider{responses: []ModelResponse{{Content: "The saved edit was stale; the updated note was preserved."}}}
			restarted, err := New(reopened, provider, "")
			if err != nil {
				t.Fatal(err)
			}
			restarted.prompt, restarted.promptID = "deployment prompt changed", promptHash("deployment prompt changed")
			// Operator resume restores an outstanding paused call for explicit
			// resolution. It deliberately does not execute or request a model turn.
			s, err := restarted.Run(ctx, root.Run.ID)
			if err != nil || s.Run.Status != StatusWaitingTool || len(s.Requests) != 1 || len(s.Responses) != 1 || len(provider.requests) != 0 || len(s.Actions) != 0 || len(s.Evidence) != 0 || len(pendingToolCalls(&s)) != 1 {
				t.Fatalf("resume crossed the pending boundary: %+v %v", s.Run, err)
			}
			s, err = restarted.ExecuteRegistered(ctx, root.Run.ID, call.ID, call.Name)
			if err != nil || s.Run.Status != StatusCompleted || s.Run.Responsibility != ResponsibilityCoordinator || s.Prompt != root.Prompt || s.Run.PromptHash != root.Run.PromptHash || len(s.Requests) != 2 || len(s.Responses) != 2 || len(provider.requests) != 1 {
				t.Fatalf("explicit resolution changed identity/role/prompt or failed to continue: %+v %v", s.Run, err)
			}
			if len(s.Actions) != 1 || s.Actions[0].RequestID != request.ID || s.Actions[0].CallID != call.ID || s.Actions[0].Arguments != args || !actionMatchesResponse(&s, s.Actions[0]) {
				t.Fatal("resolution lost the archived call or created a duplicate action")
			}
			result := s.Actions[0].Result
			if result == nil || result.ExitCode == 0 || !strings.Contains(result.Error, "expected hash mismatch") {
				t.Fatalf("expected the file precondition to reject the edit: %+v", result)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != updated {
				t.Fatalf("resolution changed the newer file: %q %v", data, err)
			}
			for _, req := range s.Requests {
				if !responsibilityHasTool(req, call.Name) || req.PromptHash != root.Run.PromptHash || len(req.Messages) == 0 || !strings.HasPrefix(req.Messages[0].Content, root.Prompt) {
					t.Fatal("paused or resumed request lost its schema or saved prompt")
				}
			}
		})
	}
}

func TestRunResponsibilityLegacyMissingFieldKeepsExecutionAndPrompt(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "legacy.txt")
			if err := os.WriteFile(path, []byte("legacy-observation"), 0600); err != nil {
				t.Fatal(err)
			}
			args := string(mustResponsibilityJSON(t, map[string]string{"path": path}))
			a, store := responsibilityAgent(t, backend, manualProvider(ToolCall{ID: "legacy-read", Name: "read", Arguments: args}))
			const savedPrompt = "Historical prompt: execute simple work directly."
			legacy, err := store.Create("read the legacy fixture", savedPrompt, promptHash(savedPrompt))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(mustResponsibilityJSON(t, legacy.Run)), "responsibility") {
				t.Fatal("fixture unexpectedly has a role field")
			}
			req, err := a.preparePiRequest(context.Background(), legacy.Run.ID)
			if err != nil || !responsibilityHasTool(req, "read") {
				t.Fatalf("legacy schema lost read: %v", err)
			}
			if req.PromptHash != legacy.Run.PromptHash || len(req.Messages) == 0 || !strings.HasPrefix(req.Messages[0].Content, savedPrompt) || strings.Contains(requestRuntimeObservations(legacy.Run.ID, req), "Planner observations (data):") {
				t.Fatal("legacy request lost its saved prompt or acquired a coordinator planner section")
			}
			s, err := a.Run(piMigrationContext(t), legacy.Run.ID)
			if err != nil || s.Run.Status != StatusCompleted || len(s.Actions) != 1 || s.Actions[0].Result == nil || !strings.Contains(s.Actions[0].Result.Stdout, "legacy-observation") {
				t.Fatalf("legacy execution regressed: %+v %v", s.Run, err)
			}
			if s.Run.Responsibility != "" || s.Prompt != savedPrompt || s.Run.PromptHash != legacy.Run.PromptHash {
				t.Fatal("legacy load/resume backfilled role or prompt")
			}
		})
	}
}

func TestRunResponsibilityBranchesKeepCoordinatorAdmission(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, role := range []RunResponsibility{"", ResponsibilityCoordinator, ResponsibilityWorker} {
			t.Run(backend+"/"+string(role), func(t *testing.T) {
				a, store := responsibilityAgent(t, backend, MockProvider{})
				var source Snapshot
				var err error
				if role == "" {
					const historical = "Historical branch fixture."
					source, err = store.Create("branch fixture", historical, promptHash(historical))
				} else {
					source, err = a.CreateConfigured("branch fixture", RunConfiguration{role: string(role)})
				}
				if err != nil {
					t.Fatal(err)
				}
				source, err = store.Update(source.Run.ID, func(s *Snapshot) error {
					s.Messages = append(s.Messages, Message{Role: "user", Content: "branch boundary"})
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				branch, err := a.Branch(source.Run.ID, source.Messages[len(source.Messages)-1].ID)
				if err != nil {
					t.Fatal(err)
				}
				want := ResponsibilityCoordinator
				if role == "" {
					want = ""
				}
				req, err := a.preparePiRequest(context.Background(), branch.Run.ID)
				if err != nil || source.Run.Responsibility != role || branch.Run.Responsibility != want || branch.Prompt != source.Prompt || branch.Run.PromptHash != source.Run.PromptHash || req.PromptHash != source.Run.PromptHash || len(req.Messages) == 0 || !strings.HasPrefix(req.Messages[0].Content, source.Prompt) {
					t.Fatalf("branch lost source prompt or role: %+v %v", branch.Run, err)
				}
				if !responsibilityHasTool(req, "exec") || !responsibilityHasTool(req, "read") || responsibilityHasTool(req, "asset_relate") {
					t.Fatal("branch request lost core schemas or exposed a deferred builtin")
				}
				if want == ResponsibilityCoordinator {
					for _, id := range []string{"write", "edit", "read_skill"} {
						if responsibilityHasTool(req, id) {
							t.Fatalf("coordinator branch exposed unselected %s", id)
						}
					}
				}
			})
		}
	}
}

// A scripted provider still traverses the actual pi loop. Ordinary text keeps
// the existing completion policy; role admission does not add a Judge gate.
func TestRunResponsibilityPlainTextDoesNotRequireWorker(t *testing.T) {
	a, _ := responsibilityAgent(t, "json", &scriptedProvider{responses: []ModelResponse{{Content: "Hello."}}})
	root, err := a.Create("hello")
	if err != nil {
		t.Fatal(err)
	}
	s, err := a.Run(piMigrationContext(t), root.Run.ID)
	if err != nil || s.Run.Status != StatusCompleted || len(s.Requests) != 1 || len(s.Workers) != 0 || len(s.Actions) != 0 {
		t.Fatalf("plain text acquired an orchestration completion loop: %+v %v", s.Run, err)
	}
}
