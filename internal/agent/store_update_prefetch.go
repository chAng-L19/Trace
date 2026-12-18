package agent

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

type updatePrefetch struct {
	snap        Snapshot
	file        *os.File
	generation  os.FileInfo
	messageRefs map[string]struct{}
	small       bool
}

func (s *Store) prefetchUpdate(id string) *updatePrefetch {
	if id == "" || strings.ContainsAny(id, "/\\") || id == "." || id == ".." {
		return nil
	}
	started := time.Now()
	defer s.diagnostics.record(storeJSONPrefetch, started, 0)
	p := s.prefetchRootJSON(id)
	if p == nil {
		return nil
	}
	p.small = p.generation.Size() <= largeSnapshotBytes
	if p.small && len(p.snap.Requests) != 0 {
		p.small = s.provenanceSourceBytes(&p.snap) <= largeSnapshotBytes
	}
	return p
}

// Both callers hold updateReadMu and have checked the Run ID. Pin the JSON
// generation and keep its distinct CAS read set before hydration clears it.
func (s *Store) prefetchRootJSON(id string) *updatePrefetch {
	f, err := openSnapshotPrefetch(filepath.Join(s.root, id+".json"))
	if err != nil {
		return nil
	}
	keepOpen := false
	defer func() {
		if !keepOpen {
			f.Close()
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return nil
	}
	p := &updatePrefetch{file: f, generation: info, messageRefs: make(map[string]struct{})}
	if err = decodeSnapshot(f, &p.snap); err != nil || p.snap.Run.ID != id {
		return nil
	}
	p.snap.artifactRoot = s.root
	for i := range p.snap.Requests {
		for _, hash := range p.snap.Requests[i].MessageRefs {
			p.messageRefs[hash] = struct{}{}
		}
	}
	if err = s.hydrateRequestMessages(&p.snap); err != nil {
		return nil
	}
	keepOpen = true
	return p
}

func (p *updatePrefetch) currentGeneration() bool {
	current, err := os.Stat(p.file.Name())
	return err == nil && sameGeneration(p.generation, current)
}

func (s *Store) validateUpdateLocked(p *updatePrefetch) bool {
	if !p.currentGeneration() {
		return false
	}
	// The pinned file covers the snapshot, not the external message bytes.
	// A failed check goes through the ordinary load for its ordered error.
	for hash := range p.messageRefs {
		if _, err := s.readRequestMessage(p.snap.Run.ID, hash); err != nil {
			return false
		}
	}
	return true
}

func (s *Store) lockUpdateWriter() {
	started := time.Now()
	s.mu.Lock()
	s.diagnostics.record(storeMutexWait, started, 0)
}
