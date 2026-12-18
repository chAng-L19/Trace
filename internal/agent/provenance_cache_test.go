package agent

import (
	"fmt"
	"strings"
	"testing"
)

func newProvenanceCacheFixture(t *testing.T) (*Store, Snapshot) {
	t.Helper()
	_, store := newTestAgent(t, successProvider{})
	root, err := store.Create("provenance cache root", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return store, root
}

func createProvenanceCacheChild(t *testing.T, store *Store, rootID, name string, historyBytes int) Snapshot {
	t.Helper()
	taskID := "task-" + name
	child, err := store.Create("provenance cache child "+name, "", "")
	if err != nil {
		t.Fatal(err)
	}
	child, err = store.Update(child.Run.ID, func(s *Snapshot) error {
		s.Run.ParentRunID = rootID
		s.Run.ParentTaskID = taskID
		resultValidationSource(t, s, "proof-"+name, "exec", "exec", "flag{cache-"+name+"}")
		if historyBytes > 0 {
			s.Messages = append(s.Messages, Message{
				ID:      "history-message-" + name,
				Role:    "user",
				Content: strings.Repeat(name[:1], historyBytes),
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return child
}

func attachProvenanceCacheAssets(t *testing.T, store *Store, rootID string, children map[string]Snapshot, order []string) {
	t.Helper()
	_, err := store.Update(rootID, func(s *Snapshot) error {
		for name, child := range children {
			taskID := "task-" + name
			s.Workers = append(s.Workers, AgentWorker{
				ID:            "worker-" + name,
				TaskID:        taskID,
				RunID:         child.Run.ID,
				Status:        "completed",
				CleanupStatus: "completed",
			})
		}
		for i, name := range order {
			child, ok := children[name]
			if !ok {
				return fmt.Errorf("missing provenance child %q", name)
			}
			s.Assets = append(s.Assets, Asset{
				ID:           fmt.Sprintf("asset-%02d-%s", i, name),
				Kind:         "file",
				Value:        "fixture-" + name,
				Coverage:     "observed",
				EvidenceIDs:  []string{"proof-" + name},
				SourceRunID:  child.Run.ID,
				SourceTaskID: "task-" + name,
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func provenanceSourceVerifySamples(store *Store) int64 {
	for _, stage := range store.StoreDiagnostics().Stages {
		if stage.Stage == "source_verify" {
			return stage.Samples
		}
	}
	return 0
}

func TestProvenanceCacheTailEvictionKeepsReusablePrefix(t *testing.T) {
	store, root := newProvenanceCacheFixture(t)
	const payloadBytes = 6 << 20
	children := make(map[string]Snapshot, 3)
	for _, name := range []string{"A", "B", "C"} {
		child := createProvenanceCacheChild(t, store, root.Run.ID, name, payloadBytes)
		children[name] = child
		weight := store.provenanceSourceBytes(&child)
		if weight < payloadBytes || 2*weight > largeSnapshotBytes || 3*weight <= largeSnapshotBytes {
			t.Fatalf("fixture source weight %d does not exercise a two-fit, three-over-budget window", weight)
		}
	}
	attachProvenanceCacheAssets(t, store, root.Run.ID, children, []string{"A", "B", "C", "A", "B", "C", "A"})

	before := provenanceSourceVerifySamples(store)
	if _, err := store.Load(root.Run.ID); err != nil {
		t.Fatal(err)
	}
	if reads := provenanceSourceVerifySamples(store) - before; reads != 6 {
		t.Fatalf("tail eviction should retain A across the A/B/C walk (root plus five child reads), got %d source reads", reads)
	}
}

func TestProvenanceCacheOversizedSourceUsesOneChildWindow(t *testing.T) {
	store, root := newProvenanceCacheFixture(t)
	small := createProvenanceCacheChild(t, store, root.Run.ID, "small", 0)
	large := createProvenanceCacheChild(t, store, root.Run.ID, "large", largeSnapshotBytes+1)
	children := map[string]Snapshot{"small": small, "large": large}
	if weight := store.provenanceSourceBytes(&large); weight <= largeSnapshotBytes {
		t.Fatalf("large fixture must exceed the retained-source budget: %d", weight)
	}
	attachProvenanceCacheAssets(t, store, root.Run.ID, children, []string{"small", "large", "large", "small"})

	before := provenanceSourceVerifySamples(store)
	if _, err := store.Load(root.Run.ID); err != nil {
		t.Fatal(err)
	}
	if reads := provenanceSourceVerifySamples(store) - before; reads != 4 {
		t.Fatalf("oversized source should be reused only as the current child (root plus three child reads), got %d source reads", reads)
	}
}

func TestProvenanceCacheDoesNotSurviveSourceUpdateFence(t *testing.T) {
	store, root := newProvenanceCacheFixture(t)
	child := createProvenanceCacheChild(t, store, root.Run.ID, "freshness", 0)
	attachProvenanceCacheAssets(t, store, root.Run.ID, map[string]Snapshot{"freshness": child}, []string{"freshness"})

	before := provenanceSourceVerifySamples(store)
	first, err := store.Load(root.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if first.Assets[0].Coverage != "observed" {
		t.Fatalf("valid source did not retain its asset observation: %+v", first.Assets[0])
	}
	if reads := provenanceSourceVerifySamples(store) - before; reads != 2 {
		t.Fatalf("first load should verify root and child, got %d source reads", reads)
	}

	if _, err := store.Update(child.Run.ID, func(s *Snapshot) error {
		s.Actions[0].Result.ExitCode = 7
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before = provenanceSourceVerifySamples(store)
	updated, err := store.Load(root.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reads := provenanceSourceVerifySamples(store) - before; reads != 2 {
		t.Fatalf("load after child update should reread root and child, got %d source reads", reads)
	}
	if updated.Assets[0].Coverage != "uncertain" {
		t.Fatalf("updated child evidence was hidden by a prior transaction cache: %+v", updated.Assets[0])
	}
}
