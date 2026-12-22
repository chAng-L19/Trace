package agent

import (
	"encoding/json"
	"time"
)

// ActivityPhase belongs to the committed activity projection, not its message window.
type ActivityPhase struct {
	Phase             string     `json:"phase"`
	StartedAt         *time.Time `json:"started_at,omitempty"`
	WaitingForWorkers bool       `json:"waiting_for_workers,omitempty"`
	Tools             []string   `json:"tools,omitempty"`
}

type activityActionHeader struct {
	RequestID string    `json:"request_id"`
	CallID    string    `json:"call_id"`
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Result    *struct {
		Artifacts []struct {
			Kind string `json:"kind"`
		} `json:"artifacts"`
	} `json:"result"`
}

// Reuse the page's request selection pass. The latest request determines model
// activity; currentRequestID skips evidence reviews when binding a tool batch.
func selectActivityRequests(ids *Snapshot, rows []snapshotJSON, answered, wanted map[string]bool) error {
	var owner string
	for i, raw := range rows {
		var h struct {
			ID        string    `json:"id"`
			Purpose   string    `json:"purpose"`
			CreatedAt time.Time `json:"created_at"`
		}
		if err := json.Unmarshal(raw, &h); err != nil {
			return err
		}
		if !answered[h.ID] || i == len(rows)-1 {
			wanted[h.ID] = true
		}
		if i != len(rows)-1 {
			if h.Purpose != "evidence_review" {
				owner = h.ID
			}
			continue
		}
		if h.Purpose == "evidence_review" && owner != "" {
			ids.Requests = append(ids.Requests, ModelRequest{ID: owner})
		}
		ids.Requests = append(ids.Requests, ModelRequest{ID: h.ID, Purpose: h.Purpose, CreatedAt: h.CreatedAt})
		if answered[h.ID] {
			ids.Responses = []ResponseRecord{{RequestID: h.ID}}
		}
	}
	return nil
}

func projectActivityPhase(ids Snapshot) *ActivityPhase {
	row := projectWorkerActivity(ids)
	current := &ActivityPhase{Phase: row.treePhase, WaitingForWorkers: row.waitingForWorkers}
	switch current.Phase {
	case "model":
		current.StartedAt = workerDisplayTime(ids.Requests[len(ids.Requests)-1].CreatedAt)
	case "tool":
		// The legacy direct Tools list also contains historical ready results.
		for _, action := range ids.Actions {
			if action.Status == "result_ready" {
				continue
			}
			if action.Name == "worker_wait" {
				if current.StartedAt == nil {
					current.StartedAt = workerDisplayTime(action.StartedAt)
				}
			} else {
				current.Tools = append(current.Tools, action.Name)
			}
		}
	}
	return current
}
