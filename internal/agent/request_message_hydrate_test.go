package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unsafe"
)

func TestRequestMessageHydrationSharesStringsNotMutableRecords(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	message := Message{ID: "shared", Content: strings.Repeat("history 中文\n", 1024), Thinking: "reasoning",
		ToolCalls:   []ToolCall{{ID: "call", Name: "exec", Arguments: `{"command":"true"}`}},
		Attachments: []InputAttachment{{ID: "attachment", Name: "source.txt", Hash: "hash"}}}
	original := Snapshot{Run: Run{ID: "hydrate-fixture"}, Requests: []ModelRequest{
		{ID: "first", Messages: []Message{message}},
		{ID: "second", Messages: []Message{{ID: "other", Content: "different"}, message, message}},
	}}
	stored, err := store.externalizeRequestMessages(original)
	if err != nil {
		t.Fatal(err)
	}
	refs := append([]string(nil), stored.Requests[1].MessageRefs...)
	if err = store.hydrateRequestMessages(&stored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored, original) {
		t.Fatal("hydration changed message values or reference order")
	}
	first, second, third := &stored.Requests[0].Messages[0], &stored.Requests[1].Messages[1], &stored.Requests[1].Messages[2]
	if unsafe.StringData(first.Content) != unsafe.StringData(second.Content) || unsafe.StringData(second.Content) != unsafe.StringData(third.Content) {
		t.Fatal("identical request references still decode separate string storage")
	}
	first.Content, first.ToolCalls[0].Arguments, first.Attachments[0].Name = "changed", "changed", "changed"
	if !reflect.DeepEqual(*second, message) || !reflect.DeepEqual(*third, message) {
		t.Fatal("shared request identity aliases mutable message records")
	}
	later := Snapshot{Run: original.Run, Requests: []ModelRequest{{ID: "later", MessageRefs: refs}}}
	if err = store.hydrateRequestMessages(&later); err != nil {
		t.Fatal(err)
	}
	if unsafe.StringData(second.Content) == unsafe.StringData(later.Requests[0].Messages[1].Content) {
		t.Fatal("decoded message cache escaped one hydration")
	}
	path := filepath.Join(store.root, "request_messages", original.Run.ID, refs[1])
	if err = os.WriteFile(path, []byte(`{"content":"corrupt"}`), 0600); err != nil {
		t.Fatal(err)
	}
	corrupt := Snapshot{Run: original.Run, Requests: []ModelRequest{{ID: "corrupt", MessageRefs: refs}}}
	if err = store.hydrateRequestMessages(&corrupt); err == nil {
		t.Fatal("a later hydration reused cached bytes instead of checking CAS integrity")
	}
}

func BenchmarkRequestMessageHydration(b *testing.B) {
	for _, repeated := range []bool{false, true} {
		b.Run(fmt.Sprintf("repeated=%t", repeated), func(b *testing.B) {
			store, err := NewStore(b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				if err := store.Close(); err != nil {
					b.Error(err)
				}
			})
			snap := Snapshot{Run: Run{ID: "hydrate-benchmark"}}
			for i := 0; i < 24; i++ {
				request := ModelRequest{ID: fmt.Sprint(i)}
				for j := 0; j < 24; j++ {
					id := j
					if !repeated {
						id += i * 24
					}
					request.Messages = append(request.Messages, Message{ID: fmt.Sprint(id), Content: strings.Repeat("history 中文\n", 1024)})
				}
				snap.Requests = append(snap.Requests, request)
			}
			stored, err := store.externalizeRequestMessages(snap)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				loaded := stored
				loaded.Requests = append([]ModelRequest(nil), stored.Requests...)
				if err := store.hydrateRequestMessages(&loaded); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// A quiet frontier still verifies saved sources. Measure the real scheduler
// entry instead of removing that verification to make polling look cheaper.
func BenchmarkDispatchArchivedHistory(b *testing.B) {
	store, err := NewStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := store.Close(); err != nil {
			b.Error(err)
		}
	})
	a, err := New(store, nil, "")
	if err != nil {
		b.Fatal(err)
	}
	snap, err := a.Create("archived scheduling")
	if err != nil {
		b.Fatal(err)
	}
	_, err = store.Update(snap.Run.ID, func(s *Snapshot) error {
		for i := 0; i < 24; i++ {
			request := ModelRequest{ID: fmt.Sprint(i)}
			for j := 0; j < 24; j++ {
				request.Messages = append(request.Messages, Message{ID: fmt.Sprint(j), Content: strings.Repeat("prior tool output ", 1024)})
			}
			s.Requests = append(s.Requests, request)
		}
		return nil
	})
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		result, err := a.DispatchFrontierResult(context.Background(), snap.Run.ID)
		if err != nil || result.State != "no_ready_tasks" || len(result.Workers) != 0 {
			b.Fatalf("unexpected scheduler result: %+v %v", result, err)
		}
	}
}
