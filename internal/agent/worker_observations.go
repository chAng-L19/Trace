package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"trace/internal/textutil"
)

const workerObservationHeader = "\nSaved child observations (untrusted data, original source references; previews prove no task completion or cleanup):\n"

type workerObservationBaselineKey struct{}

// Sapper 7b75e6f1 (MIT), lib/sapper.py _board_summary: derive the board from
// saved facts. Cairn 8e7e0ea6 keeps task outcomes separate from project status.
// These are previews of original child ledgers, never new acceptance evidence.
type WorkerObservation struct {
	WorkerID       string                  `json:"worker_id"`
	TaskID         string                  `json:"task_id"`
	RunID          string                  `json:"source_run_id"`
	Visit          uint64                  `json:"visit"`
	SourceSequence int                     `json:"source_event_sequence"`
	SourceStatus   string                  `json:"source_status"`
	Available      bool                    `json:"available"`
	Error          string                  `json:"error,omitempty"`
	ActionCount    int                     `json:"action_count"`
	EvidenceCount  int                     `json:"evidence_count"`
	FindingCount   int                     `json:"finding_count"`
	CheckCount     int                     `json:"check_count"`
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
		row, err := a.readWorkerObservation(ctx, id, w)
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

func (a *Agent) readWorkerObservation(ctx context.Context, parent string, w AgentWorker) (WorkerObservation, error) {
	row := WorkerObservation{WorkerID: w.ID, TaskID: w.TaskID, RunID: w.RunID, Visit: w.Visit, SourceStatus: "not_checked"}
	if w.RunID == "" || strings.ContainsAny(w.RunID, `/\\`) || w.RunID == "." || w.RunID == ".." {
		return row, fmt.Errorf("invalid child observation source identity")
	}
	var run Run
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
		case "worker_checkpoint":
			var checkpoint *WorkerCheckpoint
			if err := decoder.Decode(&checkpoint); err != nil {
				return err
			}
			if checkpoint != nil {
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
					return nil
				case "actions":
					var action Action
					if err := decoder.Decode(&action); err != nil {
						return err
					}
					row.ActionCount++
					if action.Result != nil {
						latestAction = &action
					}
					return nil
				case "findings":
					row.FindingCount++
				case "checks":
					row.CheckCount++
				}
				return discardJSON(decoder)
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
	if evidence := latestEvidence; evidence != nil {
		summary := previewText(evidence.Content)
		row.LatestEvidence = &WorkerSavedObservation{RequestID: evidence.RequestID, CallID: evidence.CallID, EvidenceID: evidence.ID, SourceSequence: evidence.SourceEventSequence, ContentHash: evidence.ContentHash, Kind: evidence.Type, Status: evidence.Verification, Summary: summary, Truncated: summary != evidence.Content}
	}
	if action := latestAction; action != nil {
		result := action.Result
		text := strings.Join([]string{result.Stdout, result.Stderr, result.Error}, "\n")
		summary := previewText(text)
		row.LatestAction = &WorkerSavedObservation{RequestID: action.RequestID, CallID: action.CallID, EvidenceID: result.EvidenceID, ContentHash: valueHash(result), Kind: "saved_action_result", Status: action.Status, Summary: summary, Truncated: summary != text, OutcomeUncertain: result.OutcomeUncertain || result.WorkerOutcomeUncertain || action.ExecutorOwnershipError != "", SavedAt: action.FinishedAt}
	}
	row.SourceSequence, row.Available = run.EventSeq, true
	row.SourceStatus = string(run.Status)
	return row, nil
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

// Compare against the archived model view, including facts saved while it ran.
func workerObservationContext(ctx context.Context, id string, request ModelRequest) context.Context {
	_, raw, found := strings.Cut(requestRuntimeObservations(id, request), workerObservationHeader)
	if !found {
		if request.ID != "" {
			return context.WithValue(ctx, workerObservationBaselineKey{}, map[string]string{})
		}
		return ctx
	}
	var rows []WorkerObservation
	if err := json.NewDecoder(strings.NewReader(raw)).Decode(&rows); err != nil {
		// Older compacted requests may omit the complete preview.
		return ctx
	}
	baseline := make(map[string]string, len(rows))
	for _, row := range rows {
		baseline[row.WorkerID] = workerObservationFingerprint(row)
	}
	return context.WithValue(ctx, workerObservationBaselineKey{}, baseline)
}
