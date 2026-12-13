package agent

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func detachedPublicationView(t *testing.T, store *Store, id string) *storedView {
	t.Helper()
	file, err := os.Open(filepath.Join(store.root, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	v := &storedView{info: info}
	if err := v.retainSnapshot(raw); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSemanticPublicationRetainsDetachedSequenceHeaders(t *testing.T) {
	store, id := optimisticFixture(t)
	release := store.HoldEventView(id)
	defer release()
	snap, err := store.Update(id, func(s *Snapshot) error {
		s.Events = []Event{{Sequence: 9, Type: "newer"}, {Sequence: 3, Type: "older"}}
		s.Run.EventSeq = 9
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cached, ok := store.eventViews.Load(id)
	if !ok {
		t.Fatal("semantic publication did not retain reader view")
	}
	v := cached.(*storedView)
	if len(v.sequences) != 2 || v.sequences[0] != 9 || v.sequences[1] != 3 {
		t.Fatalf("missing headers: %v", v.sequences)
	}
	snap.Events[0].Sequence = 100
	v.indexEvents()
	if v.eventsErr != nil || v.eventsOrdered || v.sequences[0] != 9 {
		t.Fatal("sequence index changed ordering or aliases caller")
	}
	_, batch, err := store.EventBatch(id, 5)
	if err != nil || len(batch) != 1 {
		t.Fatalf("warm cursor: %d %v", len(batch), err)
	}
	cold, err := NewStore(store.root)
	if err != nil {
		t.Fatal(err)
	}
	_, again, err := cold.EventBatch(id, 5)
	if err != nil || len(again) != 1 || string(again[0]) != string(batch[0]) {
		t.Fatal("cold fallback disagrees with primed headers")
	}
}

func TestDirectorySyncFailurePublishesCacheAndNotifiesWithoutPruningHistory(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	created, err := store.Create("goal", "prompt", "hash")
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Update(created.Run.ID, func(snapshot *Snapshot) error {
		snapshot.Requests = []ModelRequest{{ID: "request", Messages: []Message{{Role: "user", Content: "old body"}}}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(store.root, "request_messages", created.Run.ID))
	if err != nil || len(entries) != 1 {
		t.Fatalf("request message body not stored: entries=%d err=%v", len(entries), err)
	}
	oldHash := entries[0].Name()
	changed := store.EventChanges(created.Run.ID)
	scheduled, unsubscribe := store.SubscribeScheduling(created.Run.ID)
	defer unsubscribe()
	syncErr := errors.New("injected directory sync failure")
	store.syncDirectory = func(string) error { return syncErr }
	_, err = store.Update(created.Run.ID, func(snapshot *Snapshot) error {
		snapshot.Run.Title = "published despite sync error"
		snapshot.Requests = []ModelRequest{{ID: "request", Messages: []Message{{Role: "user", Content: "new body"}}}}
		addEvent(snapshot, "task_completed", "published scheduling event", nil)
		return nil
	})
	if !errors.Is(err, syncErr) || !snapshotWasPublished(err) {
		t.Fatalf("directory sync error did not report published state: %v", err)
	}
	select {
	case <-changed:
	default:
		t.Fatal("published snapshot did not notify event readers")
	}
	select {
	case <-scheduled:
	default:
		t.Fatal("published snapshot did not notify scheduling readers")
	}
	observation, err := store.Observe(created.Run.ID)
	if err != nil || observation.Run.Title != "published despite sync error" {
		t.Fatalf("published observation cache did not advance: title=%q err=%v", observation.Run.Title, err)
	}
	loaded, err := store.Load(created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Run.Title != "published despite sync error" {
		t.Fatalf("published cache and JSON did not advance: %q", loaded.Run.Title)
	}
	if _, err = os.Stat(filepath.Join(store.root, "request_messages", created.Run.ID, oldHash)); err != nil {
		t.Fatalf("old request body was pruned after uncertain durability: %v", err)
	}
}

func TestEventViewReadersDoNotWaitForSnapshotDirectorySync(t *testing.T) {
	store, id := optimisticFixture(t)
	release := store.HoldEventView(id)
	defer release()
	syncEntered := make(chan struct{})
	syncRelease := make(chan struct{})
	var syncOnce sync.Once
	store.syncDirectory = func(string) error {
		syncOnce.Do(func() { close(syncEntered) })
		<-syncRelease
		return nil
	}
	updated := make(chan error, 1)
	go func() {
		_, err := store.Update(id, func(snapshot *Snapshot) error {
			snapshot.Run.Title = "directory sync in progress"
			addEvent(snapshot, "task_completed", "published before directory sync", nil)
			return nil
		})
		updated <- err
	}()
	select {
	case <-syncEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("snapshot publication did not reach directory sync")
	}
	read := make(chan struct{}, 1)
	go func() {
		store.EventChanges(id)
		read <- struct{}{}
	}()
	select {
	case <-read:
	case <-time.After(5 * time.Second):
		close(syncRelease)
		t.Fatal("event view reader waited for directory sync")
	}
	close(syncRelease)
	if err := <-updated; err != nil {
		t.Fatal(err)
	}
}

func TestAppendDirectorySyncErrorReportsPublishedSnapshot(t *testing.T) {
	store, id := optimisticFixture(t)
	changed := store.EventChanges(id)
	syncErr := errors.New("injected directory sync failure")
	store.syncDirectory = func(string) error { return syncErr }
	err := store.AppendEvents(id, []Event{{Type: "task_completed", Summary: "published"}})
	if !errors.Is(err, syncErr) || !errors.Is(err, ErrSnapshotPublished) {
		t.Fatalf("post-publication sync error lost its committed-state marker: %v", err)
	}
	select {
	case <-changed:
	default:
		t.Fatal("published append did not notify event readers")
	}
	_, events, err := store.EventBatch(id, 0)
	if err != nil || len(events) != 1 {
		t.Fatalf("published append not visible: events=%d err=%v", len(events), err)
	}
}

func TestPublicationColdReaderCannotReplacePrimedGeneration(t *testing.T) {
	store, id := optimisticFixture(t)
	release := store.HoldEventView(id)
	defer release()
	if err := store.AppendEvents(id, []Event{{Type: "historical"}}); err != nil {
		t.Fatal(err)
	}
	// Hold an earlier cold read at its post-decode publication boundary.
	before := detachedPublicationView(t, store, id)
	epoch := store.eventViewEpoch
	if err := store.AppendEvents(id, []Event{{Type: "new"}}); err != nil {
		t.Fatal(err)
	}
	primed, _ := store.eventViews.Load(id)
	after := detachedPublicationView(t, store, id)
	for _, cold := range []*storedView{before, after} {
		for _, cacheResult := range []bool{false, true} {
			if got := store.finishReadView(id, true, cacheResult, epoch, cold); got != primed {
				t.Fatal("cold reader ignored current primed view")
			}
			if got, _ := store.eventViews.Load(id); got != primed {
				t.Fatal("cold reader replaced primed view")
			}
		}
	}
	view := primed.(*storedView)
	if len(view.events) != 2 || len(view.sequences) != 2 || view.fields["events"] != nil {
		t.Fatal("telemetry publication lost prebuilt event index")
	}
}

func TestPublicationReplacesChangedCachePointerAtCommit(t *testing.T) {
	for _, semantic := range []bool{false, true} {
		t.Run(map[bool]string{false: "telemetry", true: "semantic"}[semantic], func(t *testing.T) {
			store, id := optimisticFixture(t)
			if _, err := store.viewFields(id, true); err != nil {
				t.Fatal(err)
			}
			original, _ := store.eventViews.Load(id)
			var interleaved *storedView
			store.beforePersist = func(string) {
				// A cold reader of the same committed generation finishes after
				// the writer captured its base but before rename. Pointer CAS is
				// insufficient here even without the rename/publication window.
				interleaved = detachedPublicationView(t, store, id)
				store.eventViewMu.Lock()
				store.eventViews.Store(id, interleaved)
				store.eventViewMu.Unlock()
			}
			defer func() { store.beforePersist = nil }()
			if semantic {
				if _, err := store.Update(id, func(s *Snapshot) error { addEvent(s, "semantic", "", nil); return nil }); err != nil {
					t.Fatal(err)
				}
			} else if err := store.AppendEvents(id, []Event{{Type: "model_stream"}}); err != nil {
				t.Fatal(err)
			}
			store.beforePersist = nil
			published, _ := store.eventViews.Load(id)
			if published == original || published == interleaved {
				t.Fatal("commit lost view to reader pointer replacement")
			}
			info, err := os.Stat(filepath.Join(store.root, id+".json"))
			if err != nil || !sameGeneration(published.(*storedView).info, info) {
				t.Fatalf("published cache not current: %v", err)
			}
			v, err := store.readViewFields(id, true, true)
			if err != nil || v != published {
				t.Fatalf("reader cold-loaded just-published generation: %v", err)
			}
			if !semantic && (len(v.events) != 1 || v.fields["events"] != nil) {
				t.Fatal("primed index lost at publication")
			}
		})
	}
}

func TestPublicationReaderSelectionWaitsForRenameAndCache(t *testing.T) {
	store, id := optimisticFixture(t)
	previous, err := store.viewFields(id, true)
	if err != nil {
		t.Fatal(err)
	}
	v, _, err := buildAppendedEvents(id, previous, []Event{{Type: "new"}})
	if err != nil {
		t.Fatal(err)
	}
	parts, err := v.snapshotParts()
	if err != nil {
		t.Fatal(err)
	}
	staged, err := store.stageSnapshot(parts...)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(staged.path)
	// Reproduce the exact rename->cache window, inside the production lock.
	store.eventViewMu.Lock()
	locked := true
	defer func() {
		if locked {
			store.eventViewMu.Unlock()
		}
	}()
	info, err := store.publishSnapshotLocked(id, staged)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	type result struct {
		view *storedView
		err  error
	}
	read := make(chan result, 1)
	go func() {
		close(started)
		got, err := store.readViewFields(id, true, true)
		read <- result{got, err}
	}()
	<-started
	select {
	case got := <-read:
		t.Fatalf("reader passed a locked rename/cache boundary: %v", got.err)
	case <-time.After(20 * time.Millisecond):
	}
	v.info = info
	store.eventViews.Store(id, v)
	store.observations.Store(id, &storedView{info: info, observation: v.observation})
	store.eventViewMu.Unlock()
	locked = false
	got := <-read
	if got.err != nil || got.view != v {
		t.Fatalf("reader selected rename/cache gap: %v", got.err)
	}
}

func TestPublicationColdCompletionRespectsReleaseAndDiskGeneration(t *testing.T) {
	for _, change := range []string{"release", "other-store", "purge"} {
		t.Run(change, func(t *testing.T) {
			store, id := optimisticFixture(t)
			cold := detachedPublicationView(t, store, id)
			epoch := store.eventViewEpoch
			switch change {
			case "release":
				store.ReleaseEventView(id)
			case "other-store":
				other, err := NewStore(store.root)
				if err != nil {
					t.Fatal(err)
				}
				if err := other.AppendEvents(id, []Event{{Type: "other"}}); err != nil {
					t.Fatal(err)
				}
			case "purge":
				if _, err := store.PurgeRun(id); err != nil {
					t.Fatal(err)
				}
			}
			store.finishReadView(id, true, true, epoch, cold)
			if _, exists := store.eventViews.Load(id); exists {
				t.Fatal("late cold completion cached a released/stale/purged view")
			}
		})
	}
}

func TestPublicationSemanticReleaseDoesNotResurrectView(t *testing.T) {
	store, id := optimisticFixture(t)
	if _, err := store.viewFields(id, true); err != nil {
		t.Fatal(err)
	}
	store.beforePersist = func(string) { store.ReleaseEventView(id) }
	defer func() { store.beforePersist = nil }()
	if _, err := store.Update(id, func(s *Snapshot) error { s.Run.Goal = "committed"; return nil }); err != nil {
		t.Fatal(err)
	}
	store.beforePersist = nil
	if _, exists := store.eventViews.Load(id); exists {
		t.Fatal("semantic commit resurrected released view")
	}
	observation, err := store.Observe(id)
	if err != nil || observation.Run.Goal != "committed" {
		t.Fatalf("semantic observation not published: %+v %v", observation.Run, err)
	}
}

func TestPublicationHeldReaderSurvivesUnrelatedReleaseFence(t *testing.T) {
	store, id := optimisticFixture(t)
	other, err := store.Create("other", "prompt", "hash")
	if err != nil {
		t.Fatal(err)
	}
	release := store.HoldEventView(id)
	defer release()
	cold := detachedPublicationView(t, store, id)
	epoch := store.eventViewEpoch
	store.ReleaseEventView(other.Run.ID)
	store.finishReadView(id, true, true, epoch, cold)
	if got, ok := store.eventViews.Load(id); !ok || got != cold {
		t.Fatal("unrelated release prevented held reader from caching")
	}
	release()
	store.finishReadView(id, true, true, epoch, cold)
	if _, ok := store.eventViews.Load(id); ok {
		t.Fatal("last reader release was undone")
	}
	resubscribe := store.HoldEventView(id)
	defer resubscribe()
	store.finishReadView(id, true, true, epoch, cold)
	if got, ok := store.eventViews.Load(id); !ok || got != cold {
		t.Fatal("new active reader could not reuse current immutable generation")
	}
}

func TestStoreDiagnosticsMeasuresStorePhases(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			var store *Store
			if backend == "sqlite" {
				store = sqliteTestStore(t)
			} else {
				var err error
				store, err = NewStore(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
			}
			snap, err := store.Create("private-diagnostic-payload", "private-prompt", "hash")
			if err != nil {
				t.Fatal(err)
			}
			id := snap.Run.ID
			if _, err = store.Update(id, func(s *Snapshot) error {
				s.Messages = append(s.Messages, Message{Role: "user", Content: "private-message"})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err = store.AppendEvents(id, []Event{{Type: "model_stream", Data: "private-stream"}}); err != nil {
				t.Fatal(err)
			}
			before, err := store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			beforeMetrics := store.StoreDiagnostics()
			var persisted []byte
			if backend == "json" {
				persisted, err = os.ReadFile(filepath.Join(store.root, id+".json"))
				if err != nil {
					t.Fatal(err)
				}
			}
			writes := 0
			store.beforePersist = func(string) { writes++ }
			defer func() { store.beforePersist = nil }()
			metrics := store.StoreDiagnostics()
			if writes != 0 || !reflect.DeepEqual(beforeMetrics, metrics) {
				t.Fatal("diagnostic read changed counters or persisted a Run")
			}
			after, err := store.Load(id)
			if err != nil || writes != 0 || !reflect.DeepEqual(before, after) {
				t.Fatal("diagnostic read changed Run state")
			}
			if backend == "json" {
				current, err := os.ReadFile(filepath.Join(store.root, id+".json"))
				if err != nil || string(current) != string(persisted) {
					t.Fatal("diagnostic read changed snapshot bytes")
				}
			}
			stages := map[string]StoreStageDiagnostic{}
			for _, row := range metrics.Stages {
				if row.Samples < 1 || row.DurationMicros < row.MaxDurationMicros || row.MaxDurationMicros < 0 {
					t.Fatalf("invalid stage counters: %+v", row)
				}
				stages[row.Stage] = row
			}
			if metrics.Backend != backend || metrics.Since.IsZero() || len(stages) > int(storeDiagnosticStageCount) {
				t.Fatal("missing or unbounded Store diagnostics")
			}
			for _, stage := range []string{"mutex_wait", "file_lock_wait", "load_verify", "save"} {
				if stages[stage].Samples == 0 {
					t.Fatalf("missing %s stage", stage)
				}
			}
			if backend == "json" {
				if stages["json_write_fsync"].MaxBytes != int64(len(persisted)) || stages["json_encode"].BytesTotal == 0 || stages["json_publish"].Samples == 0 {
					t.Fatal("snapshot staging bytes or stages not measured")
				}
			} else if stages["sqlite_commit"].Samples < 3 || stages["sqlite_write_commit"].Samples < 3 {
				t.Fatal("SQLite semantic/telemetry commits not measured")
			}
			// A rejected mutation must not produce another save sample or Run write.
			rejected := errors.New("private-rejection")
			if _, err = store.Update(id, func(*Snapshot) error { return rejected }); !errors.Is(err, rejected) {
				t.Fatal("callback error changed")
			}
			for _, row := range store.StoreDiagnostics().Stages {
				if row.Stage == "save" && row.Samples != stages["save"].Samples {
					t.Fatal("rejected callback counted as a save")
				}
			}
			if writes != 0 {
				t.Fatal("rejected callback wrote a Run")
			}
			raw, err := json.Marshal(metrics)
			if err != nil {
				t.Fatal(err)
			}
			for _, private := range []string{"private-", id, store.root} {
				if strings.Contains(string(raw), private) {
					t.Fatal("Store diagnostics contain content or identity")
				}
			}
			t.Logf("store_diagnostics=%s", raw)
		})
	}
}

func TestStoreDiagnosticsConcurrentReadDoesNotWaitForStore(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			var store *Store
			if backend == "sqlite" {
				store = sqliteTestStore(t)
			} else {
				var err error
				store, err = NewStore(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
			}
			snap, err := store.Create("private-concurrent-payload", "prompt", "hash")
			if err != nil {
				t.Fatal(err)
			}
			// The writer owns Store.mu and the file fence while the readers sample.
			entered, resume, finished := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			var once sync.Once
			store.beforePersist = func(string) { once.Do(func() { close(entered); <-resume }) }
			go func() { _, err := store.Update(snap.Run.ID, func(*Snapshot) error { return nil }); finished <- err }()
			defer func() {
				close(resume)
				if err := <-finished; err != nil {
					t.Error(err)
				}
				store.beforePersist = nil
			}()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("writer did not reach persistence")
			}
			read := make(chan StoreDiagnostics, 8)
			for i := 0; i < cap(read); i++ {
				go func() { read <- store.StoreDiagnostics() }()
			}
			for i := 0; i < cap(read); i++ {
				select {
				case metrics := <-read:
					if metrics.Backend != backend {
						t.Fatal("backend changed")
					}
				case <-time.After(5 * time.Second):
					t.Fatal("diagnostic reader waits for Store writer")
				}
			}
		})
	}
}

func TestPublicationPendingSyncConfirmedWithoutRepublishing(t *testing.T) {
	for _, publication := range []string{"semantic", "telemetry", "streamed", "direct"} {
		t.Run(publication, func(t *testing.T) {
			store, id := optimisticFixture(t)
			defer store.Close()
			// Bare Create leaves Result unmaterialized; verify it before arming faults.
			if _, err := store.Load(id); err != nil {
				t.Fatal(err)
			}
			a := &Agent{store: store}
			original := errors.New("original publication directory sync failure")
			current := original
			writes, syncs := 0, 0
			store.beforePersist = func(string) { writes++ }
			store.syncDirectory = func(path string) error {
				syncs++
				if current != nil {
					return current
				}
				return syncStoreDirectory(path)
			}
			t.Cleanup(func() { store.beforePersist = nil; store.syncDirectory = nil })
			if _, err := a.commitExecResourceObservations(id, nil); err != nil || writes != 0 || syncs != 0 {
				t.Fatalf("fixture still has a derived write or pending directory sync: writes=%d syncs=%d err=%v", writes, syncs, err)
			}
			publish := func() error {
				if publication == "semantic" {
					_, err := store.Update(id, func(s *Snapshot) error { addEvent(s, "task_completed", "published", nil); return nil })
					return err
				}
				if publication == "telemetry" {
					return store.AppendEvents(id, []Event{{Type: "task_completed", Summary: "published"}})
				}
				store.mu.Lock()
				defer store.mu.Unlock()
				unlock, err := store.acquireStoreLock()
				if err != nil {
					return err
				}
				defer unlock()
				snap, err := store.loadLocked(id)
				if err != nil {
					return err
				}
				addEvent(&snap, "task_completed", "published", nil)
				if publication == "streamed" {
					return store.saveLargeSnapshotLocked(snap)
				}
				raw, err := json.Marshal(snap)
				if err != nil {
					return err
				}
				staged, err := store.stageSnapshotLocked(id, raw)
				if err != nil {
					return err
				}
				defer os.Remove(staged.path)
				_, err = store.publishSnapshotLocked(id, staged)
				return err
			}
			if err := publish(); !errors.Is(err, original) || !errors.Is(err, ErrSnapshotPublished) || writes != 1 || syncs != 1 {
				t.Fatalf("publication did not retain its real directory failure: %v writes=%d syncs=%d", err, writes, syncs)
			}
			before, err := os.ReadFile(filepath.Join(store.root, id+".json"))
			if err != nil {
				t.Fatal(err)
			}
			view, err := store.Observe(id)
			if err != nil || view.Run.EventSeq != 1 {
				t.Fatalf("pending durability hid the published generation: %+v %v", view.Run, err)
			}
			rejected := errors.New("mutation rejected before publication")
			callbackReached := false
			_, err = store.Update(id, func(*Snapshot) error { callbackReached = true; return rejected })
			if !callbackReached || !errors.Is(err, rejected) {
				t.Fatalf("pending sync replaced an unrelated callback error: reached=%t err=%v", callbackReached, err)
			}
			current = errors.New("later directory confirmation failure")
			for range 4 {
				_, err := a.commitExecResourceObservations(id, nil)
				if !errors.Is(err, original) || !errors.Is(err, current) || !errors.Is(err, ErrSnapshotPublished) {
					t.Fatalf("no-change confirmation hid the original error: %v", err)
				}
			}
			if writes != 1 || syncs != 5 {
				t.Fatalf("confirmation republished or skipped synchronization: writes=%d syncs=%d", writes, syncs)
			}
			current = nil
			if _, err := a.commitExecResourceObservations(id, nil); err != nil {
				t.Fatal(err)
			}
			for range 4 {
				if _, err := a.commitExecResourceObservations(id, nil); err != nil {
					t.Fatal(err)
				}
			}
			after, err := os.ReadFile(filepath.Join(store.root, id+".json"))
			if err != nil || string(before) != string(after) || writes != 1 || syncs != 6 {
				t.Fatalf("confirmed publication kept syncing or changed bytes: writes=%d syncs=%d err=%v", writes, syncs, err)
			}
		})
	}
}

func TestPublicationSuccessfulSyncConfirmsEarlierRuns(t *testing.T) {
	store, id := optimisticFixture(t)
	defer store.Close()
	other, err := store.Create("other", "prompt", "hash")
	if err != nil {
		t.Fatal(err)
	}
	// Normalize both bare Creates before counting publication syncs.
	for _, runID := range []string{id, other.Run.ID} {
		if _, err := store.Load(runID); err != nil {
			t.Fatal(err)
		}
	}
	original := errors.New("earlier run directory sync failure")
	failing, syncs := true, 0
	store.syncDirectory = func(path string) error {
		syncs++
		if failing {
			return original
		}
		return syncStoreDirectory(path)
	}
	defer func() { store.syncDirectory = nil }()
	if _, err := store.Update(id, func(s *Snapshot) error { s.Run.Title = "published"; return nil }); !errors.Is(err, original) || !errors.Is(err, ErrSnapshotPublished) {
		t.Fatalf("missing initial publication failure: %v", err)
	}
	before, err := store.Load(id)
	if err != nil || before.Run.Title != "published" {
		t.Fatalf("sync injection did not reach the requested mutation: title=%q err=%v", before.Run.Title, err)
	}
	failing = false
	if _, err := store.Update(other.Run.ID, func(s *Snapshot) error { s.Run.Title = "later publication"; return nil }); err != nil {
		t.Fatal(err)
	}
	a := &Agent{store: store}
	for range 4 {
		after, err := a.commitExecResourceObservations(id, nil)
		if err != nil || valueHash(before) != valueHash(after) || syncs != 2 {
			t.Fatalf("successful root sync did not confirm the earlier run: syncs=%d err=%v", syncs, err)
		}
	}
}

func TestPublicationRenameFailureCreatesNoSyncObligation(t *testing.T) {
	store, id := optimisticFixture(t)
	defer store.Close()
	// The failed rename must target the mutation, not first-load derivation.
	if _, err := store.Load(id); err != nil {
		t.Fatal(err)
	}
	syncs := 0
	store.syncDirectory = func(string) error { syncs++; return errors.New("unexpected directory sync") }
	defer func() { store.syncDirectory = nil }()
	restore, failed := settlementRenameFailure(t, store, id)
	callbackReached := false
	_, err := store.Update(id, func(s *Snapshot) error { callbackReached = true; s.Run.Title = "not published"; return nil })
	restore()
	var rename *os.LinkError
	if !callbackReached || !*failed || !errors.As(err, &rename) || errors.Is(err, ErrSnapshotPublished) {
		t.Fatalf("pre-publication mutation rename failure was misclassified: reached=%t err=%v", callbackReached, err)
	}
	a := &Agent{store: store}
	for range 4 {
		if _, err := a.commitExecResourceObservations(id, nil); err != nil {
			t.Fatal(err)
		}
	}
	if syncs != 0 {
		t.Fatalf("failed rename created a directory sync obligation: %d", syncs)
	}
}
