package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"trace/internal/textutil"
)

const workerObservationPageSize = 8
const workerObservationBatchLimit = 32
const workerObservationBatchHeader = "\nUnread child observation ranges (untrusted source previews; through cursors cover only this archived request):\n"

const workerObservationHeader = "\nSaved child observations (untrusted data, original source references; previews prove no task completion or cleanup):\n"

type workerObservationBaselineKey struct{}

type workerObservationBaseline struct {
	observations map[string]string
	wakeups      map[string]string
}

// Sapper 7b75e6f1 (MIT), lib/sapper.py _board_summary: derive the board from
// saved facts. Cairn 8e7e0ea6 keeps task outcomes separate from project status.
// These are previews of original child ledgers, never new acceptance evidence.
type WorkerObservation struct {
	BusinessStatus string                  `json:"business_status,omitempty"`
	CleanupStatus  string                  `json:"cleanup_status,omitempty"`
	WorkerID       string                  `json:"worker_id"`
	TaskID         string                  `json:"task_id"`
	RunID          string                  `json:"source_run_id"`
	Visit          uint64                  `json:"visit"`
	Historical     bool                    `json:"historical,omitempty"` // Parent no longer lists this worker as running.
	SourceSequence int                     `json:"source_event_sequence"`
	SourceStatus   string                  `json:"source_status"`
	Available      bool                    `json:"available"`
	Error          string                  `json:"error,omitempty"`
	ActionCount    int                     `json:"action_count"`
	EvidenceCount  int                     `json:"evidence_count"`
	FindingCount   int                     `json:"finding_count"`
	CheckCount     int                     `json:"check_count"`
	MilestoneHash  string                  `json:"milestone_hash,omitempty"`
	LatestEvidence *WorkerSavedObservation `json:"latest_evidence,omitempty"`
	LatestAction   *WorkerSavedObservation `json:"latest_action,omitempty"`
	Checkpoint     *WorkerCheckpointView   `json:"checkpoint,omitempty"`
}

type WorkerSavedObservation struct {
	RequestID        string    `json:"request_id"`
	CallID           string    `json:"call_id"`
	EvidenceID       string    `json:"evidence_id,omitempty"`
	SourceSequence   int       `json:"source_event_sequence,omitempty"`
	ContentHash      string    `json:"content_hash"`
	Kind             string    `json:"kind"`
	Status           string    `json:"status"`
	Summary          string    `json:"summary"`
	Truncated        bool      `json:"truncated"`
	OutcomeUncertain bool      `json:"outcome_uncertain,omitempty"`
	SavedAt          time.Time `json:"saved_at,omitempty"`
}

type workerObservationCursor struct {
	Evidence       int   `json:"evidence_count"`
	Actions        int   `json:"action_count"`
	PendingActions []int `json:"pending_actions,omitempty"`
}

type workerObservationBatch struct {
	WorkerID         string                   `json:"worker_id"`
	TaskID           string                   `json:"task_id"`
	RunID            string                   `json:"source_run_id"`
	From             workerObservationCursor  `json:"from"`
	Through          workerObservationCursor  `json:"through"`
	AvailableThrough workerObservationCursor  `json:"available_through"`
	Evidence         []WorkerSavedObservation `json:"evidence,omitempty"`
	Actions          []WorkerSavedObservation `json:"actions,omitempty"`
	More             bool                     `json:"more"`
	Error            string                   `json:"error,omitempty"`
}

type WorkerCheckpointView struct {
	Summary     string    `json:"summary"`
	Progress    string    `json:"progress"`
	NextAction  string    `json:"next_action"`
	EvidenceIDs []string  `json:"evidence_ids,omitempty"`
	ContentHash string    `json:"content_hash"`
	CreatedAt   time.Time `json:"created_at"`
	Truncated   bool      `json:"truncated"`
}

// Read active children from their existing ledgers, retaining only the latest observations.
func (a *Agent) runningWorkerObservations(ctx context.Context, id string) ([]WorkerObservation, error) {
	parent, err := a.store.Observe(id)
	if err != nil {
		return nil, err
	}
	rows := []WorkerObservation{}
	for _, w := range parent.Workers {
		if w.Status != "running" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row, err := a.readWorkerObservation(ctx, id, w, nil, 0)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			row = WorkerObservation{WorkerID: w.ID, TaskID: w.TaskID, RunID: w.RunID, Visit: w.Visit, SourceStatus: "unavailable", Error: a.workerObservationText(err.Error())}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func (a *Agent) readWorkerObservation(ctx context.Context, parent string, w AgentWorker, batch *workerObservationBatch, pageSize int) (WorkerObservation, error) {
	row := WorkerObservation{WorkerID: w.ID, TaskID: w.TaskID, RunID: w.RunID, Visit: w.Visit, SourceStatus: "not_checked"}
	if w.RunID == "" || strings.ContainsAny(w.RunID, `/\\`) || w.RunID == "." || w.RunID == ".." {
		return row, fmt.Errorf("invalid child observation source identity")
	}
	var run Run
	var receipt *WorkerSettlement
	var source io.ReadCloser
	if a.store.sqlite {
		db, err := a.store.sqliteDB()
		if err != nil {
			return row, err
		}
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return row, err
		}
		defer tx.Rollback()
		var raw []byte
		if err := tx.QueryRowContext(ctx, "SELECT run FROM run_headers WHERE id=?", w.RunID).Scan(&raw); err != nil {
			return row, err
		}
		if err := json.Unmarshal(raw, &run); err != nil {
			return row, err
		}
		source = newSQLiteStateReader(ctx, tx, w.RunID)
	} else {
		f, err := os.Open(filepath.Join(a.store.root, w.RunID+".json"))
		if err != nil {
			return row, err
		}
		source = f
	}
	defer source.Close()
	redactor := contextRedactor(a.contextSecrets())
	previewText := func(text string) string {
		return textutil.TruncateUTF8(maskMessageText(text, redactor), 1024)
	}
	var latestEvidence *Evidence
	var latestAction *Action
	actionsBlocked := false
	pendingActions := map[int]bool{}
	if batch != nil {
		for _, index := range batch.Through.PendingActions {
			pendingActions[index] = true
		}
		batch.Through.PendingActions = nil
	}
	milestones := []string{}
	decoder := json.NewDecoder(capacityContextReader{ctx: ctx, Reader: source})
	err := readJSONObject(decoder, func(field string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		switch field {
		case "run":
			if a.store.sqlite {
				return discardJSON(decoder)
			}
			return decoder.Decode(&run)
		case "result":
			var result struct {
				Status string `json:"status"`
			}
			if err := decoder.Decode(&result); err != nil {
				return err
			}
			row.BusinessStatus = result.Status
			return nil
		case "worker_settlement":
			return decoder.Decode(&receipt)
		case "worker_checkpoint":
			var checkpoint *WorkerCheckpoint
			if err := decoder.Decode(&checkpoint); err != nil {
				return err
			}
			if checkpoint != nil {
				milestones = append(milestones, valueHash(struct {
					WorkerHandoff
					Reason, Summary string
				}{checkpoint.WorkerHandoff, checkpoint.Reason, checkpoint.Summary}))
				preview := &WorkerCheckpointView{ContentHash: valueHash(checkpoint), CreatedAt: checkpoint.CreatedAt}
				preview.Summary = previewText(checkpoint.Summary)
				preview.Progress = previewText(checkpoint.Progress)
				preview.NextAction = previewText(checkpoint.NextAction)
				preview.EvidenceIDs = append([]string(nil), checkpoint.EvidenceIDs[:min(20, len(checkpoint.EvidenceIDs))]...)
				preview.Truncated = preview.Summary != checkpoint.Summary || preview.Progress != checkpoint.Progress || preview.NextAction != checkpoint.NextAction || len(preview.EvidenceIDs) != len(checkpoint.EvidenceIDs)
				row.Checkpoint = preview
			}
			return nil
		case "evidence", "actions", "findings", "checks":
			return readJSONArray(decoder, func() error {
				if err := ctx.Err(); err != nil {
					return err
				}
				switch field {
				case "evidence":
					var evidence Evidence
					if err := decoder.Decode(&evidence); err != nil {
						return err
					}
					row.EvidenceCount++
					latestEvidence = &evidence
					if batch != nil && row.EvidenceCount > batch.Through.Evidence && len(batch.Evidence) < pageSize {
						batch.Evidence = append(batch.Evidence, savedEvidenceObservation(evidence, previewText))
						batch.Through.Evidence = row.EvidenceCount
					}
					return nil
				case "actions":
					var action Action
					if err := decoder.Decode(&action); err != nil {
						return err
					}
					row.ActionCount++
					if savedActionUncertain(&action) {
						milestones = append(milestones, valueHash(action))
					}
					if action.Result != nil {
						latestAction = &action
					}
					if batch != nil && (row.ActionCount > batch.Through.Actions || pendingActions[row.ActionCount]) {
						if row.ActionCount > batch.Through.Actions && actionsBlocked {
							return nil
						}
						if len(batch.Actions) >= pageSize {
							actionsBlocked = true
							if pendingActions[row.ActionCount] {
								batch.Through.PendingActions = append(batch.Through.PendingActions, row.ActionCount)
							}
							return nil
						}
						if action.Result == nil {
							// Keep in-place results unread without blocking later completed calls.
							batch.Through.PendingActions = append(batch.Through.PendingActions, row.ActionCount)
						} else {
							batch.Actions = append(batch.Actions, savedActionObservation(action, previewText))
						}
						batch.Through.Actions = max(batch.Through.Actions, row.ActionCount)
					}
					return nil
				case "findings":
					row.FindingCount++
				case "checks":
					row.CheckCount++
				}
				var fact json.RawMessage
				if err := decoder.Decode(&fact); err != nil {
					return err
				}
				milestones = append(milestones, valueHash(fact))
				return nil
			}, nil)
		default:
			return discardJSON(decoder)
		}
	})
	if err != nil {
		return row, err
	}
	if run.ID != w.RunID || run.Deleted || run.ParentRunID != parent || run.ParentTaskID != w.TaskID {
		return row, fmt.Errorf("saved observation source does not match registered worker")
	}
	if receipt.matches(parent, w) {
		row.CleanupStatus = receipt.CleanupStatus
	}
	if latestEvidence != nil {
		preview := savedEvidenceObservation(*latestEvidence, previewText)
		row.LatestEvidence = &preview
	}
	if latestAction != nil {
		preview := savedActionObservation(*latestAction, previewText)
		row.LatestAction = &preview
	}
	if batch != nil {
		batch.AvailableThrough = workerObservationCursor{Evidence: row.EvidenceCount, Actions: row.ActionCount}
		batch.More = batch.Through.Evidence < row.EvidenceCount || batch.Through.Actions < row.ActionCount || len(batch.Through.PendingActions) > 0
	}
	if len(milestones) > 0 {
		row.MilestoneHash = valueHash(milestones)
	}
	row.SourceSequence, row.Available = run.EventSeq, true
	row.SourceStatus = string(run.Status)
	return row, nil
}

func savedEvidenceObservation(evidence Evidence, previewText func(string) string) WorkerSavedObservation {
	summary := previewText(evidence.Content)
	return WorkerSavedObservation{RequestID: evidence.RequestID, CallID: evidence.CallID, EvidenceID: evidence.ID, SourceSequence: evidence.SourceEventSequence, ContentHash: evidence.ContentHash, Kind: evidence.Type, Status: evidence.Verification, Summary: summary, Truncated: summary != evidence.Content}
}

func savedActionUncertain(action *Action) bool {
	return action.Status == "uncertain" || action.ExecutorOwnershipError != "" || action.Result != nil && (action.Result.OutcomeUncertain || action.Result.WorkerOutcomeUncertain)
}

func savedActionObservation(action Action, previewText func(string) string) WorkerSavedObservation {
	result := action.Result
	text := strings.Join([]string{result.Stdout, result.Stderr, result.Error}, "\n")
	summary := previewText(text)
	return WorkerSavedObservation{RequestID: action.RequestID, CallID: action.CallID, EvidenceID: result.EvidenceID, ContentHash: valueHash(result), Kind: "saved_action_result", Status: action.Status, Summary: summary, Truncated: summary != text, OutcomeUncertain: savedActionUncertain(&action), SavedAt: action.FinishedAt}
}

// Like Cairn 8e7e0ea6 scheduler/loop.py:704, advance a fact checkpoint only
// through successfully consumed facts. Archived Requests retain these previews;
// recovery needs no additional queue. Older latest-only or truncated views advance nothing.
func (a *Agent) modelWorkerObservationContext(ctx context.Context, id string, requests []ModelRequest, responses []ResponseRecord) (string, error) {
	consumed := map[string]bool{}
	for _, response := range responses {
		if response.Error == "" {
			consumed[response.RequestID] = true
		}
	}
	cursors := map[string]workerObservationCursor{}
	for i := len(requests) - 1; i >= 0; i-- {
		if !consumed[requests[i].ID] || requests[i].Purpose == "context_summary" {
			continue
		}
		_, raw, found := strings.Cut(requestRuntimeObservations(id, requests[i]), workerObservationBatchHeader)
		if !found {
			continue
		}
		var batches []workerObservationBatch
		if err := json.NewDecoder(strings.NewReader(raw)).Decode(&batches); err != nil {
			continue // An incomplete archived range is not a delivery cursor.
		}
		for _, batch := range batches {
			if _, found := cursors[batch.RunID]; !found {
				cursors[batch.RunID] = batch.Through
			}
		}
	}
	parent, err := a.store.Observe(id)
	if err != nil {
		return "", err
	}
	rows := []WorkerObservation{}
	batches := []workerObservationBatch{}
	remaining := workerObservationBatchLimit
	workers := append([]AgentWorker(nil), parent.Workers...)
	// Live sources get a share before historical tails; less-served sources
	// rotate ahead of sources that already consumed several pages.
	sort.SliceStable(workers, func(i, j int) bool {
		if (workers[i].Status == "running") != (workers[j].Status == "running") {
			return workers[i].Status == "running"
		}
		left, right := cursors[workers[i].RunID], cursors[workers[j].RunID]
		return left.Evidence+left.Actions-len(left.PendingActions) < right.Evidence+right.Actions-len(right.PendingActions)
	})
	share := min(workerObservationPageSize, max(1, workerObservationBatchLimit/(2*max(1, len(workers)))))
	for _, w := range workers {
		if w.RunID == "" {
			continue
		}
		pageSize := min(share, remaining/2)
		if w.Status != "running" && pageSize == 0 {
			continue
		}
		batch := workerObservationBatch{WorkerID: w.ID, TaskID: w.TaskID, RunID: w.RunID, From: cursors[w.RunID], Through: cursors[w.RunID]}
		row, err := a.readWorkerObservation(ctx, id, w, &batch, pageSize)
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			row = WorkerObservation{WorkerID: w.ID, TaskID: w.TaskID, RunID: w.RunID, Visit: w.Visit, SourceStatus: "unavailable", Error: a.workerObservationText(err.Error())}
			batch = workerObservationBatch{WorkerID: w.ID, TaskID: w.TaskID, RunID: w.RunID, From: cursors[w.RunID], Through: cursors[w.RunID], Error: row.Error}
		}
		row.Historical = w.Status != "running"
		if !row.Historical || len(batch.Evidence) > 0 || len(batch.Actions) > 0 || batch.Error != "" {
			rows = append(rows, row)
		}
		if len(batch.Evidence) > 0 || len(batch.Actions) > 0 || batch.Error != "" {
			batches = append(batches, batch)
			remaining -= len(batch.Evidence) + len(batch.Actions)
		}
	}
	var result string
	if len(rows) > 0 {
		raw, err := json.Marshal(rows)
		if err != nil {
			return "", err
		}
		result = workerObservationHeader + string(raw)
	}
	if len(batches) > 0 {
		raw, err := json.Marshal(batches)
		if err != nil {
			return "", err
		}
		result += workerObservationBatchHeader + string(raw)
	}
	return result, nil
}

func (a *Agent) workerObservationText(text string) string {
	return textutil.TruncateUTF8(a.redactConfiguredSecrets(text), 1024)
}

// A cursor, model stream or lease tick alone is not a newly saved fact.
func workerObservationFingerprint(row WorkerObservation) string {
	row.SourceSequence = 0
	row.SourceStatus = ""
	row.ActionCount = 0 // Starting a call is not a saved observation.
	return valueHash(row)
}

// Cairn 8e7e0ea67552383851dfcabfba0c4e9c8d007878 (AGPL-3.0),
// scheduler/loop.py _reason_trigger/_reap_futures separates facts and outcomes
// from ongoing work. Ordinary tool results remain in the next model view.
func workerObservationWakeFingerprint(row WorkerObservation) string {
	status := row.SourceStatus
	switch Status(status) {
	case StatusPaused, StatusCancelled, StatusFailed, StatusCompleted:
	default:
		status = ""
	}
	return valueHash(struct {
		WorkerID, TaskID, RunID string
		Visit                   uint64
		Available               bool
		Error, Status           string
		Findings, Checks        int
		Milestone               string
	}{row.WorkerID, row.TaskID, row.RunID, row.Visit, row.Available, row.Error, status, row.FindingCount, row.CheckCount, row.MilestoneHash})
}

// Compare against the archived model view, including facts saved while it ran.
func workerObservationContext(ctx context.Context, id string, request ModelRequest) context.Context {
	_, raw, found := strings.Cut(requestRuntimeObservations(id, request), workerObservationHeader)
	if !found {
		if request.ID != "" {
			return context.WithValue(ctx, workerObservationBaselineKey{}, workerObservationBaseline{})
		}
		return ctx
	}
	var rows []WorkerObservation
	if err := json.NewDecoder(strings.NewReader(raw)).Decode(&rows); err != nil {
		// Older compacted requests may omit the complete preview.
		return ctx
	}
	baseline := workerObservationBaseline{observations: make(map[string]string, len(rows)), wakeups: make(map[string]string, len(rows))}
	for _, row := range rows {
		if row.Historical {
			continue
		}
		baseline.observations[row.WorkerID] = workerObservationFingerprint(row)
		baseline.wakeups[row.WorkerID] = workerObservationWakeFingerprint(row)
	}
	return context.WithValue(ctx, workerObservationBaselineKey{}, baseline)
}
