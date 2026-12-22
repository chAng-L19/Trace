package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"trace/internal/textutil"
	"trace/internal/worker"
)

// WorkerActivity is a read-only display projection. No token/lease heartbeat
// counts as a result, and silence never changes execution or cleanup state.
type WorkerActivity struct {
	treePhase              string
	lastActivityAt         time.Time
	waitingForWorkers      bool
	Calls                  []WorkerCallActivity `json:"calls,omitempty"`
	CallTotal              int                  `json:"call_total,omitempty"`
	WorkerID               string               `json:"worker_id"`
	RunID                  string               `json:"run_id"`
	Available              bool                 `json:"available"`
	RunStatus              Status               `json:"run_status,omitempty"`
	Phase                  string               `json:"phase"`
	RequestID              string               `json:"request_id,omitempty"`
	Tools                  []string             `json:"tools,omitempty"`
	LastModelResponse      time.Time            `json:"last_model_response,omitempty"`
	LastToolResult         time.Time            `json:"last_tool_result,omitempty"`
	CleanupStatus          string               `json:"cleanup_status"`
	BudgetRemainingSeconds *int64               `json:"budget_remaining_seconds,omitempty"`
	PendingMessages        int                  `json:"pending_messages"`
	OpenHelpIDs            []string             `json:"open_help_ids,omitempty"`
	OpenHelpTotal          int                  `json:"open_help_total"`
}

func (s *Store) WorkerActivities(parent Snapshot) []WorkerActivity {
	return s.collectWorkerActivities(context.Background(), parent, nil)
}

// ActivityWorkerActivities retains full-inbox counts from the semantic view,
// although the visible message bodies are only a bounded history window.
func (s *Store) ActivityWorkerActivities(p ActivityProjection) []WorkerActivity {
	return s.ActivityWorkerActivitiesContext(context.Background(), p)
}

func (s *Store) ActivityWorkerActivitiesContext(ctx context.Context, p ActivityProjection) []WorkerActivity {
	return s.collectWorkerActivities(ctx, p.Snapshot, p.WorkerInbox)
}

func (s *Store) collectWorkerActivities(ctx context.Context, parent Snapshot, inbox map[string]activityWorkerInbox) []WorkerActivity {
	out := make([]WorkerActivity, 0, len(parent.Workers))
	var helps []WorkerHelp
	if inbox == nil {
		helps = WorkerHelps(parent.WorkerMessages)
	}
	for _, worker := range parent.Workers {
		if ctx.Err() != nil {
			return out
		}
		cached, err := s.workerActivityContext(ctx, worker.RunID)
		if err != nil || !cached.belongsTo(parent.Run.ID, worker.TaskID) {
			cached = nil
		}
		row := directWorkerActivity(worker, cached, inbox[worker.ID])
		if inbox != nil {
			out = append(out, row)
			continue
		}
		for _, m := range parent.WorkerMessages {
			if m.To == worker.ID && !m.Delivered {
				row.PendingMessages++
			}
		}
		for _, h := range helps {
			if h.ResolutionID == "" && (h.Message.From == worker.ID || h.Message.To == worker.ID) {
				row.OpenHelpIDs = append(row.OpenHelpIDs, h.Message.ID)
			}
		}
		row.OpenHelpTotal = len(row.OpenHelpIDs)
		out = append(out, row)
	}
	return out
}

func (c *workerActivityCache) belongsTo(parentID, taskID string) bool {
	return !c.deleted && c.parentID == parentID && c.taskID == taskID
}

// Parent inbox and cleanup may change without a child generation change.
func directWorkerActivity(worker AgentWorker, cached *workerActivityCache, counts activityWorkerInbox) WorkerActivity {
	row := WorkerActivity{Phase: "unavailable"}
	if cached != nil {
		row = cached.row
		row.Tools = append([]string(nil), cached.row.Tools...)
		row.Calls = append([]WorkerCallActivity(nil), cached.row.Calls...)
		if cached.maxSeconds > 0 {
			run := Run{Budget: Budget{MaxSeconds: cached.maxSeconds}, ElapsedMillis: cached.elapsedMillis, BudgetActiveSince: cached.activeSince}
			remaining := max(int64(0), remainingBudget(&Snapshot{Run: run}).Milliseconds()/1000)
			row.BudgetRemainingSeconds = &remaining
		}
	}
	row.WorkerID, row.RunID, row.CleanupStatus = worker.ID, worker.RunID, worker.CleanupStatus
	row.PendingMessages = counts.PendingMessages
	row.OpenHelpTotal = counts.OpenHelpTotal
	row.OpenHelpIDs = append([]string(nil), counts.OpenHelpIDs...)
	return row
}

// Bounded display-only cache. Retain neither canonical snapshots nor event
// arrays; file replacement invalidates each entry, including external writers.
const workerActivityCacheLimit = 128

type workerActivityCache struct {
	info                      os.FileInfo
	state, runHash            [sha256.Size]byte
	tree                      *workerTreeHeader
	parentID, taskID          string
	deleted                   bool
	maxSeconds, elapsedMillis int64
	activeSince               time.Time
	row                       WorkerActivity
}

type workerActionHeader struct {
	CallID                string    `json:"call_id"`
	RequestID             string    `json:"request_id"`
	Name                  string    `json:"name"`
	Status                string    `json:"status"`
	StartedAt             time.Time `json:"started_at"`
	FinishedAt            time.Time `json:"finished_at"`
	TimeoutSeconds        int       `json:"timeout_seconds"`
	Adapter               string    `json:"adapter,omitempty"`
	ResourceCleanupStatus string    `json:"resource_cleanup_status,omitempty"`
	ResourceCleanupError  string    `json:"resource_cleanup_error,omitempty"`
	Result                *struct {
		WorkerStatus           string          `json:"worker_status"`
		WorkerOutcomeUncertain bool            `json:"worker_outcome_uncertain"`
		OutcomeUncertain       bool            `json:"outcome_uncertain"`
		WorkerCleanupError     string          `json:"worker_cleanup_error"`
		Diagnostic             *ToolDiagnostic `json:"diagnostic,omitempty"`
		Artifacts              []struct {
			Kind string `json:"kind"`
		} `json:"artifacts,omitempty"`
	} `json:"result"`
}

func (s *Store) workerActivityContext(ctx context.Context, id string) (*workerActivityCache, error) {
	// Share the display admission gate with parent reads; expanding a Worker
	// must not allocate a second large SQL state beside a cold parent scan.
	if err := s.lockDisplayRead(ctx); err != nil {
		return nil, err
	}
	defer s.activityReadMu.Unlock()
	// The same bounded cache serves expanded activity and the tree. SQLite
	// telemetry can change the current run independently of semantic state.
	s.workerActivityMu.Lock()
	defer s.workerActivityMu.Unlock()
	if s.sqlite {
		tx, run, key, err := s.indexedSQLiteTransaction(ctx, id)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		runHash := sha256.Sum256(run)
		if cached := s.workerActivities[id]; cached != nil && cached.state == key.state && cached.runHash == runHash {
			return cached, nil
		}
		index, _, err := readSQLiteDisplayIndex(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		index.Fields["run"] = run
		return s.cacheWorkerActivity(id, index, &workerActivityCache{state: key.state, runHash: runHash})
	}
	if id == "" || strings.ContainsAny(id, `/\`) || id == "." || id == ".." {
		return nil, os.ErrNotExist
	}
	info, err := os.Stat(filepath.Join(s.root, id+".json"))
	if err != nil {
		delete(s.workerActivities, id)
		return nil, err
	}
	if cached := s.workerActivities[id]; cached != nil && sameGeneration(cached.info, info) {
		return cached, nil
	}
	f, err := os.Open(filepath.Join(s.root, id+".json"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return nil, err
	}
	index, _, err := s.jsonDisplayIndex(ctx, id, f, false)
	if err != nil {
		return nil, err
	}
	return s.cacheWorkerActivity(id, index, &workerActivityCache{info: info})
}

func (s *Store) cacheWorkerActivity(id string, index *displayRecordIndex, cached *workerActivityCache) (*workerActivityCache, error) {
	child, row, err := projectWorkerActivityFields(index.Fields)
	if err != nil {
		return nil, err
	}
	if child.ID != id {
		return nil, os.ErrNotExist
	}
	cached.parentID, cached.taskID, cached.deleted = child.ParentRunID, child.ParentTaskID, child.Deleted
	cached.maxSeconds, cached.elapsedMillis, cached.activeSince = child.Budget.MaxSeconds, child.ElapsedMillis, child.BudgetActiveSince
	cached.row = row
	// Missing tree-only metadata must not break legacy direct activity.
	cached.tree = projectWorkerTreeHeader(index, child)
	if s.workerActivities == nil {
		s.workerActivities = map[string]*workerActivityCache{}
	}
	if len(s.workerActivities) >= workerActivityCacheLimit && s.workerActivities[id] == nil {
		for key := range s.workerActivities {
			delete(s.workerActivities, key)
			break
		}
	}
	s.workerActivities[id] = cached
	return cached, nil
}

// Decode only source identities and lifecycle headers. In particular, old
// model context, response text and tool streams never materialize here.
func projectWorkerActivityFields(fields map[string]json.RawMessage) (Run, WorkerActivity, error) {
	var child Snapshot
	if err := json.Unmarshal(fields["run"], &child.Run); err != nil {
		return Run{}, WorkerActivity{}, err
	}
	var hasReady bool
	for _, name := range []string{"requests", "responses", "actions"} {
		rows, err := activityArray(fields, name)
		if err != nil {
			return Run{}, WorkerActivity{}, err
		}
		for _, raw := range rows {
			switch name {
			case "requests":
				var h struct {
					ID        string    `json:"id"`
					Purpose   string    `json:"purpose"`
					CreatedAt time.Time `json:"created_at"`
				}
				if err = json.Unmarshal(raw, &h); err != nil {
					return Run{}, WorkerActivity{}, err
				}
				child.Requests = append(child.Requests, ModelRequest{ID: h.ID, Purpose: h.Purpose, CreatedAt: h.CreatedAt})
			case "responses":
				var h struct {
					RequestID string    `json:"request_id"`
					CreatedAt time.Time `json:"created_at"`
				}
				if err = json.Unmarshal(raw, &h); err != nil {
					return Run{}, WorkerActivity{}, err
				}
				child.Responses = append(child.Responses, ResponseRecord{RequestID: h.RequestID, CreatedAt: h.CreatedAt})
			case "actions":
				var h workerActionHeader
				if err = json.Unmarshal(raw, &h); err != nil {
					return Run{}, WorkerActivity{}, err
				}
				action := Action{CallID: h.CallID, RequestID: h.RequestID, Name: h.Name, Status: h.Status, StartedAt: h.StartedAt, FinishedAt: h.FinishedAt, TimeoutSeconds: h.TimeoutSeconds}
				if h.Result != nil {
					action.Result = &ToolResult{WorkerStatus: worker.Status(h.Result.WorkerStatus), WorkerOutcomeUncertain: h.Result.WorkerOutcomeUncertain, OutcomeUncertain: h.Result.OutcomeUncertain, WorkerCleanupError: h.Result.WorkerCleanupError, Diagnostic: h.Result.Diagnostic}
				}
				child.Actions = append(child.Actions, action)
				hasReady = hasReady || action.Status == "result_ready"
			}
		}
	}
	if hasReady && (child.Run.Status == StatusRunning || child.Run.Status == StatusWaitingTool) {
		rows, err := activityArray(fields, "messages")
		if err != nil {
			return Run{}, WorkerActivity{}, err
		}
		for _, raw := range rows {
			var h activityMessage
			if err := json.Unmarshal(raw, &h); err != nil {
				return Run{}, WorkerActivity{}, err
			}
			if h.Role != "tool" && (h.Role != "assistant" || len(h.ToolCalls) == 0) {
				continue
			}
			m := Message{ID: h.ID, Role: h.Role, RequestID: h.RequestID, ToolCallID: h.ToolCallID}
			for _, call := range h.ToolCalls {
				m.ToolCalls = append(m.ToolCalls, ToolCall{ID: call.ID})
			}
			child.Messages = append(child.Messages, m)
		}
	}
	return child.Run, projectWorkerActivity(child), nil
}

// Recovery can close the model-facing call without changing its historical
// result_ready action. A reused call ID must also belong to the current request.
func workerTreeResultPending(child *Snapshot) bool {
	batch := latestToolBatchIndex(child)
	requestID := currentRequestID(child)
	var pending map[string]ToolCall
	if batch >= 0 {
		if owner := child.Messages[batch].RequestID; owner != "" && owner != requestID {
			return false
		}
		pending = pendingToolCalls(&Snapshot{Messages: child.Messages[batch:]})
	}
	for _, action := range child.Actions {
		if action.Status != "result_ready" {
			continue
		}
		// Preserve action-only ledgers that predate batch declarations.
		if batch < 0 && (action.RequestID == "" || action.RequestID == requestID) {
			return true
		}
		if _, ok := pending[action.CallID]; ok && actionRequestMatchesCurrent(child, action) {
			return true
		}
	}
	return false
}

func projectWorkerActivity(child Snapshot) WorkerActivity {
	run := child.Run
	row := WorkerActivity{Available: true, RunStatus: run.Status, Phase: string(run.Status)}
	row.Calls, row.CallTotal = projectToolActivity(child.Actions)
	for _, request := range child.Requests {
		if request.CreatedAt.After(row.lastActivityAt) {
			row.lastActivityAt = request.CreatedAt
		}
	}
	settled := map[string]bool{}
	for _, response := range child.Responses {
		settled[response.RequestID] = true
		if response.CreatedAt.After(row.LastModelResponse) {
			row.LastModelResponse = response.CreatedAt
		}
	}
	active := run.Status == StatusRunning || run.Status == StatusWaitingTool
	if active && len(child.Requests) > 0 && !settled[child.Requests[len(child.Requests)-1].ID] {
		row.Phase, row.RequestID = "model", child.Requests[len(child.Requests)-1].ID
	}
	inFlightAction := false
	for _, action := range child.Actions {
		if action.StartedAt.After(row.lastActivityAt) {
			row.lastActivityAt = action.StartedAt
		}
		if action.FinishedAt.After(row.LastToolResult) {
			row.LastToolResult = action.FinishedAt
		}
		inFlight := action.Status == "started" || action.Status == "running" || action.Status == "waiting_tool"
		inFlightAction = inFlightAction || inFlight
		if active && (inFlight || action.Status == "result_ready") {
			row.Tools = append(row.Tools, action.Name)
		}
		// The legacy tool list includes results awaiting commit; the bounded
		// call preview can also omit an older wait that is still in flight.
		if active && inFlight && action.Name == "worker_wait" {
			row.waitingForWorkers = true
		}
	}
	if row.LastModelResponse.After(row.lastActivityAt) {
		row.lastActivityAt = row.LastModelResponse
	}
	if row.LastToolResult.After(row.lastActivityAt) {
		row.lastActivityAt = row.LastToolResult
	}
	// The direct panel lists historical ready results too. Keep the tree's
	// model/run phase unless there is real work in flight or awaiting emission.
	row.treePhase = row.Phase
	if len(row.Tools) > 0 {
		row.Phase = "tool"
		if inFlightAction {
			row.treePhase = "tool"
		} else if workerTreeResultPending(&child) {
			row.treePhase = "result_ready"
		}
	}
	return row
}

func (a *Agent) compactWorkerActivity(s Snapshot) map[string]any {
	state := compactWorkerState(s)
	s.Workers = currentWorkerView(s.Workers)
	activity := a.store.WorkerActivities(s)
	for i := range activity {
		activity[i].OpenHelpIDs = activity[i].OpenHelpIDs[:min(len(activity[i].OpenHelpIDs), workerViewLimit)]
	}
	state["worker_activity"] = activity
	return state
}

// A wait receipt describes current scheduling and unread observations. The full
// plan, inbox and child ledgers stay available through their existing readers.
type workerWaitWorker struct {
	ID            string `json:"id"`
	TaskID        string `json:"task_id"`
	RunID         string `json:"run_id"`
	Visit         uint64 `json:"visit,omitempty"`
	Status        string `json:"status"`
	CleanupStatus string `json:"cleanup_status"`
	Error         string `json:"error,omitempty"`
}

type workerWaitMessage struct {
	ID        string `json:"id"`
	From      string `json:"from"`
	Kind      string `json:"kind,omitempty"`
	ReplyTo   string `json:"reply_to,omitempty"`
	Content   string `json:"content"`
	Truncated bool   `json:"truncated,omitempty"`
}

func (a *Agent) compactWorkerWait(ctx context.Context, s Snapshot, reason string) (map[string]any, error) {
	baseline, hasBaseline := ctx.Value(workerObservationBaselineKey{}).(workerObservationBaseline)
	shortText := func(text string) string {
		return textutil.TruncateUTF8(a.redactConfiguredSecrets(text), 160)
	}
	messages := []workerWaitMessage{}
	pendingTotal := 0
	changed := map[string]bool{}
	for _, message := range s.WorkerMessages {
		if message.Delivered {
			continue
		}
		pendingTotal++
		if message.To != "parent" {
			continue
		}
		changed[message.From] = true
		if len(messages) < workerViewLimit {
			content := shortText(message.Content)
			messages = append(messages, workerWaitMessage{ID: message.ID, From: message.From, Kind: message.Kind, ReplyTo: message.ReplyTo, Content: content, Truncated: content != message.Content})
		}
	}
	workers := []workerWaitWorker{}
	for _, w := range s.Workers {
		_, wasRunning := baseline.observations[w.ID]
		if w.Status != "running" && w.Status != "uncertain" && w.CleanupStatus == "completed" && !wasRunning && !changed[w.ID] {
			continue
		}
		workers = append(workers, workerWaitWorker{ID: w.ID, TaskID: w.TaskID, RunID: w.RunID, Visit: w.Visit, Status: w.Status, CleanupStatus: w.CleanupStatus, Error: shortText(w.Error)})
	}
	observations, err := a.runningWorkerObservations(ctx, s.Run.ID)
	if err != nil {
		return nil, err
	}
	unread := []WorkerObservation{}
	for _, row := range observations {
		if previous, ok := baseline.observations[row.WorkerID]; hasBaseline && ok && previous == workerObservationFingerprint(row) {
			continue
		}
		row.MilestoneHash = ""
		row.Error = shortText(row.Error)
		if row.LatestEvidence != nil {
			preview := *row.LatestEvidence
			preview.Summary = shortText(preview.Summary)
			preview.Truncated = preview.Truncated || preview.Summary != row.LatestEvidence.Summary
			row.LatestEvidence = &preview
		}
		if row.LatestAction != nil {
			if row.LatestEvidence != nil && row.LatestAction.RequestID == row.LatestEvidence.RequestID && row.LatestAction.CallID == row.LatestEvidence.CallID && !row.LatestAction.OutcomeUncertain {
				row.LatestAction = nil
			} else {
				preview := *row.LatestAction
				preview.Summary = shortText(preview.Summary)
				preview.Truncated = preview.Truncated || preview.Summary != row.LatestAction.Summary
				row.LatestAction = &preview
			}
		}
		if row.Checkpoint != nil {
			preview := *row.Checkpoint
			preview.Summary, preview.Progress, preview.NextAction = shortText(preview.Summary), shortText(preview.Progress), shortText(preview.NextAction)
			preview.EvidenceIDs = preview.EvidenceIDs[:min(3, len(preview.EvidenceIDs))]
			preview.Truncated = preview.Truncated || preview.Summary != row.Checkpoint.Summary || preview.Progress != row.Checkpoint.Progress || preview.NextAction != row.Checkpoint.NextAction || len(preview.EvidenceIDs) != len(row.Checkpoint.EvidenceIDs)
			row.Checkpoint = &preview
		}
		unread = append(unread, row)
	}
	return map[string]any{"wait_reason": reason, "run_id": s.Run.ID, "status": s.Run.Status, "running_children": runningChildCount(s.Workers), "worker_total": len(s.Workers), "workers": workers, "messages": messages, "pending_message_total": pendingTotal, "saved_observations": unread, "history_tool": "worker_history"}, nil
}
