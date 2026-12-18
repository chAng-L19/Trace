package agent

import (
	"context"
	"encoding/json"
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

func TestRequestMessageSaveReusesOnlyEqualValuesAndRechecksCAS(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	original := Message{ID: "reused", Content: "history", ToolCalls: []ToolCall{{Arguments: "one"}}, Attachments: []InputAttachment{{Name: "a"}}}
	copyOfOriginal := original
	copyOfOriginal.ToolCalls = []ToolCall{{Arguments: "one"}}
	copyOfOriginal.Attachments = []InputAttachment{{Name: "a"}}
	body, call, attachment, owner := original, original, original, original
	body.Content = "changed"
	call.ToolCalls = []ToolCall{{Arguments: "two"}}
	attachment.Attachments = []InputAttachment{{Name: "b"}}
	owner.RequestID = "different"
	input := Snapshot{Run: Run{ID: "save"}, Requests: []ModelRequest{
		{ID: "a", Messages: []Message{original}},
		{ID: "b", Messages: []Message{copyOfOriginal, body, original, call, original, attachment, original, owner}},
	}}
	stored, err := store.externalizeRequestMessages(input)
	if err != nil {
		t.Fatal(err)
	}
	first := stored.Requests[0].MessageRefs[0]
	if first != stored.Requests[1].MessageRefs[0] {
		t.Fatal("identical projections re-created the CAS reference in one save")
	}
	for i, request := range input.Requests {
		for j, m := range request.Messages {
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			if stored.Requests[i].MessageRefs[j] != promptHash(string(raw)) {
				t.Fatalf("request %d message %d aliased a different projection", i, j)
			}
		}
	}
	if err := store.hydrateRequestMessages(&stored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored, input) {
		t.Fatal("same-ID projections changed during round trip")
	}
	path := filepath.Join(store.root, "request_messages", input.Run.ID, first)
	if err := os.WriteFile(path, []byte(`{"content":"tampered"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.externalizeRequestMessages(input); err == nil || !strings.Contains(err.Error(), "content hash mismatch") {
		t.Fatalf("later save did not detect changed CAS: %v", err)
	}
}

func requestMessageBenchmark(b *testing.B, repeated bool) (*Store, Snapshot) {
	b.Helper()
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
	return store, stored
}

func BenchmarkRequestMessageExternalization(b *testing.B) {
	for _, repeated := range []bool{false, true} {
		b.Run(fmt.Sprintf("repeated=%t", repeated), func(b *testing.B) {
			store, stored := requestMessageBenchmark(b, repeated)
			if err := store.hydrateRequestMessages(&stored); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := store.externalizeRequestMessages(stored); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkRequestMessageHydration(b *testing.B) {
	for _, repeated := range []bool{false, true} {
		b.Run(fmt.Sprintf("repeated=%t", repeated), func(b *testing.B) {
			store, stored := requestMessageBenchmark(b, repeated)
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

func TestCASHydrationClearsDuplicateNestedArrayTailsAndCountsCapacity(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	snap, err := store.Create("CAS nested array capacity", "", "")
	if err != nil {
		t.Fatal(err)
	}
	const retainedArrayEntries = 150_000
	callArray := strings.Repeat(`{"id":"old"},`, retainedArrayEntries-1) + `{"id":"tail","arguments":"` + strings.Repeat("T", 1<<20) + `"}`
	attachmentArray := strings.Repeat(`{"id":"old"},`, retainedArrayEntries-1) + `{"id":"tail","name":"` + strings.Repeat("A", 1<<20) + `"}`
	raw := []byte(`{"id":"cas-message","role":"assistant","content":"body","tool_calls":[` + callArray + `],"tool_calls":[{"id":"kept-call","name":"read","arguments":"current"}],"attachments":[` + attachmentArray + `],"attachments":[{"id":"kept-attachment","name":"current"}]}`)
	hash, err := store.writeRequestMessage(snap.Run.ID, raw, true)
	if err != nil {
		t.Fatal(err)
	}
	snap.Requests = []ModelRequest{
		{ID: "first", MessageRefs: []string{hash}},
		{ID: "second", MessageRefs: []string{hash}},
	}
	unlock, err := store.acquireStoreLock()
	if err != nil {
		t.Fatal(err)
	}
	err = store.savePreparedLocked(snap)
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(snap.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Requests) != 2 || len(loaded.Requests[0].Messages) != 1 || len(loaded.Requests[1].Messages) != 1 {
		t.Fatalf("full Load changed request history shape: %+v", loaded.Requests)
	}
	first := &loaded.Requests[0].Messages[0]
	second := &loaded.Requests[1].Messages[0]
	want := Message{
		ID: "cas-message", Role: "assistant", Content: "body",
		ToolCalls:   []ToolCall{{ID: "kept-call", Name: "read", Arguments: "current"}},
		Attachments: []InputAttachment{{ID: "kept-attachment", Name: "current"}},
	}
	if !reflect.DeepEqual(*first, want) || !reflect.DeepEqual(*second, want) {
		t.Fatalf("full Load changed last duplicate-field values: first=%+v second=%+v", *first, *second)
	}
	if cap(first.ToolCalls) < retainedArrayEntries || cap(first.Attachments) < retainedArrayEntries {
		t.Fatalf("CAS decode did not retain the long-array capacities: calls=%d attachments=%d", cap(first.ToolCalls), cap(first.Attachments))
	}
	for _, call := range first.ToolCalls[1:cap(first.ToolCalls)] {
		if call != (ToolCall{}) {
			t.Fatal("CAS hydration retained an invisible tool call tail")
		}
	}
	for _, attachment := range first.Attachments[1:cap(first.Attachments)] {
		if attachment != (InputAttachment{}) {
			t.Fatal("CAS hydration retained an invisible attachment tail")
		}
	}
	if bytes := store.provenanceSourceBytes(&loaded); bytes <= largeSnapshotBytes {
		t.Fatalf("CAS nested slice capacity was omitted from source budget: %d", bytes)
	}
	first.ToolCalls[0].Arguments = "mutated"
	first.Attachments[0].Name = "mutated"
	if second.ToolCalls[0].Arguments != "current" || second.Attachments[0].Name != "current" {
		t.Fatal("shared CAS message aliases mutable nested slices across requests")
	}
}
