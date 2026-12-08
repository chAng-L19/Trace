package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestUpdateWithConcurrentSemanticAndTelemetryWriters(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			var store *Store
			var err error
			if backend == "sqlite" {
				store = sqliteTestStore(t)
			} else {
				store, err = NewStore(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
			}
			created, err := store.Create("concurrent updates", "", "")
			if err != nil {
				t.Fatal(err)
			}
			other, err := NewStore(store.root)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			history := make([]Event, 100)
			for i := range history {
				history[i] = Event{Type: "model_stream", Data: strings.Repeat("x", 1000)}
			}
			if err = store.AppendEvents(created.Run.ID, history); err != nil {
				t.Fatal(err)
			}
			var callbacks atomic.Int32
			var wg sync.WaitGroup
			start := make(chan struct{})
			failures := make(chan error, 3)
			for worker := 0; worker < 3; worker++ {
				wg.Add(1)
				go func(worker int) {
					defer wg.Done()
					<-start
					writer := store
					if worker == 1 {
						writer = other
					}
					for n := 0; n < 6; n++ {
						var err error
						if worker == 2 {
							err = writer.AppendEvents(created.Run.ID, []Event{{Type: "model_stream", Summary: fmt.Sprint(n)}})
						} else {
							_, err = writer.Update(created.Run.ID, func(s *Snapshot) error {
								callbacks.Add(1)
								s.Messages = append(s.Messages, Message{Role: "user", Content: fmt.Sprintf("%d/%d", worker, n)})
								addEvent(s, "semantic", "updated", nil)
								return nil
							})
						}
						if err != nil {
							failures <- err
							return
						}
					}
				}(worker)
			}
			close(start)
			wg.Wait()
			close(failures)
			for err := range failures {
				t.Fatal(err)
			}
			got, err := other.Load(created.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if callbacks.Load() != 12 || len(got.Messages) != 12 || got.Run.EventSeq != 118 || len(got.Events) != 118 {
				t.Fatalf("lost or replayed update: callbacks=%d messages=%d cursor=%d events=%d", callbacks.Load(), len(got.Messages), got.Run.EventSeq, len(got.Events))
			}
			for i, event := range got.Events {
				if event.Sequence != i+1 {
					t.Fatalf("cursor gap at %d: %+v", i, event)
				}
			}
		})
	}
}

func TestUpdatePrefetchConflictKeepsCallbackOnce(t *testing.T) {
	for _, change := range []string{"commit", "hide", "purge"} {
		t.Run(change, func(t *testing.T) {
			store, id := optimisticFixture(t)
			other, err := NewStore(store.root)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			store.afterUpdatePrefetch = func() {
				switch change {
				case "commit":
					_, err = other.Update(id, func(s *Snapshot) error {
						s.Run.Goal = "concurrent source"
						addEvent(s, "semantic", "other", nil)
						return nil
					})
				case "hide":
					err = other.Delete(id)
				case "purge":
					_, err = other.PurgeRun(id)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			got, err := store.Update(id, func(s *Snapshot) error {
				calls++
				if s.Run.Goal != "concurrent source" {
					t.Errorf("stale goal %q", s.Run.Goal)
				}
				addEvent(s, "semantic", "callback", nil)
				return nil
			})
			if change == "commit" {
				if err != nil || calls != 1 || got.Run.EventSeq != 2 {
					t.Fatalf("lost or replayed callback: calls=%d cursor=%d err=%v", calls, got.Run.EventSeq, err)
				}
			} else if err == nil || calls != 0 {
				t.Fatalf("deleted source reached callback: calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestUpdatePrefetchRevalidatesChildBeforeRejectedCallback(t *testing.T) {
	a, store := treeCapacityAgent(t, "json", MockProvider{})
	root := createTestRun(t, a)
	if _, err := a.SetPlan(root, []PlanTask{{ID: "read", Goal: "read fixture"}}); err != nil {
		t.Fatal(err)
	}
	_, w := capacityFixtureChild(t, a, root, "read")
	if err := settlementOperation(t, a, store, root, w, func(s *Snapshot) {
		resultValidationSource(t, s, "proof", "read", "builtin", "fixture-ready")
		resultValidationClaim(t, s, Result{Status: "success", EvidenceIDs: []string{"proof"}, Answers: []Answer{{Value: "fixture-ready", EvidenceIDs: []string{"proof"}}}})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.UpsertAsset(root, Asset{ID: "asset", Kind: "file", Value: "fixture", Coverage: "verified", Predicate: "fixture-ready", SourceRunID: w.RunID, EvidenceIDs: []string{"proof"}}); err != nil {
		t.Fatal(err)
	}
	other, err := NewStore(store.root)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	store.afterUpdatePrefetch = func() {
		if _, err := other.Update(w.RunID, func(s *Snapshot) error { s.Evidence[0].Content += "changed"; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	rejected := errors.New("callback rejected")
	calls := 0
	_, err = store.Update(root, func(s *Snapshot) error {
		calls++
		if s.Assets[0].Coverage != "uncertain" {
			t.Errorf("stale child remained verified: %+v", s.Assets[0])
		}
		return rejected
	})
	if !errors.Is(err, rejected) || calls != 1 {
		t.Fatalf("callback %d: %v", calls, err)
	}
	// Load would repair stale data itself; inspect committed bytes directly.
	raw, err := os.ReadFile(filepath.Join(store.root, root+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var persisted Snapshot
	if err = json.Unmarshal(raw, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.Assets[0].Coverage != "uncertain" {
		t.Fatal("source revocation was not durable before the rejected callback")
	}
}

func TestColdStreamIndexDoesNotBlockAnotherRun(t *testing.T) {
	store, a := optimisticFixture(t)
	second, err := store.Create("independent stream", "", "")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := NewStore(store.root)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err = os.Remove(filepath.Join(store.root, a+".display")); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	indexed, release := make(chan struct{}), make(chan struct{})
	store.beforeJSONIndex = func(id string) {
		if id == a {
			close(indexed)
			<-release
		}
	}
	doneA := make(chan error, 1)
	go func() { doneA <- store.AppendEvents(a, []Event{{Type: "model_stream", Summary: "A"}}) }()
	<-indexed
	doneB := make(chan error, 1)
	started := time.Now()
	go func() {
		if err := store.AppendEvents(second.Run.ID, []Event{{Type: "model_stream", Summary: "unique-visible-B"}}); err != nil {
			doneB <- err
			return
		}
		committed := time.Since(started)
		_, batch, err := reader.EventBatch(second.Run.ID, 0)
		if err == nil && (len(batch) != 1 || !strings.Contains(string(batch[0]), "unique-visible-B")) {
			err = errors.New("independent reader did not see the committed marker")
		}
		t.Logf("B committed in %s and first readable in %s while A index is held", committed, time.Since(started))
		doneB <- err
	}()
	var failure error
	select {
	case failure = <-doneB:
	case <-time.After(5 * time.Second):
		failure = errors.New("B blocked behind A cold display index")
	}
	close(release)
	if err := <-doneA; err != nil {
		t.Fatal(err)
	}
	if failure != nil {
		t.Fatal(failure)
	}
}
