package agent

import (
	"strings"
	"testing"
)

func BenchmarkWorkspaceColdStreamHistory(b *testing.B) {
	store, err := NewStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	defer store.Close()
	created, err := store.Create("cold workspace stream history", "", "")
	if err != nil {
		b.Fatal(err)
	}
	id := created.Run.ID
	if _, err = store.Update(id, func(s *Snapshot) error {
		s.Messages = []Message{{Role: "assistant", RequestID: "archived", Content: "saved assistant response"}}
		s.Responses = []ResponseRecord{{RequestID: "archived"}}
		addEvent(s, "model_request", "archived request", map[string]string{"request_id": "archived"})
		for n := 0; n < 10000; n++ {
			addEvent(s, "model_stream", "old stream", map[string]any{"request_id": "archived", "delta": StreamDelta{Kind: "text", Text: strings.Repeat("x", 512)}})
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		snapshot, err := store.Workspace(id)
		if err != nil {
			b.Fatal(err)
		}
		if len(snapshot.Events) == 0 {
			b.Fatal("metadata tail disappeared")
		}
	}
}
