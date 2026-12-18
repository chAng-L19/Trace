package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
)

// This cache is a display projection of immutable source bytes, never evidence.
// Telemetry generations share only the stable non-event base. A semantic commit
// or external file replacement constructs a new base and rechecks provenance.
type workspaceBase struct {
	once     sync.Once
	data     []byte
	messages []Message
	requests []ModelRequest
	sources  bool
	err      error
}

type workspaceRunJSON struct {
	value  Run
	fields int
}

func (r *workspaceRunJSON) UnmarshalJSON(data []byte) error {
	r.fields++
	return json.Unmarshal(data, &r.value)
}

type workspaceProjection struct {
	events        []Event
	through       int
	current       string
	owners        map[string]string
	active        map[[2]string]bool
	unknownActive map[string]int
}

func decodeWorkspaceBase(data []byte) (Snapshot, int, error) {
	var snap Snapshot
	var view struct {
		*Snapshot
		Run      workspaceRunJSON `json:"run"`
		Prompt   snapshotJSON     `json:"prompt"`
		Events   snapshotJSON     `json:"events"`
		Requests []struct {
			ModelRequest
			Messages snapshotJSON `json:"messages"`
			Tools    snapshotJSON `json:"tools"`
		} `json:"requests"`
	}
	view.Snapshot = &snap
	if err := json.Unmarshal(data, &view); err != nil {
		return Snapshot{}, 0, err
	}
	snap.Run = view.Run.value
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
			return Snapshot{}, 0, err
		}
		for _, message := range ids {
			snap.Requests[i].Messages = append(snap.Requests[i].Messages, Message{ID: message.ID})
		}
	}
	return snap, view.Run.fields, nil
}

func workspaceCopy[T any](p *T) *T {
	if p == nil {
		return nil
	}
	value := *p
	return &value
}

// Projected request messages contain legacy IDs alone, and decodeWorkspaceBase
// excludes tool definitions. Detach every mutable part of the retained history.
func (b *workspaceBase) detachHistory(snap *Snapshot) {
	snap.Messages = slices.Clone(b.messages)
	for i := range snap.Messages {
		m := &snap.Messages[i]
		m.Attachments = slices.Clone(m.Attachments)
		m.ToolCalls = slices.Clone(m.ToolCalls)
	}
	snap.Requests = slices.Clone(b.requests)
	for i := range snap.Requests {
		r := &snap.Requests[i]
		r.Messages = slices.Clone(r.Messages)
		r.MessageRefs = slices.Clone(r.MessageRefs)
		r.SystemPrefix = workspaceCopy(r.SystemPrefix)
		r.Price = workspaceCopy(r.Price)
		r.ToolMetrics = workspaceCopy(r.ToolMetrics)
		if m := workspaceCopy(r.ContextManifest); m != nil {
			m.Parts = slices.Clone(m.Parts)
			m.Sections = slices.Clone(m.Sections)
			m.Omissions = slices.Clone(m.Omissions)
			r.ContextManifest = m
		}
	}
}

func (v *storedView) workspaceSnapshot() (Snapshot, error) {
	b := v.workspaceBase
	var snap Snapshot
	built := false
	b.once.Do(func() {
		for name, raw := range v.fields {
			if workspaceSourceField(name, raw) {
				b.sources = true
				return
			}
		}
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
		var runFields int
		snap, runFields, b.err = decodeWorkspaceBase(data)
		if b.err != nil {
			return
		}
		if runFields != 1 || v.fields["run"] == nil {
			b.sources = true
			return
		}
		if workspaceNeedsSources(&snap) {
			b.sources = true
			return
		}
		b.messages, b.requests = snap.Messages, snap.Requests
		snap.Messages, snap.Requests, snap.Run = nil, nil, Run{}
		built = true
		b.data, b.err = json.Marshal(snap)
	})
	if b.err != nil {
		return Snapshot{}, b.err
	}
	if !built && !b.sources {
		if err := json.Unmarshal(b.data, &snap); err != nil {
			return Snapshot{}, err
		}
	}
	// The shared base predates telemetry-only updates to Run.
	if b.sources {
		return snap, errWorkspaceSources
	}
	if err := json.Unmarshal(v.fields["run"], &snap.Run); err != nil {
		return Snapshot{}, err
	}
	b.detachHistory(&snap)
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
			// The retained tail may have lost a start. Only new frames need attribution.
			for _, event := range prior.events {
				window.push(event)
			}
			window.current = prior.current
			maps.Copy(window.active, prior.active)
			for call, count := range prior.unknownActive {
				window.unknownActive[call] = count
			}
			maps.Copy(window.owners, prior.owners)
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
		// Keep only attribution state that can affect future live output. The
		// retained projected events already carry their own resolved identity.
		owners := map[string]string{}
		active := window.active
		for key := range active {
			if owner, ok := window.owners[key[1]]; ok {
				owners[key[1]] = owner
			}
		}
		v.workspaceReady.Store(&workspaceProjection{events: v.workspaceEvents, through: len(v.events), current: window.current, owners: owners, active: active, unknownActive: maps.Clone(window.unknownActive)})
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

var errWorkspaceSources = errors.New("workspace requires source verification")

func workspaceSourceArray(name string) bool {
	switch name {
	case "evidence", "evidence_chains", "evidence_chain_refs", "assets", "workers", "requirements", "checks", "findings":
		return true
	}
	return false
}

// A positive hint only selects Load. Missing or unfamiliar fields still go
// through the typed workspaceNeedsSources check before display.
func workspaceSourceField(name string, raw []byte) bool {
	if name == "plan" {
		var plan struct {
			Tasks snapshotJSON `json:"tasks"`
		}
		if err := json.Unmarshal(raw, &plan); err != nil {
			return false
		}
		raw = plan.Tasks
	} else if !workspaceSourceArray(name) {
		return false
	}
	// The enclosing decoder already validated the value, including delimiters.
	return len(raw) > 2 && raw[0] == '[' && len(bytes.TrimSpace(raw[1:len(raw)-1])) > 0
}

// A cold display read has no SSE reader to reuse a full file and sequence
// index. Use the generation-matched end offset only to locate the non-event
// fields. Sparse blocks omit only frames whose display visibility is already known;
// ownership transitions still replay in source order.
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
	d := json.NewDecoder(f)
	first, err := d.Token()
	if err != nil || first != json.Delim('{') {
		return Snapshot{}, false, nil
	}
	var header Snapshot
	var index *displayRecordIndex
	runFieldCount := 0
	canonicalRun := true
	sources := false
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return Snapshot{}, false, err
		}
		name, ok := key.(string)
		if !ok {
			return Snapshot{}, false, errors.New("invalid snapshot field")
		}
		if strings.EqualFold(name, "run") {
			runFieldCount++
			canonicalRun = canonicalRun && name == "run"
			if err := d.Decode(&header.Run); err != nil {
				return Snapshot{}, false, err
			}
			if sources {
				return header, true, errWorkspaceSources
			}
			continue
		}
		// Store writes plan, assets and workers before Run. A positive prefix
		// needs neither the display index nor the following request history.
		if index == nil && (header.Run.ID != "" || name == "events") {
			generation, err := displayGeneration(f)
			if err != nil {
				return Snapshot{}, false, nil
			}
			index, err = readJSONDisplayIndex(filepath.Join(s.root, id+".display"), generation)
			if err != nil || !index.Canonical || !index.EventsValidated || index.EventEnd <= 0 || index.EventEnd >= generation.Size {
				return Snapshot{}, false, nil
			}
			if index.workspaceSourceTail(f) {
				return header, true, errWorkspaceSources
			}
		}
		if name != "events" {
			var skipped snapshotJSON
			if err := d.Decode(&skipped); err != nil {
				return Snapshot{}, false, err
			}
			sources = sources || workspaceSourceField(name, skipped)
			if sources {
				return header, true, errWorkspaceSources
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
		base := make([]byte, start+int64(len(omitted))+index.Generation.Size-end)
		if _, err := f.ReadAt(base[:start], 0); err != nil {
			return Snapshot{}, false, err
		}
		copy(base[start:], omitted)
		if _, err := f.ReadAt(base[start+int64(len(omitted)):], end); err != nil {
			return Snapshot{}, false, err
		}
		snap, decodedRunFields, err := decodeWorkspaceBase(base)
		if err != nil {
			return Snapshot{}, false, nil // invalid offset: use the original reader
		}
		if runFieldCount != 1 || decodedRunFields != 1 || !canonicalRun {
			return snap, true, errWorkspaceSources
		}
		if snap.Run.ID == "" {
			return Snapshot{}, false, errWorkspaceSources
		}
		if err := recordedRun(snap, id); err != nil {
			return Snapshot{}, false, err
		}
		if !includeEvents || workspaceNeedsSources(&snap) {
			return snap, true, nil
		}
		window := workspaceEventOwners(&snap)
		eventDecoder := d
		if selected, _ := index.workspaceEventReader(f, start, window); selected != nil {
			eventDecoder = json.NewDecoder(selected)
		}
		var row workspaceEventRecord
		err = readJSONArray(eventDecoder, func() error {
			row = workspaceEventRecord{}
			if err := eventDecoder.Decode(&row); err != nil {
				return err
			}
			window.add(row.event())
			return nil
		}, nil)
		if err != nil {
			return Snapshot{}, false, err
		}
		if eventDecoder == d && d.InputOffset() != end {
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
	var v *storedView
	if err == nil && !indexed {
		v, err = s.viewFields(id, true)
		if err != nil {
			return s.loadWorkspace(id)
		}
		snap, err = v.workspaceSnapshot()
	}
	if err != nil && !errors.Is(err, errWorkspaceSources) {
		return Snapshot{}, err
	}
	if errors.Is(err, errWorkspaceSources) {
		return s.loadWorkspace(id)
	}
	if snap.Run.ID == "" {
		return Snapshot{}, os.ErrNotExist
	}
	if identityErr := recordedRun(snap, id); identityErr != nil {
		return Snapshot{}, identityErr
	}
	if workspaceNeedsSources(&snap) {
		return s.loadWorkspace(id)
	}
	snap.artifactRoot = s.root
	events := snap.Events
	snap.Events = nil
	previous := snap.Result
	refreshFrontier(&snap.Plan)
	refreshResult(&snap)
	if !reflect.DeepEqual(previous, snap.Result) {
		return s.loadWorkspace(id)
	}
	snap.Events = events
	if includeEvents && !indexed {
		snap.Events, err = v.workspaceEventProjection(snap)
	}
	return snap, err
}

func (s *Store) loadWorkspace(id string) (Snapshot, error) {
	// Load can open a newer generation after the display reader releases its lock.
	snap, err := s.Load(id)
	if err != nil {
		return Snapshot{}, err
	}
	if snap.Run.Deleted {
		return Snapshot{}, os.ErrNotExist
	}
	return snap, nil
}
