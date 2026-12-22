package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func updateTreeRun(t *testing.T, store *Store, id string, edit func(*Snapshot)) Snapshot {
	t.Helper()
	snap, err := store.Update(id, func(s *Snapshot) error {
		edit(s)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func newTreeRun(t *testing.T, store *Store) string {
	t.Helper()
	snap, err := store.Create("task", "private prompt", "hash")
	if err != nil {
		t.Fatal(err)
	}
	return snap.Run.ID
}

func progressTreeFixture(t *testing.T, backend string) (*Store, string, string, string) {
	t.Helper()
	s := activityCacheStore(t, backend)
	root, child, leaf := newTreeRun(t, s), newTreeRun(t, s), newTreeRun(t, s)
	// Worker and task labels are parent-local and deliberately repeat.
	for _, pair := range [][2]string{{root, child}, {child, leaf}} {
		parent, id := pair[0], pair[1]
		updateTreeRun(t, s, parent, func(v *Snapshot) {
			v.Workers = []AgentWorker{{ID: "w", RunID: id, TaskID: "t", Visit: 2, Status: "running", CleanupStatus: "pending"}}
		})
		updateTreeRun(t, s, id, func(v *Snapshot) {
			v.Run.ParentRunID, v.Run.ParentTaskID, v.Run.Status = parent, "t", StatusRunning
			v.WorkerContext = &WorkerContext{WorkerID: "w", TaskID: "t", RunID: id, ParentRunID: parent}
		})
	}
	return s, root, child, leaf
}

func treeRows(t *testing.T, s *Store, root string) ([]WorkerActivity, []WorkerTreeNode) {
	t.Helper()
	p, err := s.ActivityWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	direct, nodes, err := s.ActivityWorkerTreeContext(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	return direct, nodes
}

func TestWorkerTreeProjection(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			s, root, child, leaf := progressTreeFixture(t, backend)
			at := time.Unix(1700000000, 0).UTC()
			updateTreeRun(t, s, child, func(v *Snapshot) {
				v.Actions = []Action{{Name: "worker_wait", Status: "started", StartedAt: at}}
				v.WorkerMessages = []WorkerMessage{{ID: "help", From: "w", To: "parent", Kind: "help", Content: "private blocker"}}
				for i := 0; i < 45; i++ {
					v.WorkerMessages = append(v.WorkerMessages, WorkerMessage{ID: fmt.Sprint(i), From: "parent", To: "w", Content: "private message"})
				}
			})
			latest := at.Add(3 * time.Second)
			stored := updateTreeRun(t, s, leaf, func(v *Snapshot) {
				v.WorkerCheckpoint = &WorkerCheckpoint{CreatedAt: at, Summary: "private checkpoint"}
				v.Responses = []ResponseRecord{{RequestID: "old", CreatedAt: at.Add(time.Second)}}
				v.Requests = []ModelRequest{{ID: "pending", CreatedAt: latest}}
				for i := 0; i < 256; i++ {
					addEvent(v, "model_stream", "", strings.Repeat("private stream", 200))
				}
			})
			direct, nodes := treeRows(t, s, root)
			if len(direct) != 1 || direct[0].RunID != child || len(nodes) != 2 || !nodes[0].Available || !nodes[1].Available {
				t.Fatalf("direct=%+v tree=%+v", direct, nodes)
			}
			if !nodes[0].WaitingForWorkers || nodes[0].PendingMessages != 0 || nodes[0].OpenHelpTotal != 0 || nodes[0].LastProgressAt != nil {
				t.Fatalf("descendant activity leaked into parent: %+v", nodes[0].WorkerTreeProgress)
			}
			row := nodes[1]
			if row.ParentRunID != child || row.SourceRunID != leaf || row.WorkerID != "w" || row.TaskID != "t" || row.ParentVisit != 2 || !slices.Equal(row.Path, []string{root, child, leaf}) {
				t.Fatalf("wrong ancestry: %+v", row)
			}
			if row.Phase != "model" || row.PendingMessages != 45 || row.OpenHelpTotal != 1 || row.SourceEventSequence != stored.Run.EventSeq ||
				row.LastProgressAt == nil || !row.LastProgressAt.Equal(at) || row.LastActivityAt == nil || !row.LastActivityAt.Equal(latest) || row.UpdatedAt == nil || !row.UpdatedAt.Equal(stored.Run.UpdatedAt) {
				t.Fatalf("wrong activity/meaningful progress/inbox: %+v", row.WorkerTreeProgress)
			}
			body, err := json.Marshal(nodes)
			if err != nil || bytes.Contains(body, []byte("private")) || bytes.Contains(body, []byte("0001-")) {
				t.Fatalf("tree exposed history or zero dates: %s %v", body, err)
			}
			cached := s.workerActivities[leaf]
			row.Path[0], *row.LastProgressAt = "caller mutation", time.Time{}
			_, again := treeRows(t, s, root)
			if cached == nil || cached != s.workerActivities[leaf] || again[1].Path[0] != root || !again[1].LastProgressAt.Equal(at) {
				t.Fatal("summary not cached or returned data aliased the cache")
			}
			for _, id := range []string{child, leaf} {
				if _, held := s.eventViews.Load(id); held || s.eventReaders[id] != 0 {
					t.Fatal("tree pinned descendant event history")
				}
			}
			// A ready result remains in the legacy tool list, but must clear
			// the cached waiting flag on the very next projection.
			updateTreeRun(t, s, child, func(v *Snapshot) { v.Actions[0].Status = "result_ready" })
			direct, nodes = treeRows(t, s, root)
			if len(direct) != 1 || !slices.Contains(direct[0].Tools, "worker_wait") || len(nodes) != 2 || !nodes[0].Available || nodes[0].WaitingForWorkers {
				t.Fatalf("ready result changed direct tools or retained wait: %+v %+v", direct, nodes)
			}
			other, err := NewStore(s.root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := other.Close(); err != nil {
					t.Error(err)
				}
			})
			updateTreeRun(t, other, child, func(v *Snapshot) {
				v.WorkerMessages = append(v.WorkerMessages, WorkerMessage{ID: "resolved", Kind: "resolved", From: "parent", To: "w", ReplyTo: "help", Delivered: true})
			})
			updateTreeRun(t, other, leaf, func(v *Snapshot) { v.Run.Status = StatusCancelled })
			_, nodes = treeRows(t, s, root)
			if nodes[1].Phase != "cancelled" || nodes[1].OpenHelpTotal != 0 || !nodes[1].LastActivityAt.Equal(latest) || !nodes[1].LastProgressAt.Equal(at) {
				t.Fatal("stale external generation or cancellation invented progress")
			}
			updateTreeRun(t, other, leaf, func(v *Snapshot) { v.Run.Status, v.Run.PauseReason = StatusPaused, "waiting_input:private" })
			updateTreeRun(t, other, root, func(v *Snapshot) { v.Workers[0].Status, v.Workers[0].CleanupStatus = "completed", "completed" })
			direct, nodes = treeRows(t, s, root)
			if len(direct) != 0 || len(nodes) != 2 || !nodes[1].WaitingForInput {
				t.Fatalf("settled branch hidden or direct list expanded: %+v %+v", direct, nodes)
			}
			updateTreeRun(t, other, leaf, func(v *Snapshot) { v.Run.Status, v.Run.PauseReason = StatusRunning, "" })
			_, nodes = treeRows(t, s, root)
			if nodes[1].Phase != "model" || nodes[1].WaitingForInput {
				t.Fatal("resumed source retained its old phase")
			}
			updateTreeRun(t, other, child, func(v *Snapshot) { v.Run.Deleted = true })
			_, nodes = treeRows(t, s, root)
			if len(nodes) != 1 || nodes[0].Available || nodes[0].WorkerTreeProgress != nil || nodes[0].Phase != "unavailable" {
				t.Fatalf("expanded through deleted parent: %+v", nodes)
			}
		})
	}
}

func TestWorkerTreeOwnershipAndCancellation(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			s, root, child, leaf := progressTreeFixture(t, backend)
			for _, mismatch := range []string{"parent", "task", "worker", "source"} {
				updateTreeRun(t, s, child, func(v *Snapshot) {
					v.Run.ParentRunID, v.Run.ParentTaskID = root, "t"
					v.WorkerContext = &WorkerContext{ParentRunID: root, TaskID: "t", WorkerID: "w", RunID: child}
					switch mismatch {
					case "parent":
						v.Run.ParentRunID = "elsewhere"
					case "task":
						v.Run.ParentTaskID = "elsewhere"
					case "worker":
						v.WorkerContext.WorkerID = "elsewhere"
					case "source":
						v.WorkerContext.RunID = "elsewhere"
					}
				})
				_, rows := treeRows(t, s, root)
				if len(rows) != 1 || rows[0].Available || rows[0].WorkerTreeProgress != nil || s.workerActivities[leaf] != nil {
					t.Fatalf("%s mismatch traversed: %+v", mismatch, rows)
				}
			}
			updateTreeRun(t, s, child, func(v *Snapshot) {
				v.WorkerContext = nil // Existing historical registrations remain usable.
				v.Workers = append(v.Workers, AgentWorker{ID: "cycle", RunID: root, TaskID: "t"})
			})
			p, err := s.ActivityWorkspace(root)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			visits := 0
			err = s.walkWorkerTree(ctx, root, p.Snapshot.Workers, func(n WorkerTreeNode) { visits++; cancel() })
			if !errors.Is(err, context.Canceled) || visits != 1 || s.workerActivities[leaf] != nil {
				t.Fatalf("walk continued after cancellation: %v visits=%d", err, visits)
			}
			p.Snapshot.Workers = append([]AgentWorker{{ID: "bad", TaskID: "t", RunID: leaf}}, p.Snapshot.Workers...)
			_, rows, err := s.ActivityWorkerTreeContext(context.Background(), p)
			if err != nil || len(rows) != 3 || rows[0].Available || !rows[2].Available || rows[2].ParentRunID != child {
				t.Fatalf("bad alias masked valid source or followed cycle: %+v %v", rows, err)
			}
		})
	}
}

func TestWorkerTreeWaitingForWorkers(t *testing.T) {
	for _, tc := range []struct {
		run  Status
		call string
		want bool
	}{
		{StatusRunning, "started", true},
		{StatusRunning, "running", true},
		{StatusWaitingTool, "waiting_tool", true},
		{StatusWaitingTool, "result_ready", false},
		{StatusRunning, "completed", false},
		{StatusPaused, "running", false},
		{StatusCancelled, "started", false},
	} {
		t.Run(string(tc.run)+"/"+tc.call, func(t *testing.T) {
			v := Snapshot{Run: Run{Status: tc.run}, Actions: []Action{{Name: "worker_wait", Status: tc.call}}}
			for i := 0; i < 21; i++ {
				v.Actions = append(v.Actions, Action{Name: "other", Status: "running"})
			}
			cached := &workerActivityCache{row: projectWorkerActivity(v), tree: &workerTreeHeader{}}
			if got := cached.progress(workerTreeEdge{}).WaitingForWorkers; got != tc.want {
				t.Fatalf("waiting=%v want %v", got, tc.want)
			}
			if tc.call == "result_ready" && !slices.Contains(cached.row.Tools, "worker_wait") {
				t.Fatal("legacy direct tools lost a pending result")
			}
		})
	}
}

func TestWorkerTreeResultReadyPhase(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, tc := range []struct {
			name   string
			status Status
			calls  []string
			want   string
			wait   bool
		}{
			{"ready_only", StatusRunning, []string{"result_ready"}, "result_ready", false},
			{"ready_waiting_tool_run", StatusWaitingTool, []string{"result_ready"}, "result_ready", false},
			{"mixed_started", StatusRunning, []string{"started", "result_ready"}, "tool", true},
			{"mixed_running", StatusRunning, []string{"running", "result_ready"}, "tool", true},
			{"mixed_waiting_tool", StatusWaitingTool, []string{"waiting_tool", "result_ready"}, "tool", true},
			{"paused_ready", StatusPaused, []string{"result_ready"}, "paused", false},
			{"cancelled_ready", StatusCancelled, []string{"result_ready"}, "cancelled", false},
		} {
			t.Run(backend+"/"+tc.name, func(t *testing.T) {
				s, root, child, _ := progressTreeFixture(t, backend)
				updateTreeRun(t, s, child, func(v *Snapshot) {
					v.Run.Status = tc.status
					for _, status := range tc.calls {
						v.Actions = append(v.Actions, Action{Name: "worker_wait", Status: status})
					}
					// The pending model request must not hide a queued tool result.
					v.Requests = []ModelRequest{{ID: "pending"}}
					// More than the bounded call preview: phase reads the full action census.
					for i := 0; i < 21; i++ {
						v.Actions = append(v.Actions, Action{Name: "other", Status: "result_ready"})
					}
				})
				direct, rows := treeRows(t, s, root)
				if len(rows) == 0 || rows[0].Phase != tc.want || rows[0].WaitingForWorkers != tc.wait {
					t.Fatalf("tree phase=%+v", rows)
				}
				oldPhase := string(tc.status)
				if tc.status == StatusRunning || tc.status == StatusWaitingTool {
					oldPhase = "tool"
				}
				if len(direct) != 1 || direct[0].Phase != oldPhase || oldPhase == "tool" && !slices.Contains(direct[0].Tools, "worker_wait") {
					t.Fatalf("legacy direct contract changed: %+v", direct)
				}
			})
		}
	}
}
