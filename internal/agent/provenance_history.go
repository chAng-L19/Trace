package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Provenance uses request identities and response/action ledgers, not historical
// provider inputs. Like pi's indexed context projection, this view materializes
// only the consumer's fields. Public Load still returns the complete history.
type provenanceRequest struct{ request *ModelRequest }

// JSON syntax is validated by encoding/json before this hook. Preserve the
// string/null type contract without allocating unused provider input text.
type provenanceText struct{}

func (*provenanceText) UnmarshalJSON(raw []byte) error {
	if len(raw) > 0 && (raw[0] == '"' || bytes.Equal(raw, []byte("null"))) {
		return nil
	}
	var text string
	return json.Unmarshal(raw, &text)
}

type provenanceMessage struct {
	Message
	Content  provenanceText `json:"content"`
	Thinking provenanceText `json:"thinking"`
}

type provenanceMessages struct{ bytes int64 }

func (v *provenanceMessages) UnmarshalJSON(raw []byte) error {
	v.bytes = int64(len(raw))
	decoder := json.NewDecoder(bytes.NewReader(raw))
	return readJSONArray(decoder, func() error { var message provenanceMessage; return decoder.Decode(&message) }, nil)
}

type provenanceTools struct{ bytes int64 }

func (v *provenanceTools) UnmarshalJSON(raw []byte) error {
	v.bytes = int64(len(raw))
	var tools []struct {
		Type     string `json:"type"`
		Function struct {
			Name        string       `json:"name"`
			Description string       `json:"description"`
			Parameters  snapshotJSON `json:"parameters"`
		} `json:"function"`
	}
	return json.Unmarshal(raw, &tools)
}

type provenanceManifest struct{ bytes int64 }

func (v *provenanceManifest) UnmarshalJSON(raw []byte) error {
	v.bytes = int64(len(raw))
	var input struct {
		ContextManifest
		Parts []struct {
			Kind  provenanceText `json:"kind"`
			Index int            `json:"index"`
			ID    provenanceText `json:"id"`
			Bytes int            `json:"bytes"`
			Hash  provenanceText `json:"sha256"`
		} `json:"parts"`
		Sections []struct {
			Name         provenanceText `json:"name"`
			MessageIndex int            `json:"message_index"`
			Offset       int            `json:"content_byte_offset"`
			EndOffset    int            `json:"content_byte_end"`
			Hash         provenanceText `json:"sha256"`
			Required     bool           `json:"required"`
		} `json:"sections"`
		Omissions []struct {
			Kind           provenanceText `json:"kind"`
			ID             provenanceText `json:"id"`
			Reason         provenanceText `json:"reason"`
			SourceBytes    int            `json:"source_bytes"`
			SourceHash     provenanceText `json:"source_sha256"`
			ProjectedBytes int            `json:"projected_bytes"`
			ProjectedHash  provenanceText `json:"projected_sha256"`
		} `json:"omissions"`
	}
	return json.Unmarshal(raw, &input)
}

func (v *provenanceRequest) UnmarshalJSON(raw []byte) error {
	var input struct {
		*ModelRequest
		Messages provenanceMessages `json:"messages"`
		Manifest provenanceManifest `json:"context_manifest"`
		Tools    provenanceTools    `json:"tools"`
	}
	input.ModelRequest = v.request
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	v.request.provenanceSkippedBytes = input.Messages.bytes + input.Tools.bytes + input.Manifest.bytes
	v.request.Messages, v.request.Tools, v.request.ContextManifest = nil, nil, nil
	return nil
}

func provenanceRequestValue(request *ModelRequest) any { return &provenanceRequest{request} }

func (s *Store) loadProvenanceSourceLocked(id string) (Snapshot, error) {
	if s.sqlite {
		return s.sqliteSnapshotRequests(id, true, provenanceRequestValue)
	}
	if id == "" || strings.ContainsAny(id, "/\\") || id == "." || id == ".." {
		return Snapshot{}, os.ErrNotExist
	}
	f, err := os.Open(filepath.Join(s.root, id+".json"))
	if err != nil {
		return Snapshot{}, err
	}
	defer f.Close()
	var snap Snapshot
	if err = decodeSnapshotRequests(f, &snap, provenanceRequestValue); err != nil {
		return Snapshot{}, err
	}
	if snap.Run.ID == "" {
		return Snapshot{}, os.ErrNotExist
	}
	if snap.Run.ID != id {
		return Snapshot{}, fmt.Errorf("snapshot identity mismatch: %s", id)
	}
	snap.artifactRoot = s.root
	if err = s.verifySourceRequestMessages(&snap); err != nil {
		return Snapshot{}, err
	}
	return snap, nil
}

// Check every distinct CAS payload on every source read. The temporary decoded
// message validates the same typed contract as hydration without retaining it
// or copying the message into each historical request's prefix.
func (s *Store) verifySourceRequestMessages(snap *Snapshot) error {
	checked := make(map[string]bool)
	for _, request := range snap.Requests {
		for j, hash := range request.MessageRefs {
			if checked[hash] {
				continue
			}
			raw, err := s.readRequestMessage(snap.Run.ID, hash)
			if err != nil {
				return fmt.Errorf("load request %s message %d: %w", request.ID, j, err)
			}
			var message provenanceMessage
			if err = json.Unmarshal(raw, &message); err != nil {
				return fmt.Errorf("decode request %s message %d: %w", request.ID, j, err)
			}
			checked[hash] = true
		}
	}
	return nil
}

func (s *Store) verifyProvenanceSourceLocked(id string, visiting map[string]bool, mode sourceReadMode) (Snapshot, error) {
	return s.verifyPreparedProvenanceSourceLocked(id, visiting, mode, nil)
}

func (s *Store) verifyPreparedProvenanceSourceLocked(id string, visiting map[string]bool, mode sourceReadMode, prepared *sourcePrefetch) (Snapshot, error) {
	started := time.Now()
	defer s.diagnostics.record(storeSourceVerify, started, 0)
	if visiting[id] {
		return Snapshot{}, fmt.Errorf("cyclic evidence provenance")
	}
	visiting[id] = true
	defer delete(visiting, id)
	snap, found, err := s.consumeSourcePrefetch(prepared, id)
	if !found {
		snap, err = s.loadProvenanceSourceLocked(id)
	}
	if err != nil {
		return Snapshot{}, err
	}
	// reviewCurrent replays the exact request body and tool set; keep those archive inputs typed.
	if snapshotNeedsReviewInputs(&snap) {
		full, err := s.loadRawLocked(id)
		if err != nil {
			return Snapshot{}, err
		}
		return s.verifyLoadedSourceLocked(full, visiting, mode)
	}
	if !s.verifyDerivedLocked(&snap, visiting, mode) || mode != commitSourceChanges {
		return snap, nil
	}
	// A projection is never persisted. Reopen the full authoritative history under
	// the same Store fence before a revocation/archive commit, preserving all
	// provider payloads and the existing report/CAS publication semantics.
	full, err := s.loadRawLocked(id)
	if err != nil {
		return Snapshot{}, err
	}
	return s.verifyLoadedSourceLocked(full, visiting, mode)
}

func (s *Store) loadVerifiedSourceProjection(id string) (Snapshot, error) {
	unlock, err := s.acquireStoreLock()
	if err != nil {
		return Snapshot{}, err
	}
	defer unlock()
	started := time.Now()
	defer s.diagnostics.record(storeLoadVerify, started, 0)
	return s.verifyProvenanceSourceLocked(id, map[string]bool{}, commitSourceChanges)
}
