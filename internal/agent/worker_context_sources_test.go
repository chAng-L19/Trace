package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWorkerContextSourcesRequestLifetime(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store := treeCapacityAgent(t, backend, MockProvider{})
			root := createTestRun(t, a)
			child, err := a.Create("source")
			if err != nil {
				t.Fatal(err)
			}
			secondChild, err := a.Create("second source")
			if err != nil {
				t.Fatal(err)
			}
			for _, runID := range []string{child.Run.ID, secondChild.Run.ID} {
				if _, err := store.Update(runID, func(s *Snapshot) error {
					s.Run.ParentRunID, s.Run.ParentTaskID = root, "source"
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			parent, err := store.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			parent.Workers = []AgentWorker{{ID: "worker", TaskID: "source", RunID: child.Run.ID}, {ID: "second", TaskID: "source", RunID: secondChild.Run.ID}}
			load := a.workerContextSources(&parent)
			source, err := load(child.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			loadSamples := func() int64 {
				for _, stage := range store.StoreDiagnostics().Stages {
					if stage.Stage == "load_verify" {
						return stage.Samples
					}
				}
				return 0
			}
			samples := loadSamples()
			if _, err := load(secondChild.Run.ID); err != nil {
				t.Fatal(err)
			}
			source, err = load(child.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got := loadSamples(); got != samples+1 {
				t.Fatalf("projection reloaded a pinned source: %d -> %d", samples, got)
			}
			samples = loadSamples()
			for i := 0; i < 20; i++ {
				again, err := load(child.Run.ID)
				if err != nil || again != source {
					t.Fatalf("projection source reloaded: %p %p %v", source, again, err)
				}
			}
			if got := loadSamples(); got != samples {
				t.Fatalf("repeated context references reloaded Store: %d -> %d", samples, got)
			}
			for _, id := range []string{"", root} {
				got, err := load(id)
				if err != nil || got != &parent {
					t.Fatalf("parent alias changed: %p %v", got, err)
				}
			}
			if _, err := store.Update(child.Run.ID, func(s *Snapshot) error {
				s.Run.ParentTaskID = "foreign-task"
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := load(secondChild.Run.ID); err != nil {
				t.Fatal(err)
			}
			if same, err := load(child.Run.ID); err != nil || same != source {
				t.Fatal("one projection mixed two source snapshots")
			}
			fresh := a.workerContextSources(&parent)
			if _, err := fresh(child.Run.ID); err == nil {
				t.Fatal("next request reused stale ancestry")
			}
			samples = loadSamples()
			if _, err := fresh(child.Run.ID); err == nil {
				t.Fatal("cached failure became success")
			}
			if got := loadSamples(); got != samples {
				t.Fatal("failed source reloaded within one projection")
			}
			if _, err := store.Update(child.Run.ID, func(s *Snapshot) error {
				s.Run.ParentTaskID = "source"
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := fresh(secondChild.Run.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := fresh(child.Run.ID); err == nil {
				t.Fatal("failed projection silently changed after repair")
			}
			if _, err := a.workerContextSources(&parent)(child.Run.ID); err != nil {
				t.Fatalf("next request did not observe repaired source: %v", err)
			}
		})
	}
}

func TestWorkerContextSourceReleasesHistoryAfterVerification(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store := treeCapacityAgent(t, backend, MockProvider{})
			id := createTestRun(t, a)
			if _, err := store.Update(id, func(s *Snapshot) error {
				s.Requests = []ModelRequest{
					{ID: "q1", Messages: []Message{{ID: "m", Content: "private history"}}, ContextManifest: &ContextManifest{Bytes: 15}, Tools: []ToolDefinition{{Type: "function"}}},
					{ID: "q2", Purpose: "evidence_review"},
				}
				for _, request := range s.Requests {
					s.Responses = append(s.Responses, ResponseRecord{RequestID: request.ID, Response: ModelResponse{ToolCalls: []ToolCall{{ID: "c", Name: "read"}}}})
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			projected, err := a.loadWorkerContextSource(id)
			if err != nil {
				t.Fatal(err)
			}
			if len(projected.Requests) != 2 || projected.Requests[0].Messages != nil || projected.Requests[0].Tools != nil || projected.Requests[0].ContextManifest != nil || len(projected.Responses[0].Response.Content) != 0 || len(projected.Responses[0].Response.ToolCalls) != 1 {
				t.Fatal("projection retained the request archive")
			}
			if !actionMatchesResponse(&projected, Action{RequestID: "q1", CallID: "c", Name: "read"}) || actionMatchesResponse(&projected, Action{RequestID: "q2", CallID: "c", Name: "read"}) {
				t.Fatal("projection changed response ownership or review exclusion")
			}
			full, err := store.Load(id)
			if err != nil || len(full.Requests) != 2 || len(full.Requests[0].Messages) != 1 || full.Requests[0].Messages[0].Content != "private history" {
				t.Fatalf("projection rewrote the source archive: %v", err)
			}
			dir := filepath.Join(store.root, "request_messages", id)
			files, err := os.ReadDir(dir)
			if err != nil || len(files) != 1 {
				t.Fatalf("source history: %d files, %v", len(files), err)
			}
			if err := os.WriteFile(filepath.Join(dir, files[0].Name()), []byte(`{}`), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := a.loadWorkerContextSource(id); err == nil {
				t.Fatal("next projection ignored changed source bytes")
			}
		})
	}
}
