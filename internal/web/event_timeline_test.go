package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"trace/internal/agent"
)

func TestTimelineUsesCommittedWindowAndPinnedActions(t *testing.T) {
	s, a := fixture(t, nil)
	snap, err := a.Create("timeline sources")
	if err != nil {
		t.Fatal(err)
	}
	id, first := snap.Run.ID, snap.Run.EventSeq+1
	batch := []agent.Event{
		{Type: "action_started", Data: map[string]string{"request_id": "a", "call_id": "shared"}},
		{Type: "action_started", Data: map[string]string{"request_id": "b", "call_id": "shared"}},
		{Type: "tool_result", Data: map[string]string{"call_id": "shared", "evidence_id": "ev", "body": "not-in-projection"}},
		{Type: "tool_result", Data: map[string]string{"call_id": "shared", "evidence_id": "missing"}},
		{Type: "tool_output", Data: map[string]string{"call_id": "shared", "content": "raw-only"}},
	}
	if err = a.Store().AppendEvents(id, batch); err != nil {
		t.Fatal(err)
	}
	_, err = a.Store().Update(id, func(v *agent.Snapshot) error {
		v.Actions = []agent.Action{{CallID: "shared", RequestID: "a"}, {CallID: "shared", RequestID: "b"}}
		v.Evidence = []agent.Evidence{{ID: "ev", RequestID: "a", CallID: "shared", SourceEventSequence: first + 2}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	base := "/api/runs/" + id
	response := request(t, h, "GET", base+"/events/history?view=timeline&limit=2", nil, 200)
	var page struct {
		RunID  string        `json:"run_id"`
		Events []agent.Event `json:"events"`
		More   bool          `json:"has_more"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || page.RunID != id || !page.More || len(page.Events) != 2 || page.Events[1].Sequence != first+2 || strings.Contains(response.Body.String(), "not-in-projection") || strings.Contains(response.Body.String(), "raw-only") {
		t.Fatalf("timeline = %s (%v)", response.Body.String(), err)
	}
	path := base + "/actions/shared?event="
	for seq, owner := range map[int]string{first: "a", first + 1: "b", first + 2: "a"} {
		var action agent.Action
		body := request(t, h, "GET", path+jsonNumber(seq), nil, 200).Body.Bytes()
		if json.Unmarshal(body, &action) != nil || action.RequestID != owner {
			t.Fatalf("wrong source for #%d: %s", seq, body)
		}
	}
	request(t, h, "GET", path+jsonNumber(first+2)+"&request=b", nil, 404)
	request(t, h, "GET", path+jsonNumber(first+3), nil, 404)
	request(t, h, "GET", path+jsonNumber(first+4), nil, 404)
	request(t, h, "GET", path+"bad", nil, 400)
	request(t, h, "GET", base+"/actions/shared?recorded=true", nil, 400)
	request(t, h, "GET", "/api/runs/nonexistent/actions/shared?event=bad", nil, 400)
	request(t, h, "GET", "/api/runs/nonexistent/actions/shared?recorded=true", nil, 400)
	var recorded agent.Action
	body := request(t, h, "GET", base+"/actions/shared?recorded=true&request=b", nil, 200).Body.Bytes()
	if json.Unmarshal(body, &recorded) != nil || recorded.RequestID != "b" {
		t.Fatalf("recorded request locator: %s", body)
	}
}

func TestTimelineRequiresMatchingParentAndTask(t *testing.T) {
	s, a := fixture(t, nil)
	parent, err := a.Create("parent")
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range []string{"task-A", "task-B", ""} {
		t.Run("actual-"+task, func(t *testing.T) {
			child, err := a.Create("source")
			if err != nil {
				t.Fatal(err)
			}
			_, err = a.Store().Update(child.Run.ID, func(v *agent.Snapshot) error {
				v.Run.ParentRunID, v.Run.ParentTaskID = parent.Run.ID, task
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if err = a.Store().AppendEvents(child.Run.ID, []agent.Event{{Type: "worker_status", Summary: "private source body"}}); err != nil {
				t.Fatal(err)
			}
			base := "/api/runs/" + child.Run.ID + "/events/history?view=timeline"
			want := 409
			if task == "task-A" {
				want = 200
			}
			response := request(t, s.Handler(), "GET", base+"&parent_run_id="+parent.Run.ID+"&parent_task_id=task-A", nil, want)
			if want == 409 {
				if strings.Contains(response.Body.String(), "private source body") || strings.Contains(response.Body.String(), `"events"`) {
					t.Fatal("mismatched source disclosed events")
				}
			} else {
				var page struct {
					ParentRunID  string        `json:"parent_run_id"`
					ParentTaskID string        `json:"parent_task_id"`
					Events       []agent.Event `json:"events"`
				}
				if err = json.Unmarshal(response.Body.Bytes(), &page); err != nil || page.ParentRunID != parent.Run.ID || page.ParentTaskID != task || len(page.Events) == 0 {
					t.Fatalf("identity response: %s %v", response.Body.String(), err)
				}
			}
			for _, query := range []string{"&parent_run_id=" + parent.Run.ID, "&parent_task_id=task-A", "&parent_run_id=&parent_task_id=task-A", "&before=2"} {
				request(t, s.Handler(), "GET", base+query, nil, 400)
			}
			request(t, s.Handler(), "GET", base, nil, 200)
		})
	}
}

func TestRecordedActionHTTPLeavesStaleEvidenceUntouched(t *testing.T) {
	root := t.TempDir()
	store, err := agent.NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	a, err := agent.New(store, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(a, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	snap, err := a.Create("recorded HTTP read")
	if err != nil {
		t.Fatal(err)
	}
	snap.Run.EventSeq = 1
	snap.Events = []agent.Event{{Sequence: 1, Type: "action_started", Data: map[string]string{"request_id": "r", "call_id": "c"}}}
	snap.Actions = []agent.Action{{RequestID: "r", CallID: "c", Status: "completed", Result: &agent.ToolResult{Stdout: "saved output"}}}
	// This is deliberately stale raw persistence: business Load would revoke it.
	snap.Evidence = []agent.Evidence{{ID: "stale", Verification: "verified"}}
	before, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, snap.Run.ID+".json")
	if err = os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	base := "/api/runs/" + snap.Run.ID + "/actions/"
	for _, tc := range []struct {
		query  string
		status int
	}{
		{"c?event=1", 200}, {"c?recorded=true&request=r", 200},
		{"c?event=9", 404}, {"c?event=1&request=wrong", 404},
		{"missing?recorded=true&request=r", 404}, {"c?event=invalid", 400},
		{"c?recorded=true", 400},
	} {
		request(t, s.Handler(), "GET", base+tc.query, nil, tc.status)
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(after, before) {
			t.Fatalf("GET %s changed saved state: %v", tc.query, err)
		}
	}
	raw, err := store.RecordedSnapshot(context.Background(), snap.Run.ID, 0)
	if err != nil || len(raw.Evidence) != 1 || raw.Evidence[0].Verification != "verified" || len(raw.Events) != 0 {
		t.Fatalf("raw source changed: %+v %v", raw, err)
	}
}

func TestReceiptActionRequiresMatchingSourceIdentity(t *testing.T) {
	s, a := fixture(t, nil)
	parent, err := a.Create("receipt parent")
	if err != nil {
		t.Fatal(err)
	}
	for _, actualTask := range []string{"task-A", "task-B", ""} {
		t.Run("actual-"+actualTask, func(t *testing.T) {
			child, err := a.Create("receipt source")
			if err != nil {
				t.Fatal(err)
			}
			_, err = a.Store().Update(child.Run.ID, func(v *agent.Snapshot) error {
				v.Run.ParentRunID, v.Run.ParentTaskID = parent.Run.ID, actualTask
				v.Actions = []agent.Action{{RequestID: "r", CallID: "shared", Result: &agent.ToolResult{Stdout: "private source body", Artifacts: []agent.ArtifactRef{{Hash: strings.Repeat("a", 64), Kind: "stdout"}}}}}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := a.Store().RecordedSnapshot(context.Background(), child.Run.ID, 0)
			if err != nil {
				t.Fatal(err)
			}
			sequence := raw.Run.EventSeq + 1
			if err = a.Store().AppendEvents(child.Run.ID, []agent.Event{{Type: "action_started", Data: map[string]string{"request_id": "r", "call_id": "shared"}}}); err != nil {
				t.Fatal(err)
			}
			base := "/api/runs/" + child.Run.ID + "/actions/shared?recorded=true"
			expected := "&parent_run_id=" + parent.Run.ID + "&parent_task_id=task-A"
			for _, locator := range []string{"&request=r", "&event=" + jsonNumber(sequence)} {
				status := 409
				if actualTask == "task-A" {
					status = 200
				}
				body := request(t, s.Handler(), "GET", base+locator+expected+"&visit=1", nil, status).Body.String()
				if status == 409 && (strings.Contains(body, "private source body") || strings.Contains(body, strings.Repeat("a", 64)) || strings.Contains(body, "artifacts")) {
					t.Fatal("wrong-task receipt disclosed Action/CAS")
				}
				if status == 200 && !strings.Contains(body, "private source body") {
					t.Fatal("correct historical source lost its body")
				}
				request(t, s.Handler(), "GET", base+locator+"&parent_run_id=other&parent_task_id=task-A", nil, 409)
			}
			for _, identity := range []string{"&parent_run_id=" + parent.Run.ID, "&parent_task_id=task-A", "&parent_run_id=&parent_task_id=task-A"} {
				request(t, s.Handler(), "GET", base+"&request=r"+identity, nil, 400)
			}
			// Opening the source Run itself still exposes that Run's own Action.
			request(t, s.Handler(), "GET", base+"&request=r", nil, 200)
		})
	}
}

func TestSelectedEventHistoryReadsExactFrame(t *testing.T) {
	s, a := fixture(t, nil)
	snap, err := a.Create("selected raw frame")
	if err != nil {
		t.Fatal(err)
	}
	first := snap.Run.EventSeq + 1
	events := make([]agent.Event, 1000)
	for i := range events {
		events[i] = agent.Event{Type: "tool_output", Summary: "frame-" + jsonNumber(i), Data: map[string]string{"content": strings.Repeat("payload", 128)}}
	}
	if err = a.Store().AppendEvents(snap.Run.ID, events); err != nil {
		t.Fatal(err)
	}
	base := "/api/runs/" + snap.Run.ID + "/events/history"
	for _, sequence := range []int{first, first + 999} {
		body := request(t, s.Handler(), "GET", base+"?event="+jsonNumber(sequence), nil, 200).Body.Bytes()
		var page map[string]json.RawMessage
		if err = json.Unmarshal(body, &page); err != nil {
			t.Fatal(err)
		}
		var got []agent.Event
		if err = json.Unmarshal(page["events"], &got); err != nil || len(got) != 1 || got[0].Sequence != sequence || got[0].Type != "tool_output" || string(page["has_more"]) != "false" {
			t.Fatalf("selected history: %s %v", body, err)
		}
	}
	for _, filter := range []string{"&type=action_started", "&query=absent-marker", "&summary=true"} {
		body := request(t, s.Handler(), "GET", base+"?event="+jsonNumber(first)+filter, nil, 200).Body.Bytes()
		var page struct{ Events []agent.Event }
		if err = json.Unmarshal(body, &page); err != nil || len(page.Events) != 0 {
			t.Fatalf("selected filter ignored: %s %v", body, err)
		}
	}
	request(t, s.Handler(), "GET", base+"?event="+jsonNumber(first+1000), nil, 404)
	for _, query := range []string{"?event=bad", "?event=0", "?event=", "?event=1&before=2"} {
		request(t, s.Handler(), "GET", base+query, nil, 400)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest("GET", base+"?event="+jsonNumber(first), nil).WithContext(ctx)
	response := httptest.NewRecorder()
	s.Handler().ServeHTTP(response, r)
	if response.Code != 409 || strings.Contains(response.Body.String(), "payload") {
		t.Fatalf("cancelled selected read: %d %s", response.Code, response.Body.String())
	}
}
