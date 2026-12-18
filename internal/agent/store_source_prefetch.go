package agent

import (
	"os"
	"path/filepath"
)

// Candidates contain only parsed JSON, never a verified conclusion. The caller
// holds updateReadMu until the root read finishes; sourceFor consumes candidates
// under the ordinary Store fence and rechecks every external CAS payload.
type sourcePrefetch struct {
	entries map[string]*prefetchedSource
	order   []string
	bytes   int64
}

type prefetchedSource struct {
	snap       Snapshot
	file       *os.File
	generation os.FileInfo
	bytes      int64
}

func (s *Store) prefetchSources(root *Snapshot) *sourcePrefetch {
	p := &sourcePrefetch{entries: make(map[string]*prefetchedSource)}
	seen := make(map[string]bool)
	for _, worker := range root.Workers {
		id := worker.RunID
		if !validRequestMessageRunID(id) || id == root.Run.ID || seen[id] {
			continue
		}
		seen[id] = true
		f, err := openSnapshotPrefetch(filepath.Join(s.root, id+".json"))
		if err != nil {
			continue
		}
		info, err := f.Stat()
		if err != nil {
			f.Close()
			continue
		}
		var snap Snapshot
		err = decodeSnapshotRequests(f, &snap, provenanceRequestValue)
		if err != nil || snap.Run.ID != id {
			f.Close()
			continue
		}
		snap.artifactRoot = s.root
		weight := provenanceSnapshotBytes(&snap, info.Size())
		if weight > largeSnapshotBytes-p.bytes {
			f.Close()
			break
		}
		p.entries[id] = &prefetchedSource{snap: snap, file: f, generation: info, bytes: weight}
		p.order = append(p.order, id)
		p.bytes += weight
	}
	return p
}

func (p *sourcePrefetch) discard(id string) {
	entry := p.entries[id]
	if entry == nil {
		return
	}
	entry.file.Close()
	p.bytes -= entry.bytes
	delete(p.entries, id)
}

func (p *sourcePrefetch) releaseUntil(limit int64) {
	if p == nil {
		return
	}
	for i := len(p.order) - 1; i >= 0 && p.bytes > limit; i-- {
		p.discard(p.order[i])
	}
}
func (p *sourcePrefetch) close() { p.releaseUntil(0) }

func (s *Store) consumeSourcePrefetch(p *sourcePrefetch, id string) (Snapshot, bool, error) {
	if p == nil {
		return Snapshot{}, false, nil
	}
	entry := p.entries[id]
	if entry == nil {
		return Snapshot{}, false, nil
	}
	defer p.discard(id)
	current, err := os.Stat(entry.file.Name())
	if err != nil || !sameGeneration(entry.generation, current) {
		return Snapshot{}, false, nil
	}
	snap := entry.snap
	if err = s.verifySourceRequestMessages(&snap); err != nil {
		return Snapshot{}, true, err
	}
	return snap, true, nil
}
