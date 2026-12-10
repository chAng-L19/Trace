package agent

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// JSON generations are immutable after rename. Decode before the global writer
// fence so telemetry for other runs can commit while a large history is read.
// The caller checks the generation under that fence before verifying sources or
// invoking the callback. A conflict falls back without replaying the callback.
func (s *Store) prefetchUpdate(id string) (Snapshot, *os.File, os.FileInfo) {
	if s.sqlite || id == "" || strings.ContainsAny(id, "/\\") || id == "." || id == ".." {
		return Snapshot{}, nil, nil
	}
	started := time.Now()
	defer s.diagnostics.record(storeJSONPrefetch, started, 0)
	f, err := os.Open(filepath.Join(s.root, id+".json"))
	if err != nil {
		return Snapshot{}, nil, nil
	}
	keepOpen := false
	defer func() {
		if !keepOpen {
			f.Close()
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return Snapshot{}, nil, nil
	}
	var snap Snapshot
	if err = decodeSnapshot(f, &snap); err != nil || snap.Run.ID != id {
		return Snapshot{}, nil, nil
	}
	snap.artifactRoot = s.root
	if err = s.hydrateRequestMessages(&snap); err != nil {
		return Snapshot{}, nil, nil
	}
	keepOpen = true
	return snap, f, info
}
