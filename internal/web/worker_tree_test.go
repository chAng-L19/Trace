package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"trace/internal/agent"
)

func nestedActivityFixture(t *testing.T) (*Server, agent.Run, string, string) {
	t.Helper()
	s, a := fixture(t, nil)
	root, err := a.Create("selected")
	if err != nil {
		t.Fatal(err)
	}
	addChild := func(parent string) string {
		t.Helper()
		child, err := a.Create("not a public summary")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.store.Update(child.Run.ID, func(v *agent.Snapshot) error {
			v.Run.ParentRunID, v.Run.ParentTaskID, v.Run.Status = parent, "task", agent.StatusPaused
			v.Run.PauseReason = "waiting_input:private detail"
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.store.Update(parent, func(v *agent.Snapshot) error {
			v.Workers = []agent.AgentWorker{{ID: "worker", TaskID: "task", RunID: child.Run.ID, Status: "paused"}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return child.Run.ID
	}
	child := addChild(root.Run.ID)
	leaf := addChild(child)
	current, err := s.store.ActivityWorkspace(root.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	return s, current.Snapshot.Run, child, leaf
}

func TestWorkerTreeActivityAPI(t *testing.T) {
	s, root, child, leaf := nestedActivityFixture(t)
	h := s.Handler()
	read := func(id, query string) map[string]json.RawMessage {
		t.Helper()
		w := request(t, h, "GET", "/api/runs/"+id+"?view=workspace&activity=true"+query, nil, 200)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &fields); err != nil {
			t.Fatal(err)
		}
		return fields
	}
	for _, query := range []string{"&workers=false", "&tab=events", "&tab=planner"} {
		if _, ok := read(root.ID, query)["worker_tree"]; ok {
			t.Fatalf("unexpected tree for %s", query)
		}
	}
	if got := read(leaf, "")["worker_tree"]; string(got) != "[]" {
		t.Fatalf("expanded leaf should have a known empty tree, got %s", got)
	}
	fields := read(root.ID, "&tab=activity&workers=true")
	if bytes.Contains(fields["workers"], []byte(leaf)) || bytes.Contains(fields["worker_activity"], []byte(leaf)) {
		t.Fatal("nested source was promoted to a direct child")
	}
	var rows []struct {
		Source    string     `json:"source_run_id"`
		Parent    string     `json:"parent_run_id"`
		Worker    string     `json:"worker_id"`
		Task      string     `json:"task_id"`
		Path      []string   `json:"path"`
		Available bool       `json:"available"`
		Phase     string     `json:"phase"`
		Waiting   bool       `json:"waiting_for_input"`
		Pending   *int       `json:"pending_messages"`
		Help      *int       `json:"open_help_total"`
		Updated   *time.Time `json:"updated_at"`
	}
	body := fields["worker_tree"]
	if err := json.Unmarshal(body, &rows); err != nil || len(rows) != 2 || bytes.Contains(body, []byte("private")) || bytes.Contains(body, []byte("not a public summary")) {
		t.Fatalf("tree body=%s err=%v", body, err)
	}
	row := rows[1]
	if !row.Available || !row.Waiting || row.Phase != "paused" || row.Source != leaf || row.Parent != child || row.Worker != "worker" || row.Task != "task" ||
		row.Pending == nil || row.Help == nil || row.Updated == nil || !slices.Equal(row.Path, []string{root.ID, child, leaf}) {
		t.Fatalf("wrong nested source fields: %s", body)
	}
	if _, err := s.store.Update(leaf, func(v *agent.Snapshot) error {
		v.Run.ParentTaskID = "different"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	body = read(root.ID, "")["worker_tree"]
	rows = nil
	if err := json.Unmarshal(body, &rows); err != nil || len(rows) != 2 || rows[1].Available || rows[1].Phase != "unavailable" || rows[1].Updated != nil || rows[1].Help != nil || rows[1].Pending != nil {
		t.Fatalf("unavailable source exposed state: %s %v", body, err)
	}
}

func TestWorkerTreeSSECursor(t *testing.T) {
	s, root, _, leaf := nestedActivityFixture(t)
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	open := func(after int) (*bufio.Scanner, func()) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/runs/"+root.ID+"/events?worker_tree=true&after=0", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Last-Event-ID", fmt.Sprint(after))
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		closeBody := func() {
			if err := response.Body.Close(); err != nil {
				t.Error(err)
			}
		}
		if response.StatusCode != http.StatusOK {
			closeBody()
			t.Fatal(response.Status)
		}
		return bufio.NewScanner(response.Body), closeBody
	}
	next := func(scanner *bufio.Scanner) string {
		t.Helper()
		var lines []string
		for scanner.Scan() {
			line := scanner.Text()
			if line == "" && len(lines) != 0 {
				return strings.Join(lines, "\n")
			}
			if line != "" && !strings.HasPrefix(line, ":") {
				lines = append(lines, line)
			}
		}
		t.Fatalf("missing SSE frame: %v", scanner.Err())
		return ""
	}
	for attempt := 0; attempt < 2; attempt++ {
		cursor := root.EventSeq + attempt
		scanner, closeBody := open(cursor)
		start := time.Now()
		if err := s.store.AppendEvents(leaf, []agent.Event{{Type: "tool_result", Summary: "do not forward"}}); err != nil {
			t.Fatal(err)
		}
		returned := time.Now()
		frame := next(scanner)
		observed := time.Now()
		if frame != "event: worker_tree_invalidated\ndata: {}" {
			t.Fatalf("descendant altered root cursor or leaked payload: %q", frame)
		}
		t.Logf("worker_tree_sse sample=%d append_start_to_frame=%s append_return_to_frame=%s", attempt+1, observed.Sub(start), observed.Sub(returned))
		if err := s.store.AppendEvents(root.ID, []agent.Event{{Type: "message_added"}}); err != nil {
			t.Fatal(err)
		}
		if frame := next(scanner); !strings.HasPrefix(frame, fmt.Sprintf("id: %d\nevent: trace\n", cursor+1)) {
			t.Fatalf("selected Run cursor drifted after tree invalidation: %q", frame)
		}
		closeBody()
	}
}
