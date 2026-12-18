package web

// Opt-in U3/U4 DOM acceptance over a real Store/API, not a B9 performance test.
// Run only on the designated server with fixed headed CloakBrowser + Xvfb.
import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"trace/internal/agent"
)

func TestP0BrowserAcceptance(t *testing.T) {
	script := "p0_browser.mjs"
	if os.Getenv("TRACE_ENTRY_BROWSER") == "1" {
		script = "entry_browser.mjs"
	}
	if os.Getenv("TRACE_NOTICE_BROWSER") == "1" {
		script = "notice_browser.mjs"
	}
	runP0Browser(t, script)
}

func TestWorkspaceBrowserInteractions(t *testing.T) {
	runP0Browser(t, "p0_browser.mjs", "workspace")
}

func TestFrontendLayoutBrowserAcceptance(t *testing.T) {
	if os.Getenv("TRACE_FRONTEND_BROWSER") != "1" {
		t.Skip("server-only frontend layout acceptance with fixed headed CloakBrowser")
	}
	t.Setenv("TRACE_P0_BROWSER", "1")
	runP0Browser(t, "frontend_layout_browser.mjs")
}

func runP0Browser(t *testing.T, script string, args ...string) {
	t.Helper()
	if os.Getenv("TRACE_P0_BROWSER") != "1" {
		t.Skip("server-only: TRACE_P0_BROWSER=1, fixed headed CloakBrowser 0.6.4 and DISPLAY/Xvfb required")
	}
	interactions := len(args) != 0
	if os.Getenv("DISPLAY") == "" || os.Getenv("TRACE_CLOAKBROWSER_NODE_MODULE") == "" || os.Getenv("CLOAKBROWSER_BINARY_PATH") == "" {
		t.Fatal("explicit DISPLAY, fixed CloakBrowser module and binary are required; no download/fallback")
	}
	output := os.Getenv("TRACE_P0_REPORT_DIR")
	if output == "" {
		output = t.TempDir()
	}
	if err := os.MkdirAll(output, 0700); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if os.Getenv("TRACE_P0_SQLITE") == "1" {
		if err := agent.MigrateStoreToSQLite(root); err != nil {
			t.Fatal(err)
		}
	}
	store, err := agent.NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	a, err := agent.New(store, agent.MockProvider{}, "")
	if err != nil {
		t.Fatal(err)
	}
	app, err := New(a, Options{InitialConfig: Config{Context: agent.DefaultContextConfig()}})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	ids, requests := []string{}, map[string]string{}
	for n := 0; n < 4; n++ {
		snap, err := a.Create(fmt.Sprintf("P0 browser layout %d", n))
		if err != nil {
			t.Fatal(err)
		}
		workers := []agent.AgentWorker{}
		// Intentionally persist historical/attention rows before active workers.
		for _, state := range []string{"completed", "paused", "running", "starting", "cancelling"} {
			child, err := a.Create("P0 worker " + state)
			if err != nil {
				t.Fatal(err)
			}
			workers = append(workers, agent.AgentWorker{ID: "worker-" + state, TaskID: "task-" + state, RunID: child.Run.ID, Status: state, CleanupStatus: "completed", Visit: 1})
		}
		request := fmt.Sprintf("p0-request-%d", n)
		_, err = store.Update(snap.Run.ID, func(s *agent.Snapshot) error {
			s.Run.Status = agent.StatusRunning
			s.Messages = nil
			for i := 0; i < 120; i++ {
				role := "user"
				if i%2 == 1 {
					role = "assistant"
				}
				s.Messages = append(s.Messages, agent.Message{ID: fmt.Sprintf("p0-history-%03d", i), Role: role, Content: fmt.Sprintf("P0_HISTORY_%03d\n\n", i) + strings.Repeat("可复核历史正文。保留阅读锚点，不自动跳到最新消息。\n\n", 7)})
			}
			s.Requests = []agent.ModelRequest{{ID: request}}
			if interactions && n == 0 {
				calls := []agent.ToolCall{{ID: "fixture-pending", Name: "fixture_pending", Arguments: "{}"}, {ID: "fixture-normal", Name: "fixture_normal", Arguments: "{}"}}
				last := &s.Messages[len(s.Messages)-1]
				last.RequestID, last.ToolCalls = request, calls
				s.Actions = []agent.Action{
					{RequestID: request, CallID: calls[0].ID, Name: calls[0].Name, Arguments: "{}", Status: "started"},
					{RequestID: request, CallID: calls[1].ID, Name: calls[1].Name, Arguments: "{}", Status: "completed", Result: &agent.ToolResult{Stdout: "fixture result"}},
				}
			}
			s.Workers = workers
			s.Plan.Capacity = 5
			s.Plan.Tasks = []agent.PlanTask{
				{ID: "todo-ready", Goal: "P0 ready task", Status: "pending"},
				{ID: "todo-dependent", Goal: "P0 dependency wait", Status: "pending", Dependencies: []string{"todo-ready"}},
				{ID: "todo-capability", Goal: "P0 capability wait", Status: "blocked_capability"},
				{ID: "task-running", Goal: "P0 active task", Status: "running", WorkerID: "worker-running", ChildRunID: workers[2].RunID},
				{ID: "dispatch-pending", Goal: "P0 registration pending", Status: "running", WorkerID: "not-yet-registered"},
				{ID: "task-completed", Goal: "P0 historical task", Status: "completed"},
				{ID: "task-paused", Goal: "P0 paused task", Status: "paused"},
			}
			if script == "frontend_layout_browser.mjs" && n == 0 {
				s.Messages[118].Content = "好"
				s.Plan.Tasks[1].Goal = strings.Repeat("continuous-dependency-goal-", 14)
			}
			s.ChildReports = []agent.ChildReport{{ParentRunID: s.Run.ID, TaskID: "task-completed", WorkerID: workers[0].ID, SourceRunID: workers[0].RunID, Visit: 1, SourceHash: "p0-preview-source", RunStatus: agent.StatusCompleted, ResultStatus: "incomplete", CleanupStatus: "completed", Summary: "P0 inline child report", ReportPath: "/api/runs/" + workers[0].RunID + "/reports/p0-preview-source", SourceStatus: "available", Current: true}}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, snap.Run.ID)
		requests[snap.Run.ID] = request
	}
	if script == "research_catalog_browser.mjs" {
		_, err := store.Update(ids[0], func(s *agent.Snapshot) error {
			s.Run.Status = agent.StatusPaused
			s.Messages = nil
			s.Plan.Tasks = []agent.PlanTask{{ID: "catalog-task", Goal: "Review stored research records", Status: "pending"}}
			s.Assets = []agent.Asset{
				{ID: "host-a", Kind: "host", Value: "catalog.example", Coverage: "observed", SourceRunID: ids[0], SourceTaskID: "catalog-task", EvidenceIDs: []string{"catalog-observation"}},
				{ID: "file-b", Kind: "file", Value: "notes.txt", Coverage: "uncertain", Scope: "excluded", ParentID: "host-a", EvidenceIDs: []string{"catalog-observation"}},
				{ID: "child-a", Kind: "service", Value: "source.example", Coverage: "discovered", SourceRunID: ids[2], EvidenceIDs: []string{"catalog-observation"}},
			}
			s.Relations = []agent.AssetRelation{
				{From: "host-a", To: "file-b", Kind: "contains", EvidenceIDs: []string{"catalog-observation"}},
				{From: "file-b", To: "child-a", Kind: "depends_on"},
			}
			s.Requirements = []agent.VerificationRequirement{{ID: "catalog-check", Description: "Inspect stored reference"}}
			s.Checks = []agent.VerificationCheck{{RequirementID: "catalog-check", Status: "unknown", Reason: "No verification claim", EvidenceIDs: []string{"catalog-observation"}}}
			s.Findings = []agent.Finding{
				{ID: "finding-a", Title: "Stored observation mapping", Severity: "high", Status: "needs_evidence", SourceStatus: "unknown", Triage: "open", RootCause: "Fixture mapping", Impact: "Shared reference does not establish causality", Remediation: "Inspect the original record", ReproductionSteps: []string{"Read the stored record"}, EvidenceIDs: []string{"catalog-observation"}},
				{ID: "finding-b", Title: "External record", Severity: "info", Status: "submitted", SourceStatus: "unknown", Triage: "fixed", Impact: "Distinct source run", EvidenceIDs: []string{ids[2] + "/catalog-observation"}},
			}
			result := &agent.ToolResult{Stdout: "Stored catalog observation; no execution or verification claim."}
			body, err := json.Marshal(result)
			if err != nil {
				return err
			}
			content := string(body)
			digest := sha256.Sum256(body)
			s.Run.EventSeq++
			s.Events = append(s.Events, agent.Event{Sequence: s.Run.EventSeq, Type: "tool_result", CreatedAt: time.Now().UTC(), Data: map[string]string{"request_id": "catalog-request", "call_id": "catalog-call", "evidence_id": "catalog-observation"}})
			s.Actions = append(s.Actions, agent.Action{RequestID: "catalog-request", CallID: "catalog-call", Adapter: "builtin", Name: "read", Arguments: "{}", Status: "completed", Result: result})
			s.Evidence = []agent.Evidence{{ID: "catalog-observation", RequestID: "catalog-request", CallID: "catalog-call", Type: "tool_execution", Content: content, ContentHash: hex.EncodeToString(digest[:]), SourceEventSequence: s.Run.EventSeq}}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if script == "frontend_layout_browser.mjs" {
		// Keep the conversation fixture untouched. A separate run owns a real
		// unverified observation and chain, as in the P1 fixed-source fixture.
		id := ids[3]
		_, err := store.Update(id, func(s *agent.Snapshot) error {
			for _, record := range []struct{ id, call, content string }{
				{"ev-layout", "layout-observation", "布局验收：保留来源原文，不代表结论通过。"},
				{"ev-selection", "selection-observation", "选择验收：手选与批量选择共享真实记录身份。"},
			} {
				digest := sha256.Sum256([]byte(record.content))
				s.Run.EventSeq++
				s.Events = append(s.Events, agent.Event{Sequence: s.Run.EventSeq, Type: "tool_result", CreatedAt: time.Now().UTC(), Data: map[string]string{"call_id": record.call, "evidence_id": record.id}})
				s.Evidence = append(s.Evidence, agent.Evidence{ID: record.id, CallID: record.call, Type: "manual_observation", Content: record.content, ContentHash: hex.EncodeToString(digest[:]), SourceEventSequence: s.Run.EventSeq})
				s.Messages = append(s.Messages, agent.Message{Role: "tool", ToolCallID: record.call, Content: record.content})
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		chain, err := store.CreateEvidenceChain(id, agent.EvidenceChain{Name: "手工记录与来源核对", Summary: "保留原始会话和事件序号，未被报告引用。", Steps: []agent.EvidenceChainStep{{RunID: id, EvidenceID: "ev-layout"}}})
		if err != nil {
			t.Fatal(err)
		}
		if chain.Verification != "unverified" {
			t.Fatalf("expected intact manual source, got %s", chain.Verification)
		}
	}
	if os.Getenv("TRACE_ENTRY_BROWSER") == "1" {
		for _, id := range ids {
			if _, err := store.Update(id, func(s *agent.Snapshot) error {
				for i := range s.Messages {
					if s.Messages[i].Role == "assistant" {
						s.Messages[i].RequestID = requests[id]
					}
				}
				archived := make([]agent.ModelRequest, 0, 301)
				for i := 0; i < 300; i++ {
					requestID := fmt.Sprintf("entry-archive-%03d", i)
					manifest := &agent.ContextManifest{Boundary: "entry_fixture", Hash: strings.Repeat("a", 64)}
					for j := 0; j < 32; j++ {
						manifest.Parts = append(manifest.Parts, agent.ContextManifestPart{Kind: "message", Index: j, ID: strings.Repeat("identity-", 12), Hash: strings.Repeat("b", 64), Bytes: 400})
					}
					archived = append(archived, agent.ModelRequest{ID: requestID, ContextManifest: manifest, Messages: []agent.Message{{ID: "archived-input", Role: "user", Content: strings.Repeat("archived input ", 600)}}})
					s.Responses = append(s.Responses, agent.ResponseRecord{RequestID: requestID, Response: agent.ModelResponse{Content: "archived response"}})
				}
				s.Requests = append(archived, s.Requests...)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			events := make([]agent.Event, 50000)
			for i := range events {
				events[i] = agent.Event{Type: "model_stream", Data: map[string]any{"request_id": "entry-archive-000", "delta": agent.StreamDelta{Kind: "text", Text: strings.Repeat("x", 700)}}}
			}
			if err := store.AppendEvents(id, events); err != nil {
				t.Fatal(err)
			}
		}
	}
	var mu sync.Mutex
	traffic := []map[string]any{}
	mux := http.NewServeMux()
	mux.Handle("/", app.Handler())
	if interactions {
		mux.HandleFunc("POST /_p0/workspace/{change}", func(w http.ResponseWriter, r *http.Request) {
			id := ids[0]
			change := r.PathValue("change")
			if change != "uncertain" && change != "remove-dependency" {
				http.NotFound(w, r)
				return
			}
			event := agent.Event{Type: "plan_updated", Summary: "fixture dependency removed"}
			_, err := store.Update(id, func(s *agent.Snapshot) error {
				if change == "uncertain" {
					s.Actions[0].Status = "uncertain"
					event = agent.Event{Type: "action_uncertain", Summary: "fixture call needs review", Data: map[string]string{"call_id": s.Actions[0].CallID, "request_id": s.Actions[0].RequestID}}
				} else {
					s.Plan.Tasks[1].Dependencies = nil
				}
				return nil
			})
			if err == nil {
				err = store.AppendEvents(id, []agent.Event{event})
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
	}
	mux.HandleFunc("POST /_p0/report", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		if _, ok := requests[id]; !ok {
			http.Error(w, "unknown fixture", 400)
			return
		}
		_, err := store.Update(id, func(s *agent.Snapshot) error {
			taskID, source, summary := "task-second-report", "p0-preview-new-source", "P0 second inline report"
			if len(s.ChildReports) == 2 {
				taskID, source, summary = "task-third-report", "p0-preview-third-source", "P0 third inline report"
			}
			s.Plan.Tasks = append(s.Plan.Tasks, agent.PlanTask{ID: taskID, Goal: summary, Status: "completed"})
			report := s.ChildReports[0]
			report.TaskID = taskID
			report.Visit = uint64(len(s.ChildReports) + 1)
			report.SourceHash = source
			report.Summary = summary
			s.ChildReports = append(s.ChildReports, report)
			return nil
		})
		if err == nil {
			err = store.AppendEvents(id, []agent.Event{{Type: "worker_finished", Summary: "fixture child settled"}})
		}
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /_p0/traffic", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(traffic)
	})
	mux.HandleFunc("POST /_p0/stream", func(w http.ResponseWriter, r *http.Request) {
		id, batch := r.URL.Query().Get("id"), r.URL.Query().Get("batch")
		request, ok := requests[id]
		if !ok || batch == "" || len(batch) > 80 {
			http.Error(w, "invalid fixture stream", 400)
			return
		}
		for i := 0; i < 8; i++ {
			text := fmt.Sprintf("P0FRAME_%s_%d\n\n", batch, i)
			if err := store.AppendEvents(id, []agent.Event{{Type: "model_stream", Data: map[string]any{"request_id": request, "delta": agent.StreamDelta{Kind: "text", Text: text}}}}); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(90 * time.Millisecond):
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"frames": 8, "committed": true})
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/runs/") {
			mu.Lock()
			traffic = append(traffic, map[string]any{"index": len(traffic), "path": r.URL.Path, "query": r.URL.RawQuery, "at": time.Now().UnixMilli()})
			mu.Unlock()
		}
		mux.ServeHTTP(w, r)
	}))
	defer func() { server.CloseClientConnections(); server.Close() }()
	fixture, err := json.Marshal(map[string]any{"base": server.URL, "ids": ids, "output": output, "sqlite": os.Getenv("TRACE_P0_SQLITE") == "1"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	node := testNodeBinary()
	command := exec.CommandContext(ctx, node, append([]string{script}, args...)...)
	command.Env = append(os.Environ(), "TRACE_P0_FIXTURE="+string(fixture))
	raw, runErr := command.CombinedOutput()
	t.Logf("P0_BROWSER %s", raw)
	mu.Lock()
	recorded, marshalErr := json.MarshalIndent(traffic, "", "  ")
	mu.Unlock()
	if marshalErr != nil {
		t.Error(marshalErr)
	} else if err := os.WriteFile(filepath.Join(output, "p0-http-traffic.json"), recorded, 0600); err != nil {
		t.Error(err)
	}
	if runErr != nil {
		t.Fatal(runErr)
	}
}
