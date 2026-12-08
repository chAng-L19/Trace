package agent

import (
	"context"
	"strings"
	"testing"
)

func TestSemanticAfterTokensPersistsAcrossStoreReopen(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			store, _ := u7Store(t, backend)
			p := &modelRetryProvider{responses: []ModelResponse{{Content: "Compact historical observations and pending work.", StopReason: "stop"}, {Content: "first visible continuation", StopReason: "stop"}, {Content: "second visible continuation", StopReason: "stop"}}}
			a, err := New(store, p, "")
			if err != nil {
				t.Fatal(err)
			}
			id, _ := longHistory(t, a, store)
			// Make the pressure unambiguous while the summary view is small;
			// the later request must grow without immediately needing a new cut.
			_, err = store.Update(id, func(s *Snapshot) error {
				for i := range s.Messages {
					m := &s.Messages[i]
					if m.Role == "assistant" {
						m.Thinking = strings.Repeat("reasoning ", 500)
					}
					if m.Role == "tool" {
						m.Content = "short verified observation"
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			summary, err := a.preparePiRequest(ctx, id)
			if err != nil || summary.Purpose != "context_summary" {
				t.Fatalf("summary admission: purpose=%s err=%v", summary.Purpose, err)
			}
			answer, callErr := a.complete(ctx, id, summary)
			retries := 0
			s, _, err := a.settlePiResponse(ctx, id, summary, answer, callErr, &retries)
			if err != nil || len(s.Compactions) != 1 || s.Compactions[0].Status != "completed" {
				t.Fatalf("summary settlement: %v", err)
			}
			first, err := a.preparePiRequest(ctx, id)
			if err != nil || first.Purpose != "" || first.CompactionID != summary.CompactionID {
				t.Fatalf("first projected request: %v", err)
			}
			answer, callErr = a.complete(ctx, id, first)
			s, _, err = a.settlePiResponse(ctx, id, first, answer, callErr, &retries)
			if err != nil || s.Compactions[0].AfterTokens <= 0 {
				t.Fatalf("first estimate not settled: %v", err)
			}
			estimate := s.Compactions[0].AfterTokens
			source := s.Compactions[0].SourceHash
			if estimate != first.ContextTokens {
				t.Fatalf("first estimate=%d request=%d", estimate, first.ContextTokens)
			}
			if err = store.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := NewStore(store.root)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			s, err = reopened.Load(id)
			if err != nil || s.Compactions[0].AfterTokens != estimate {
				t.Fatalf("first estimate was not durable: %v", err)
			}
			_, err = reopened.Update(id, func(s *Snapshot) error {
				s.Messages = append(s.Messages, Message{Role: "user", Content: "new observation: " + strings.Repeat("v", 1000)})
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			restarted, err := New(reopened, p, "")
			if err != nil {
				t.Fatal(err)
			}
			restarted.registry = a.registry
			second, err := restarted.preparePiRequest(ctx, id)
			if err != nil || second.Purpose != "" || second.CompactionID != summary.CompactionID || second.ContextTokens <= first.ContextTokens {
				t.Fatalf("later projection: tokens=%d first=%d err=%v", second.ContextTokens, first.ContextTokens, err)
			}
			answer, callErr = restarted.complete(ctx, id, second)
			s, _, err = restarted.settlePiResponse(ctx, id, second, answer, callErr, &retries)
			if err != nil || s.Compactions[0].AfterTokens != estimate {
				t.Fatalf("later request changed historical estimate: %v", err)
			}
			if err = reopened.Close(); err != nil {
				t.Fatal(err)
			}
			again, err := NewStore(store.root)
			if err != nil {
				t.Fatal(err)
			}
			defer again.Close()
			s, err = again.Load(id)
			if err != nil || len(s.Compactions) != 1 || s.Compactions[0].ID != summary.CompactionID || s.Compactions[0].AfterTokens != estimate || s.Compactions[0].SourceHash != source || s.Requests[len(s.Requests)-1].ContextTokens != second.ContextTokens {
				t.Fatalf("reopen lost stable estimate/current request: %v", err)
			}
		})
	}
}
