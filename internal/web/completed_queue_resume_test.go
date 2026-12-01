package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"trace/internal/agent"
)

func TestResumeCompletedRunWithExistingPendingInput(t *testing.T) {
	entered := make(chan struct{}, 1)
	s, a := fixture(t, providerFunc(func(_ context.Context, r agent.ModelRequest) (agent.ModelResponse, error) {
		seen := false
		for _, m := range r.Messages {
			seen = seen || m.Role == "user" && strings.Contains(m.Content, "EXISTING QUEUED INPUT")
		}
		if !seen {
			t.Error("resume omitted existing pending input")
		}
		entered <- struct{}{}
		return agent.ModelResponse{Content: "Queued request processed."}, nil
	}))
	run, err := a.Create("Existing completed report")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.QueueMessage(run.Run.ID, "steer", "EXISTING QUEUED INPUT"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store().Update(run.Run.ID, func(s *agent.Snapshot) error { s.Run.Status = agent.StatusCompleted; return nil }); err != nil {
		t.Fatal(err)
	}
	request(t, s.Handler(), "POST", "/api/runs/"+run.Run.ID+"/resume", map[string]any{}, 200)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("resume did not consume queued input")
	}
	after, err := a.Store().Load(run.Run.ID)
	if err != nil || after.HasPendingInput() {
		t.Fatalf("queued input was not consumed: %v", err)
	}
}
