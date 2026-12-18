package agent

import (
	"encoding/json"
	"slices"
)

type workspaceEventRecord struct {
	Event
	Data snapshotJSON `json:"data"`
}

// Decoder-owned bytes live only until the next Decode. Copy them only if
// the frame survives the ownership and archived-stream checks.
func (r workspaceEventRecord) event() Event {
	if len(r.Data) > 0 {
		r.Event.Data = r.Data
	}
	return r.Event
}

// Keep only the candidates that can survive the existing display limits.
// Ownership transitions are replayed even when cold indexing skips stream blocks.
type workspaceEventTail struct {
	rows []Event
	next int
}

func (t *workspaceEventTail) push(e Event, limit int) {
	if raw, borrowed := e.Data.(snapshotJSON); borrowed {
		e.Data = append(json.RawMessage(nil), raw...)
	}
	if len(t.rows) < limit {
		t.rows = append(t.rows, e)
		return
	}
	t.rows[t.next] = e
	t.next = (t.next + 1) % limit
}

func (t workspaceEventTail) ordered() []Event {
	if t.next == 0 {
		return t.rows
	}
	return slices.Concat(t.rows[t.next:], t.rows[:t.next])
}

type workspaceEventWindow struct {
	metadata, live    workspaceEventTail
	current           string
	owners, unique    map[string]string
	pending, active   map[[2]string]bool
	unknownActive     map[string]int
	settled, archived map[string]bool
}

func workspaceEventOwners(snap *Snapshot) *workspaceEventWindow {
	settled, archived := map[string]bool{}, map[string]bool{}
	for _, response := range snap.Responses {
		settled[response.RequestID] = response.Error == ""
	}
	for _, message := range snap.Messages {
		if message.Role == "assistant" && message.RequestID != "" {
			archived[message.RequestID] = true
		}
	}
	return newWorkspaceEventWindow(snap.Actions, settled, archived)
}

func newWorkspaceEventWindow(actions []Action, settled, archived map[string]bool) *workspaceEventWindow {
	w := &workspaceEventWindow{
		owners: map[string]string{}, unique: map[string]string{}, pending: map[[2]string]bool{}, active: map[[2]string]bool{}, unknownActive: map[string]int{},
		settled: settled, archived: archived,
	}
	for i := range actions {
		a := &actions[i]
		if _, exists := w.unique[a.CallID]; exists {
			w.unique[a.CallID] = ""
		} else {
			w.unique[a.CallID] = a.RequestID
		}
		if a.Result == nil {
			w.pending[[2]string{a.RequestID, a.CallID}] = true
		}
	}
	return w
}

// WorkspaceEvents preserves request/call ownership before trimming metadata.
// The same projection is used for lightweight and provenance-checked reads.
func WorkspaceEvents(snap Snapshot, settled, archived map[string]bool) []Event {
	if len(snap.Events) == 0 {
		return []Event{}
	}
	w := newWorkspaceEventWindow(snap.Actions, settled, archived)
	for _, e := range snap.Events {
		w.add(e)
	}
	return w.events()
}

func (w *workspaceEventWindow) add(e Event) {
	if e.Type == "task_claimed" {
		return
	}
	var raw json.RawMessage
	switch data := e.Data.(type) {
	case nil:
	case json.RawMessage:
		raw = data
	case snapshotJSON:
		raw = json.RawMessage(data)
	default:
		raw, _ = json.Marshal(data)
	}
	var identity struct {
		Request   string `json:"request_id"`
		Call      string `json:"call_id"`
		Ownership string `json:"request_ownership"`
	}
	if len(raw) != 0 {
		// Data can also be scalar or contain non-identity fields.
		_ = json.Unmarshal(raw, &identity)
	}
	request, call := identity.Request, identity.Call
	if e.Type == "model_request" {
		w.current = request
	}
	if e.Type == "action_started" {
		if request == "" {
			request = w.current
			if request == "" {
				request = w.unique[call]
			}
		}
		w.owners[call] = request
		if request == "" {
			w.unknownActive[call]++
		} else {
			w.active[[2]string{request, call}] = true
		}
	}
	// The web workspace projects the tail again. A trimmed start must not
	// resolve an ambiguity, but a legacy empty request ID can still be inferred.
	ambiguous := false
	unknownCandidates := 0
	candidates := 0
	if request == "" && call != "" && identity.Ownership != "ambiguous" {
		unknownCandidates = w.unknownActive[call]

		for key := range w.active {
			if key[1] == call {
				request = key[0]
				candidates++
			}
		}
		if candidates+unknownCandidates > 1 {
			request = ""
			ambiguous = true
		}
		if candidates == 0 && unknownCandidates == 0 {
			request = w.owners[call]
			if request == "" {
				request = w.unique[call]
			}
		}
	}
	if e.Type == "tool_result" {
		if request != "" {
			delete(w.active, [2]string{request, call})
			if w.owners[call] == request {
				delete(w.owners, call)
			}
		} else if candidates == 0 && unknownCandidates > 0 {
			w.unknownActive[call]--
			if w.unknownActive[call] == 0 {
				delete(w.unknownActive, call)
			}
		}
	}
	if request == "" && e.Type == "model_error" {
		request = w.current
	}
	_, declaredCall := w.unique[call]
	if declaredCall && request == "" && identity.Ownership != "ambiguous" && call != "" && w.unique[call] == "" && w.unknownActive[call] == 0 {
		callPending := false
		for key := range w.pending {
			if key[1] == call {
				callPending = true
				break
			}
		}
		if !callPending && (e.Type == "tool_output" || e.Type == "tool_progress" || e.Type == "mcp_progress") {
			return
		}
	}
	switch e.Type {
	case "model_stream":
		if w.settled[request] || w.archived[request] {
			return
		}
	case "tool_output", "tool_progress", "mcp_progress":
		if request != "" && !w.pending[[2]string{request, call}] {
			return
		}
	}
	// Annotate before trimming so a retained output still identifies its
	// request after action_started has left the metadata window.
	if (ambiguous || request != identity.Request) && e.Type != "model_request" && e.Type != "action_started" && e.Type != "tool_result" {
		var data map[string]json.RawMessage
		if json.Unmarshal(raw, &data) == nil && len(data) > 0 {
			if ambiguous {
				data["request_ownership"] = json.RawMessage(`"ambiguous"`)
			} else {
				data["request_id"], _ = json.Marshal(request)
			}
			e.Data = data
		}
	}
	w.push(e)
}

func (w *workspaceEventWindow) push(e Event) {
	switch e.Type {
	case "model_stream", "tool_output", "tool_progress", "mcp_progress":
		w.live.push(e, 500)
	default:
		w.metadata.push(e, 200)
	}
}

func (w *workspaceEventWindow) events() []Event {
	metadata, live := w.metadata.ordered(), w.live.ordered()
	// Live display is a bounded tail, not a second ledger. The original events
	// remain available through event history/export and provenance uses Load.
	bytes, start := 0, len(live)
	for start > 0 {
		raw, _ := json.Marshal(live[start-1])
		if bytes+len(raw) > 256*1024 {
			break
		}
		bytes += len(raw)
		start--
	}
	live = live[start:]
	events := make([]Event, 0, len(metadata)+len(live))
	i, j := 0, 0
	for i < len(metadata) || j < len(live) {
		if j == len(live) || (i < len(metadata) && metadata[i].Sequence < live[j].Sequence) {
			events = append(events, metadata[i])
			i++
		} else {
			events = append(events, live[j])
			j++
		}
	}
	return events
}
