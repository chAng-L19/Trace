package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sync"
)

// This cache is a display projection of immutable source bytes, never evidence.
// Telemetry generations share only the stable non-event base. A semantic commit
// or external file replacement constructs a new base and rechecks provenance.
type workspaceBase struct {
	once sync.Once
	data []byte
	err  error
}

type workspaceProjection struct {
	events  []Event
	through int
	current string
	owners  map[string]string
}

func decodeWorkspaceBase(data []byte) (Snapshot, error) {
	var snap Snapshot
	var view struct {
		*Snapshot
		Prompt   snapshotJSON `json:"prompt"`
		Events   snapshotJSON `json:"events"`
		Requests []struct {
			ModelRequest
			Messages snapshotJSON `json:"messages"`
			Tools    snapshotJSON `json:"tools"`
		} `json:"requests"`
	}
	view.Snapshot = &snap
	if err := json.Unmarshal(data, &view); err != nil {
		return Snapshot{}, err
	}
	legacy := false
	for _, message := range snap.Messages {
		legacy = legacy || message.Role == "assistant" && message.RequestID == ""
	}
	snap.Requests = make([]ModelRequest, len(view.Requests))
	for i, request := range view.Requests {
		snap.Requests[i] = request.ModelRequest
		if !legacy || len(request.Messages) == 0 {
			continue
		}
		var ids []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(request.Messages, &ids); err != nil {
			return Snapshot{}, err
		}
		for _, message := range ids {
			snap.Requests[i].Messages = append(snap.Requests[i].Messages, Message{ID: message.ID})
		}
	}
	return snap, nil
}

func (v *storedView) workspaceSnapshot() (Snapshot, error) {
	b := v.workspaceBase
	var snap Snapshot
	built := false
	b.once.Do(func() {
		// Field boundaries were validated by encoding/json when this immutable
		// generation was opened. Omit the event array before parsing the display
		// base so a history page never scans the 50 MB event ledger again.
		data := v.snapshot
		if v.eventSpan.end > v.eventSpan.start {
			data = make([]byte, 0, len(v.snapshot)-(v.eventSpan.end-v.eventSpan.start)+4)
			data = append(data, v.snapshot[:v.eventSpan.start]...)
			data = append(data, "null"...)
			data = append(data, v.snapshot[v.eventSpan.end:]...)
		}
		snap, b.err = decodeWorkspaceBase(data)
		if b.err != nil {
			return
		}
		built = true
		b.data, b.err = json.Marshal(snap)
	})
	if b.err != nil {
		return Snapshot{}, b.err
	}
	if !built {
		// The shared bytes already contain only the selected request fields.
		if err := json.Unmarshal(b.data, &snap); err != nil {
			return Snapshot{}, err
		}
	}
	// The shared base predates telemetry-only updates to Run.
	if err := json.Unmarshal(v.fields["run"], &snap.Run); err != nil {
		return Snapshot{}, err
	}
	return snap, nil
}

func (v *storedView) workspaceEventProjection(snap Snapshot) ([]Event, error) {
	v.workspaceOnce.Do(func() {
		v.indexEvents()
		if v.eventsErr != nil {
			v.workspaceErr = v.eventsErr
			return
		}
		window := workspaceEventOwners(&snap)
		start := 0
		if prior := v.workspaceReady.Load(); prior != nil && prior.through <= len(v.events) {
			start = prior.through
			for _, event := range prior.events {
				window.add(event)
			}
			window.current = prior.current
			for call, request := range prior.owners {
				window.owners[call] = request
			}
		}
		var row workspaceEventRecord
		for _, raw := range v.events[start:] {
			row = workspaceEventRecord{}
			if v.workspaceErr = json.Unmarshal(raw, &row); v.workspaceErr != nil {
				return
			}
			window.add(row.event())
		}
		v.workspaceEvents = window.events()
		owners := map[string]string{}
		for key := range window.pending {
			if owner, ok := window.owners[key[1]]; ok {
				owners[key[1]] = owner
			}
		}
		v.workspaceReady.Store(&workspaceProjection{events: v.workspaceEvents, through: len(v.events), current: window.current, owners: owners})
	})
	if v.workspaceErr != nil {
		return nil, v.workspaceErr
	}
	return detachWorkspaceEvents(v.workspaceEvents)
}

func detachWorkspaceEvents(events []Event) ([]Event, error) {
	// Only Data is mutable. Detach raw frames without encoding the entire
	// tail and decoding its timestamps and metadata again on each read.
	result := make([]Event, len(events))
	for i, event := range events {
		result[i] = event
		switch data := event.Data.(type) {
		case nil:
		case json.RawMessage:
			result[i].Data = append(json.RawMessage(nil), data...)
		default:
			raw, err := json.Marshal(data)
			if err != nil {
				return nil, err
			}
			result[i].Data = json.RawMessage(raw)
		}
	}
	return result, nil
}

// Workspace follows an immutable committed generation. Source-bearing records
// still take Load's full artifact/source validation and persisted revocation.
func (s *Store) Workspace(id string) (Snapshot, error) {
	return s.workspace(id, true)
}

// WorkspaceMessages uses the same identity and provenance gates, but a message
// page has no event consumer. Avoid rebuilding the live display projection on
// each historical page while the committed SSE generation is advancing.
func (s *Store) WorkspaceMessages(id string) (Snapshot, error) {
	return s.workspace(id, false)
}

func workspaceNeedsSources(snap *Snapshot) bool {
	return len(snap.Evidence)+len(snap.EvidenceChains)+len(snap.EvidenceChainRefs)+len(snap.Assets)+len(snap.Workers)+len(snap.Plan.Tasks)+len(snap.Requirements)+len(snap.Checks)+len(snap.Findings) > 0
}

// A cold display read has no SSE reader to reuse a full file and sequence
// index. Use the generation-matched end offset only to locate the non-event
// fields. Event ownership still requires a forward pass over the pinned file.
func (s *Store) indexedWorkspace(id string, includeEvents bool) (Snapshot, bool, error) {
	if !validRequestMessageRunID(id) {
		return Snapshot{}, false, os.ErrNotExist
	}
	s.viewReadMu.Lock()
	defer s.viewReadMu.Unlock()
	s.eventViewMu.Lock()
	_, cached := s.eventViews.Load(id)
	held := s.eventReaders[id] > 0
	s.eventViewMu.Unlock()
	if cached || held {
		return Snapshot{}, false, nil
	}
	f, err := os.Open(filepath.Join(s.root, id+".json"))
	if err != nil {
		return Snapshot{}, false, err
	}
	defer f.Close()
	generation, err := displayGeneration(f)
	if err != nil {
		return Snapshot{}, false, nil
	}
	index, err := readJSONDisplayIndex(filepath.Join(s.root, id+".display"), generation)
	if err != nil || !index.Canonical || !index.EventsValidated || index.EventEnd <= 0 || index.EventEnd >= generation.Size {
		return Snapshot{}, false, nil
	}
	d := json.NewDecoder(f)
	first, err := d.Token()
	if err != nil || first != json.Delim('{') {
		return Snapshot{}, false, nil
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return Snapshot{}, false, err
		}
		if key != "events" {
			var skipped snapshotJSON
			if err := d.Decode(&skipped); err != nil {
				return Snapshot{}, false, err
			}
			continue
		}
		// InputOffset is just after the field name, before its colon. ReadAt
		// leaves the stream positioned for decoding individual event records.
		start, end := d.InputOffset(), index.EventEnd
		if start >= end {
			return Snapshot{}, false, nil
		}
		const omitted = ":null"
		base := make([]byte, start+int64(len(omitted))+generation.Size-end)
		if _, err := f.ReadAt(base[:start], 0); err != nil {
			return Snapshot{}, false, err
		}
		copy(base[start:], omitted)
		if _, err := f.ReadAt(base[start+int64(len(omitted)):], end); err != nil {
			return Snapshot{}, false, err
		}
		snap, err := decodeWorkspaceBase(base)
		if err != nil {
			return Snapshot{}, false, nil // invalid offset: use the original reader
		}
		if snap.Run.ID == "" {
			return Snapshot{}, false, os.ErrNotExist
		}
		if err := recordedRun(snap, id); err != nil {
			return Snapshot{}, false, err
		}
		if !includeEvents || workspaceNeedsSources(&snap) {
			return snap, true, nil
		}
		window := workspaceEventOwners(&snap)
		var row workspaceEventRecord
		err = readJSONArray(d, func() error {
			row = workspaceEventRecord{}
			if err := d.Decode(&row); err != nil {
				return err
			}
			window.add(row.event())
			return nil
		}, nil)
		if err != nil {
			return Snapshot{}, false, err
		}
		if d.InputOffset() != end {
			return Snapshot{}, false, nil
		}
		snap.Events, err = detachWorkspaceEvents(window.events())
		return snap, true, err
	}
	return Snapshot{}, false, nil
}

func (s *Store) workspace(id string, includeEvents bool) (Snapshot, error) {
	if s.sqlite {
		return s.sqliteWorkspace(id, includeEvents)
	}
	defer s.ReleaseEventView(id)
	snap, indexed, err := s.indexedWorkspace(id, includeEvents)
	if err != nil {
		return Snapshot{}, err
	}
	var v *storedView
	if !indexed {
		v, err = s.viewFields(id, true)
		if err != nil {
			return Snapshot{}, err
		}
		snap, err = v.workspaceSnapshot()
		if err != nil {
			return Snapshot{}, err
		}
	}
	if snap.Run.Deleted {
		return Snapshot{}, os.ErrNotExist
	}
	if workspaceNeedsSources(&snap) {
		return s.Load(id)
	}
	snap.artifactRoot = s.root
	events := snap.Events
	snap.Events = nil
	previous := snap.Result
	refreshFrontier(&snap.Plan)
	refreshResult(&snap)
	if !reflect.DeepEqual(previous, snap.Result) {
		return s.Load(id)
	}
	snap.Events = events
	if includeEvents && !indexed {
		snap.Events, err = v.workspaceEventProjection(snap)
	}
	return snap, err
}
