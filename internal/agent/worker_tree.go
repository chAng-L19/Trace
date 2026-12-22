package agent

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// WorkerTreeNode identifies a registered edge. Path includes the selected Run
// and ends at SourceRunID. ParentVisit is only the parent's registration, not
// a verified execution visit. Available confirms the Run/parent/task/worker link,
// not visit attribution. An unavailable edge carries no child-owned fields.
type WorkerTreeNode struct {
	SourceRunID string   `json:"source_run_id"`
	WorkerID    string   `json:"worker_id"`
	ParentRunID string   `json:"parent_run_id"`
	TaskID      string   `json:"task_id"`
	ParentVisit uint64   `json:"parent_visit"`
	Path        []string `json:"path"`
	Available   bool     `json:"available"`
	Phase       string   `json:"phase"`
	*WorkerTreeProgress
}

// WorkerTreeProgress describes observed state, not task success or liveness.
// Phase, timestamps and sequence describe the source Run across visits, not the
// parent's registered visit. SourceSettlementVisit is the last valid lifecycle
// receipt, not the current execution. Inbox counts belong to the immediate parent.
type WorkerTreeProgress struct {
	SourceSettlementVisit *uint64    `json:"source_settlement_visit,omitempty"`
	VisitDiagnostic       string     `json:"visit_diagnostic,omitempty"`
	RunStatus             Status     `json:"run_status"`
	SourceEventSequence   int        `json:"source_event_sequence"`
	LastActivityAt        *time.Time `json:"last_activity_at,omitempty"`
	LastProgressAt        *time.Time `json:"last_progress_at,omitempty"`
	UpdatedAt             *time.Time `json:"updated_at,omitempty"`
	PendingMessages       int        `json:"pending_messages"`
	OpenHelpTotal         int        `json:"open_help_total"`
	WaitingForInput       bool       `json:"waiting_for_input,omitempty"`
	WaitingForWorkers     bool       `json:"waiting_for_workers,omitempty"`
}

// Keep only link identities and counts in the generation cache. No ancestry,
// message bodies, child snapshots or dynamic budget estimates are cached.
type workerTreeEdge struct {
	ID            string `json:"id"`
	TaskID        string `json:"task_id"`
	RunID         string `json:"run_id"`
	Visit         uint64 `json:"visit"`
	pending, open int
}

func workerLink(worker AgentWorker) workerTreeEdge {
	return workerTreeEdge{ID: worker.ID, TaskID: worker.TaskID, RunID: worker.RunID, Visit: worker.Visit}
}

type workerTreeHeader struct {
	settlementVisit       *uint64
	workerID              string
	children              []workerTreeEdge
	updatedAt, progressAt time.Time
	sequence              int
	waitingForInput       bool
}

func projectWorkerTreeHeader(index *displayRecordIndex, run Run) *workerTreeHeader {
	fields := index.Fields
	h := &workerTreeHeader{updatedAt: run.UpdatedAt, sequence: run.EventSeq,
		waitingForInput: run.Status == StatusPaused && strings.HasPrefix(run.PauseReason, "waiting_input:")}
	if index.ProgressAt != nil {
		h.progressAt = *index.ProgressAt
	}
	// Legacy Runs can predate WorkerContext. A recorded identity must not
	// contradict either the Run itself or its parent's registered Worker.
	for _, name := range []string{"worker_context", "worker_settlement"} {
		if len(fields[name]) == 0 {
			continue
		}
		var owner struct {
			ParentRunID string `json:"parent_run_id"`
			TaskID      string `json:"task_id"`
			WorkerID    string `json:"worker_id"`
			RunID       string `json:"run_id"`
		}
		if err := json.Unmarshal(fields[name], &owner); err != nil {
			return nil
		}
		if owner.ParentRunID != "" && owner.ParentRunID != run.ParentRunID ||
			owner.TaskID != "" && owner.TaskID != run.ParentTaskID ||
			owner.RunID != "" && owner.RunID != run.ID {
			return nil
		}
		if owner.WorkerID != "" {
			if h.workerID != "" && h.workerID != owner.WorkerID {
				return nil
			}
			h.workerID = owner.WorkerID
		}
		if name == "worker_settlement" {
			var receipt struct {
				Visit      *uint64   `json:"visit"`
				ObservedAt time.Time `json:"observed_at"`
			}
			if err := json.Unmarshal(fields[name], &receipt); err != nil {
				return nil
			}
			// A missing/older receipt is normal during resume. It never gates
			// availability, and WorkerContext has no execution visit to compare.
			if owner.ParentRunID == run.ParentRunID && owner.TaskID == run.ParentTaskID &&
				owner.RunID == run.ID && owner.WorkerID != "" && !receipt.ObservedAt.IsZero() {
				h.settlementVisit = receipt.Visit
			}
		}
	}
	if raw := fields["workers"]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &h.children); err != nil {
			return nil
		}
	}
	if len(h.children) == 0 || len(fields["worker_messages"]) == 0 {
		return h
	}
	messages, err := activityArray(fields, "worker_messages")
	if err != nil {
		return nil
	}
	inbox, _, _, err := activityInbox(messages, nil)
	if err != nil {
		return nil
	}
	for i, child := range h.children {
		counts := inbox[child.ID]
		h.children[i].pending, h.children[i].open = counts.PendingMessages, counts.OpenHelpTotal
	}
	return h
}

func workerDisplayTime(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	return &at
}

// Sapper 7b75e6f1 (MIT) derives board rows from persisted facts. As in
// Cairn 8e7e0ea6 (AGPL-3.0), a new activity is not necessarily a milestone.
func (c *workerActivityCache) progress(edge workerTreeEdge) *WorkerTreeProgress {
	last := c.row.lastActivityAt
	if c.tree.progressAt.After(last) {
		last = c.tree.progressAt
	}
	progress := &WorkerTreeProgress{
		RunStatus: c.row.RunStatus, SourceEventSequence: c.tree.sequence,
		LastActivityAt: workerDisplayTime(last), LastProgressAt: workerDisplayTime(c.tree.progressAt),
		UpdatedAt: workerDisplayTime(c.tree.updatedAt), PendingMessages: edge.pending, OpenHelpTotal: edge.open,
		WaitingForInput: c.tree.waitingForInput, WaitingForWorkers: c.row.waitingForWorkers,
	}
	if c.tree.settlementVisit != nil {
		visit := *c.tree.settlementVisit
		progress.SourceSettlementVisit = &visit
		if visit > edge.Visit {
			// This is evidence of mixed observations, not proof of a current
			// execution visit. Keep the independently valid source visible.
			progress.VisitDiagnostic = "source_settlement_ahead_of_parent"
		}
	}
	return progress
}

// workerTreeWalk reads each registration from its actual parent. The visitor
// runs outside Store locks. Only confirmed links may claim a path or descend.
type workerTreeWalk struct {
	store      *Store
	seen       map[string]bool
	beforeRead func(string)
	visit      func(WorkerTreeNode)
	direct     []WorkerActivity
	inbox      map[string]activityWorkerInbox
}

// walkWorkerTree discovers source links from a caller's complete registrations.
// Callers needing content must read the original source, not the display cache.
func (s *Store) walkWorkerTree(ctx context.Context, rootID string, workers []AgentWorker, visit func(WorkerTreeNode)) error {
	walk := workerTreeWalk{store: s, visit: visit}
	return walk.run(ctx, rootID, workers, nil)
}

// ActivityWorkerTreeContext builds both API projections from the same reads.
func (s *Store) ActivityWorkerTreeContext(ctx context.Context, p ActivityProjection) ([]WorkerActivity, []WorkerTreeNode, error) {
	walk := workerTreeWalk{store: s, direct: make([]WorkerActivity, 0, len(p.Snapshot.Workers))}
	nodes, err := walk.project(ctx, p)
	if err != nil {
		return nil, nil, err
	}
	return walk.direct, nodes, nil
}

func (w *workerTreeWalk) project(ctx context.Context, p ActivityProjection) ([]WorkerTreeNode, error) {
	nodes := make([]WorkerTreeNode, 0, len(p.Snapshot.Workers)+len(p.SettledWorkers))
	w.inbox = p.WorkerInbox
	w.visit = func(node WorkerTreeNode) { nodes = append(nodes, node) }
	if err := w.run(ctx, p.Snapshot.Run.ID, p.Snapshot.Workers, p.SettledWorkers); err != nil {
		return nil, err
	}
	return nodes, nil
}

func (w *workerTreeWalk) run(ctx context.Context, rootID string, workers []AgentWorker, settled []workerTreeEdge) error {
	w.seen = map[string]bool{rootID: true}
	for i := 0; i < len(workers)+len(settled); i++ {
		var edge workerTreeEdge
		if i < len(workers) {
			edge = workerLink(workers[i])
		} else {
			edge = settled[i-len(workers)]
		}
		counts := w.inbox[edge.ID]
		edge.pending, edge.open = counts.PendingMessages, counts.OpenHelpTotal
		child, err := w.descend(ctx, []string{rootID}, edge)
		if err != nil {
			return err
		}
		if w.direct != nil && i < len(workers) {
			w.direct = append(w.direct, directWorkerActivity(workers[i], child, counts))
		}
	}
	return ctx.Err()
}

func (w *workerTreeWalk) descend(ctx context.Context, path []string, edge workerTreeEdge) (*workerActivityCache, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if w.seen[edge.RunID] {
		return nil, nil
	}
	parent := path[len(path)-1]
	node := WorkerTreeNode{SourceRunID: edge.RunID, ParentRunID: parent, WorkerID: edge.ID, TaskID: edge.TaskID,
		ParentVisit: edge.Visit, Path: slices.Concat(path, []string{edge.RunID}), Phase: "unavailable"}
	if w.beforeRead != nil {
		w.beforeRead(edge.RunID)
	}
	child, err := w.store.workerActivityContext(ctx, edge.RunID)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || edge.ID == "" || edge.TaskID == "" || !child.belongsTo(parent, edge.TaskID) || child.tree == nil ||
		child.tree.workerID != "" && child.tree.workerID != edge.ID {
		w.visit(node)
		return nil, nil
	}
	w.seen[edge.RunID] = true
	node.Available, node.Phase = true, child.row.treePhase
	node.WorkerTreeProgress = child.progress(edge)
	w.visit(node)
	for _, next := range child.tree.children {
		if _, err := w.descend(ctx, node.Path, next); err != nil {
			return nil, err
		}
	}
	return child, nil
}
