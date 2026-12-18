package agent

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestActivityOverlappingCallsDoNotGuessResultOwner(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			store := activityCacheStore(t, backend)
			created, err := store.Create("overlapping ownership", "", "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = store.Update(created.Run.ID, func(s *Snapshot) error {
				s.Messages = []Message{
					{Role: "assistant", RequestID: "first", ToolCalls: []ToolCall{{ID: "shared", Name: "read", Arguments: "{}"}}},
					{Role: "assistant", RequestID: "second", ToolCalls: []ToolCall{{ID: "shared", Name: "read", Arguments: "{}"}}},
					{Role: "tool", ToolCallID: "shared", Content: "unattributed"},
					{Role: "tool", RequestID: "first", ToolCallID: "shared", Content: "explicit"},
					{Role: "tool", ToolCallID: "shared", Content: "one remaining"},
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			projection, err := store.ActivityWorkspace(created.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			messages := projection.Snapshot.Messages
			if messages[2].RequestID != "" || messages[3].RequestID != "first" || messages[4].RequestID != "second" {
				t.Fatalf("guessed or lost result ownership: %+v", messages)
			}
			original, err := store.Load(created.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if original.Messages[2].RequestID != "" || original.Messages[4].RequestID != "" {
				t.Fatal("display repair changed execution history")
			}
		})
	}
}

func TestActivityConsumesUnknownOwnerBeforeCallReuse(t *testing.T) {
	var headers []activityMessage
	if err := json.Unmarshal([]byte(`[
		{"role":"assistant","tool_calls":[{"id":"shared"}]},
		{"role":"tool","tool_call_id":"shared"},
		{"role":"assistant","request_id":"next","tool_calls":[{"id":"shared"}]},
		{"role":"tool","tool_call_id":"shared"}
	]`), &headers); err != nil {
		t.Fatal(err)
	}
	assignActivityToolOwners(headers)
	if headers[1].RequestID != "" || headers[3].RequestID != "next" {
		t.Fatalf("legacy reply=%q, reused call=%q", headers[1].RequestID, headers[3].RequestID)
	}
}

func overlappingWorkspaceCalls() Snapshot {
	snap := Snapshot{Actions: []Action{{RequestID: "first", CallID: "shared"}, {RequestID: "second", CallID: "shared"}}}
	snap.Events = []Event{
		{Sequence: 1, Type: "action_started", Data: map[string]string{"request_id": "first", "call_id": "shared"}},
		{Sequence: 2, Type: "action_started", Data: map[string]string{"request_id": "second", "call_id": "shared"}},
		{Sequence: 3, Type: "tool_output", Data: map[string]string{"call_id": "shared", "content": "unknown owner"}},
	}
	return snap
}

func checkWorkspaceOwner(t *testing.T, event Event, want string) {
	t.Helper()
	raw, err := json.Marshal(event.Data)
	if err != nil {
		t.Fatal(err)
	}
	var identity map[string]string
	if err := json.Unmarshal(raw, &identity); err != nil {
		t.Fatal(err)
	}
	if identity["call_id"] != "shared" || identity["request_id"] != want {
		t.Fatalf("event %d: got %s, want owner %q", event.Sequence, raw, want)
	}
}

func TestWorkspaceOverlappingCallsKeepUnattributedOutput(t *testing.T) {
	snap := overlappingWorkspaceCalls()
	snap.Events = append(snap.Events,
		Event{Sequence: 4, Type: "tool_result", Data: map[string]string{"request_id": "first", "call_id": "shared"}},
		Event{Sequence: 5, Type: "tool_output", Data: map[string]string{"call_id": "shared", "content": "second owner"}},
	)
	events := WorkspaceEvents(snap, nil, nil)
	if len(events) != 5 {
		t.Fatalf("lost ambiguous source record: %d", len(events))
	}
	checkWorkspaceOwner(t, events[2], "")
	checkWorkspaceOwner(t, events[4], "second")
}

func TestWorkspaceIncrementalTrimPreservesAmbiguousOwner(t *testing.T) {
	snap := overlappingWorkspaceCalls()
	// The stored action result can precede its tool_result event.
	snap.Actions[0].Result = &ToolResult{}
	// Trim only the first start from the 200 metadata slots.
	for i := 0; i < 199; i++ {
		snap.Events = append(snap.Events, Event{Type: "note"})
	}
	base := &storedView{observation: json.RawMessage(`{"run":{"id":"run"}}`)}
	prior, _, err := buildAppendedEvents("run", base, snap.Events)
	if err != nil {
		t.Fatal(err)
	}
	snap.Events, err = prior.workspaceEventProjection(snap)
	if err != nil || len(snap.Events) != 201 || snap.Events[0].Sequence != 2 || snap.Events[1].Sequence != 3 {
		t.Fatalf("trimmed prefix: %d events, err=%v", len(snap.Events), err)
	}
	checkWorkspaceOwner(t, snap.Events[1], "")
	if strings.Contains(string(prior.events[2]), "request_ownership") {
		t.Fatal("display attribution changed the stored event")
	}
	// The web workspace projects the already trimmed snapshot again.
	if replay := WorkspaceEvents(snap, nil, nil); !reflect.DeepEqual(replay, snap.Events) {
		t.Fatal("second projection changed the trimmed tail")
	}
	next, _, err := buildAppendedEvents("run", prior, []Event{
		{Type: "tool_progress", Data: map[string]string{"call_id": "shared"}},
		{Type: "tool_result", Data: map[string]string{"request_id": "first", "call_id": "shared"}},
		{Type: "tool_output", Data: map[string]string{"request_id": "", "call_id": "shared"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	warm, err := next.workspaceEventProjection(snap)
	if err != nil || len(warm) != 203 || warm[0].Sequence != 3 {
		t.Fatalf("incremental tail: %d events, err=%v", len(warm), err)
	}
	checkWorkspaceOwner(t, warm[0], "")
	checkWorkspaceOwner(t, warm[len(warm)-3], "")
	checkWorkspaceOwner(t, warm[len(warm)-1], "second")
	cold, err := (&storedView{events: next.events}).workspaceEventProjection(snap)
	if err != nil || !reflect.DeepEqual(warm, cold) {
		t.Fatalf("cached projection differs from full replay: %v", err)
	}
}

func TestWorkspaceAmbiguousFramesShareLiveByteBudget(t *testing.T) {
	for _, kind := range []string{"tool_output", "tool_progress", "mcp_progress"} {
		t.Run(kind, func(t *testing.T) {
			snap := overlappingWorkspaceCalls()
			snap.Events = append(snap.Events,
				Event{Sequence: 4, Type: kind, Data: map[string]string{"call_id": "shared", "content": strings.Repeat("x", 256<<10)}},
				Event{Sequence: 5, Type: "note"},
				Event{Sequence: 6, Type: kind, Data: map[string]string{"call_id": "shared"}},
			)
			got := WorkspaceEvents(snap, nil, nil)
			if len(got) != 4 || got[0].Sequence != 1 || got[1].Sequence != 2 || got[2].Sequence != 5 || got[3].Sequence != 6 {
				t.Fatalf("live tail crossed the oversized frame or displaced metadata: %d events", len(got))
			}
			checkWorkspaceOwner(t, got[3], "")
		})
	}
}

func TestActivityMultipleUnknownOwnersRemainUnassignedAfterOneReply(t *testing.T) {
	var headers []activityMessage
	if err := json.Unmarshal([]byte("[{\"role\":\"assistant\",\"tool_calls\":[{\"id\":\"shared\"}]},{\"role\":\"assistant\",\"tool_calls\":[{\"id\":\"shared\"}]},{\"role\":\"tool\",\"tool_call_id\":\"shared\"},{\"role\":\"assistant\",\"request_id\":\"next\",\"tool_calls\":[{\"id\":\"shared\"}]},{\"role\":\"tool\",\"tool_call_id\":\"shared\"}]"), &headers); err != nil {
		t.Fatal(err)
	}
	assignActivityToolOwners(headers)
	if headers[2].RequestID != "" || headers[4].RequestID != "" {
		t.Fatalf("unknown call owners collapsed: first=%q later=%q", headers[2].RequestID, headers[4].RequestID)
	}
}

func TestWorkspaceIncrementalCompletedReusedCallDropsLateOutput(t *testing.T) {
	snap := Snapshot{Actions: []Action{{RequestID: "first", CallID: "shared", Result: &ToolResult{}}, {RequestID: "second", CallID: "shared", Result: &ToolResult{}}}, Events: []Event{
		{Sequence: 1, Type: "action_started", Data: map[string]string{"request_id": "first", "call_id": "shared"}},
		{Sequence: 2, Type: "tool_result", Data: map[string]string{"call_id": "shared"}},
		{Sequence: 3, Type: "action_started", Data: map[string]string{"request_id": "second", "call_id": "shared"}},
		{Sequence: 4, Type: "tool_result", Data: map[string]string{"call_id": "shared"}},
	}}
	base := &storedView{observation: json.RawMessage(`{"run":{"id":"run"}}`)}
	prior, _, err := buildAppendedEvents("run", base, snap.Events)
	if err != nil {
		t.Fatal(err)
	}
	_, err = prior.workspaceEventProjection(snap)
	if err != nil {
		t.Fatal(err)
	}
	next, _, err := buildAppendedEvents("run", prior, []Event{{Type: "tool_output", Data: map[string]string{"call_id": "shared", "content": "late"}}})
	if err != nil {
		t.Fatal(err)
	}
	warm, err := next.workspaceEventProjection(snap)
	if err != nil {
		t.Fatal(err)
	}
	cold, err := (&storedView{events: next.events}).workspaceEventProjection(snap)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(warm, cold) || len(warm) != len(snap.Events) {
		t.Fatalf("late duplicate call changed visibility: warm=%+v cold=%+v", warm, cold)
	}
}

func TestWorkspaceMultipleUnknownOwnersRemainAmbiguousAfterOneReply(t *testing.T) {
	headersJSON := "[{\"sequence\":1,\"type\":\"action_started\",\"data\":{\"call_id\":\"shared\"}},{\"sequence\":2,\"type\":\"action_started\",\"data\":{\"call_id\":\"shared\"}},{\"sequence\":3,\"type\":\"tool_result\",\"data\":{\"call_id\":\"shared\"}},{\"sequence\":4,\"type\":\"action_started\",\"data\":{\"request_id\":\"next\",\"call_id\":\"shared\"}},{\"sequence\":5,\"type\":\"tool_output\",\"data\":{\"call_id\":\"shared\",\"content\":\"still ambiguous\"}}]"
	var events []Event
	if err := json.Unmarshal([]byte(headersJSON), &events); err != nil {
		t.Fatal(err)
	}
	snap := Snapshot{Actions: []Action{{CallID: "shared", Result: &ToolResult{}}, {CallID: "shared", Result: &ToolResult{}}, {RequestID: "next", CallID: "shared"}}, Events: events}
	got := WorkspaceEvents(snap, nil, nil)
	for _, event := range got {
		if event.Type == "tool_output" {
			raw, err := json.Marshal(event.Data)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), `"request_id":"next"`) || !strings.Contains(string(raw), `"request_ownership":"ambiguous"`) {
				t.Fatalf("owner was guessed: %s", raw)
			}
			return
		}
	}
	t.Fatal("ambiguous output was dropped")
}

func TestActivityIdentityFreeReplyDoesNotCrossUserBoundary(t *testing.T) {
	headers := []activityMessage{{Role: "assistant", RequestID: "old"}, {Role: "user"}, {Role: "tool"}}
	assignActivityToolOwners(headers)
	if headers[2].RequestID != "" {
		t.Fatalf("tool inherited request across user boundary: %q", headers[2].RequestID)
	}
}

func TestWorkspaceUnknownOwnerSurvivesCompletedKnownOverlap(t *testing.T) {
	snap := Snapshot{Actions: []Action{{CallID: "shared"}, {RequestID: "known", CallID: "shared", Result: &ToolResult{}}}, Events: []Event{
		{Sequence: 1, Type: "action_started", Data: map[string]string{"call_id": "shared"}},
		{Sequence: 2, Type: "action_started", Data: map[string]string{"request_id": "known", "call_id": "shared"}},
		{Sequence: 3, Type: "tool_result", Data: map[string]string{"request_id": "known", "call_id": "shared"}},
	}}
	base := &storedView{observation: json.RawMessage(`{"run":{"id":"run"}}`)}
	prior, _, err := buildAppendedEvents("run", base, snap.Events)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = prior.workspaceEventProjection(snap); err != nil {
		t.Fatal(err)
	}
	next, _, err := buildAppendedEvents("run", prior, []Event{{Type: "tool_output", Data: map[string]string{"call_id": "shared", "content": "unknown still active"}}, {Type: "tool_result", Data: map[string]string{"call_id": "shared"}}})
	if err != nil {
		t.Fatal(err)
	}
	warm, err := next.workspaceEventProjection(snap)
	if err != nil {
		t.Fatal(err)
	}
	cold, err := (&storedView{events: next.events}).workspaceEventProjection(snap)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(warm, cold) || len(warm) != 5 {
		t.Fatalf("unknown owner lost behind known completion: warm=%+v cold=%+v", warm, cold)
	}
	checkWorkspaceOwner(t, warm[3], "")
	// Trim the unknown start, then apply the web workspace's second projection.
	for i := 0; i < 197; i++ {
		snap.Events = append(snap.Events, Event{Sequence: 6 + i, Type: "note"})
	}
	snap.Events = append(append([]Event(nil), cold...), snap.Events[3:]...)
	first := WorkspaceEvents(snap, nil, nil)
	snap.Events = first
	second := WorkspaceEvents(snap, nil, nil)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("trimmed projection changed ownership: first=%+v second=%+v", first, second)
	}
	found := false
	for _, event := range second {
		if event.Type == "tool_output" {
			found = true
			checkWorkspaceOwner(t, event, "")
		}
	}
	if !found {
		t.Fatal("second projection dropped active unknown output")
	}
	state := next.workspaceReady.Load()
	if len(state.unknownActive) != 0 {
		t.Fatal("unknown owner was not consumed")
	}
}
