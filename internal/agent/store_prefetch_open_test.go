package agent

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotPrefetchPinnedGenerationAllowsReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshot.json")
	if err := os.WriteFile(path, []byte("old generation"), 0600); err != nil {
		t.Fatal(err)
	}
	pinned, err := openSnapshotPrefetch(path)
	if err != nil {
		t.Fatal(err)
	}
	defer pinned.Close()
	generation, err := pinned.Stat()
	if err != nil {
		t.Fatal(err)
	}
	candidate := &updatePrefetch{file: pinned, generation: generation}
	if !candidate.currentGeneration() {
		t.Fatal("pinned generation did not match")
	}
	replacement := path + ".new"
	if err := os.WriteFile(replacement, []byte("new generation"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatalf("pinned prefetch blocked replacement: %v", err)
	}
	if candidate.currentGeneration() {
		t.Fatal("replacement accepted as the pinned generation")
	}
	old, err := io.ReadAll(pinned)
	if err != nil || string(old) != "old generation" {
		t.Fatalf("pinned content changed: %q, %v", old, err)
	}
	current, err := os.ReadFile(path)
	if err != nil || string(current) != "new generation" {
		t.Fatalf("replacement missing: %q, %v", current, err)
	}
}
