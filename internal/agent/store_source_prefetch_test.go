package agent

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func sourcePrefetchFixture(t *testing.T) (*Agent, *Store, string, Snapshot) {
	t.Helper()
	a, store := treeCapacityAgent(t, "json", MockProvider{})
	root := createTestRun(t, a)
	if _, err := a.SetPlan(root, []PlanTask{{ID: "child", Goal: "child proof"}}); err != nil {
		t.Fatal(err)
	}
	_, worker := capacityFixtureChild(t, a, root, "child")
	child, err := store.Update(worker.RunID, func(s *Snapshot) error {
		s.Requests = []ModelRequest{{ID: "history", Messages: []Message{{ID: "m", Role: "assistant", Content: "original"}}}}
		resultValidationSource(t, s, "proof", "read", "builtin", "fixture-ready")
		resultValidationClaim(t, s, Result{Status: "success", EvidenceIDs: []string{"proof"}, Answers: []Answer{{Value: "fixture-ready", EvidenceIDs: []string{"proof"}}}})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := store.acquireStoreLock()
	if err != nil {
		t.Fatal(err)
	}
	full, err := store.loadRawLocked(child.Run.ID)
	if err == nil {
		full.Requests = []ModelRequest{{ID: "history", Messages: []Message{{ID: "m", Role: "assistant", Content: "original"}}}}
		full, err = store.externalizeRequestMessages(full)
	}
	if err == nil {
		err = store.savePreparedLocked(full)
	}
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Update(root, func(s *Snapshot) error {
		s.Assets = []Asset{{ID: "child-proof", Kind: "file", Value: "fixture", Coverage: "verified", Predicate: "fixture-ready", SourceRunID: child.Run.ID, EvidenceIDs: child.Result.EvidenceIDs}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return a, store, root, child
}

func TestLoadSourcePrefetchRechecksChildGeneration(t *testing.T) {
	a, store, root, child := sourcePrefetchFixture(t)
	defer a.CloseMCP()
	other, err := NewStore(store.root)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	store.afterUpdatePrefetch = func() {
		if _, err := other.Update(child.Run.ID, func(s *Snapshot) error { s.Actions[0].Result.ExitCode = 7; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	got, err := store.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if got.Assets[0].Coverage != "uncertain" {
		t.Fatalf("stale child candidate preserved %q coverage", got.Assets[0].Coverage)
	}
	if !store.updateReadMu.TryLock() {
		t.Fatal("source admission remained held after Load")
	}
	store.updateReadMu.Unlock()
}

func TestLoadSourcePrefetchRechecksCASBytesWithUnchangedGeneration(t *testing.T) {
	a, store, root, child := sourcePrefetchFixture(t)
	defer a.CloseMCP()
	f, err := os.Open(filepath.Join(store.root, child.Run.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var rawChild Snapshot
	err = decodeSnapshot(f, &rawChild)
	closeErr := f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	if len(rawChild.Requests) == 0 || len(rawChild.Requests[0].MessageRefs) == 0 {
		t.Fatal("fixture child has no CAS-backed provider history")
	}
	ref := rawChild.Requests[0].MessageRefs[0]
	path := filepath.Join(store.root, "request_messages", child.Run.ID, ref)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace(raw, []byte("original"), []byte("tampered"), 1)
	if bytes.Equal(raw, changed) {
		t.Fatal("fixture CAS body did not contain expected bytes")
	}
	hookCalled := false
	store.afterUpdatePrefetch = func() {
		hookCalled = true
		if err := os.WriteFile(path, changed, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		current, err := os.Stat(path)
		if err != nil || !sameGeneration(info, current) {
			t.Fatalf("CAS metadata changed: %v", err)
		}
	}
	got, err := store.Load(root)
	if !hookCalled {
		t.Fatal("root and child candidates were not prefetched")
	}
	if err != nil || got.Run.ID != root || got.Assets[0].Coverage != "uncertain" {
		t.Fatalf("tampered child CAS preserved derived state: id=%q coverage=%q err=%v", got.Run.ID, got.Assets[0].Coverage, err)
	}
}
