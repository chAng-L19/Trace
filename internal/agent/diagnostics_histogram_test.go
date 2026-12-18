package agent

import (
	"testing"
)

func TestStoreDiagnosticsDurationBucketQuantiles(t *testing.T) {
	store := &Store{}
	row := &store.diagnostics.stages[storeFileLockHold]
	row.Samples, row.DurationMicros, row.MaxDurationMicros = 100, 250, 64
	histogram := &store.diagnostics.histograms[storeFileLockHold]
	histogram[1], histogram[2], histogram[7] = 94, 5, 1
	metrics := store.StoreDiagnostics()
	if len(metrics.Stages) != 1 {
		t.Fatalf("unexpected metrics: %+v", metrics)
	}
	got := metrics.Stages[0]
	if got.Stage != "file_lock_hold" || got.P50UpperMicros != 1 || got.P95UpperMicros != 3 || got.P99UpperMicros != 3 || got.MaxDurationMicros != 64 {
		t.Fatalf("quantile buckets changed: %+v", got)
	}
	metrics.Stages[0].Samples = 0
	if store.StoreDiagnostics().Stages[0].Samples != 100 {
		t.Fatal("diagnostic snapshot aliases counters")
	}
}

func TestStoreFenceHoldRecordsOnlyReleasedIntervals(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	store.diagnostics = storeDiagnosticCounters{}
	unlock, err := store.acquireStoreLock()
	if err != nil {
		t.Fatal(err)
	}
	// A held interval is absent until its actual release, matching other stages.
	before := store.StoreDiagnostics()
	for _, row := range before.Stages {
		if row.Stage == "file_lock_hold" {
			t.Fatal("incomplete interval was counted")
		}
	}
	unlock()
	for _, row := range store.StoreDiagnostics().Stages {
		if row.Stage == "file_lock_hold" {
			if row.Samples != 1 || row.P50UpperMicros < row.MaxDurationMicros {
				t.Fatalf("release not measured: %+v", row)
			}
			return
		}
	}
	t.Fatal("missing completed fence interval")
}
