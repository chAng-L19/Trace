package agent

import (
	"encoding/json"
	"os"
	"sort"
	"sync"
	"testing"
	"time"
)

// Optional mixed-load measurements run only against copied historical fixtures.
// The writers append telemetry to independent synthetic runs in that same Store.
func TestHistoryMixedStoreMeasurements(t *testing.T) {
	dir, id := os.Getenv("TRACE_TEST_HISTORY_DIR"), os.Getenv("TRACE_TEST_HISTORY_RUN")
	if dir == "" || id == "" {
		t.Skip("requires an isolated historical Store copy")
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ids := make([]string, 5)
	for i := range ids {
		snap, err := store.Create("mixed history telemetry fixture", "", "")
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = snap.Run.ID
	}
	// Normalize first-read revocations and give baseline/candidate the same warm state.
	if _, err = store.Workspace(id); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	failures := make(chan error, 6)
	timings := make(chan time.Duration, 300)
	var writers sync.WaitGroup
	for _, writer := range ids {
		writers.Add(1)
		go func(run string) {
			defer writers.Done()
			<-start
			for i := 0; i < 60; i++ {
				begin := time.Now()
				err := store.AppendEvents(run, []Event{{Type: "model_stream", Summary: "mixed measurement"}})
				timings <- time.Since(begin)
				if err != nil {
					failures <- err
					return
				}
			}
		}(writer)
	}
	histories := make(chan []int64, 1)
	go func() {
		<-start
		rows := make([]int64, 0, 4)
		for i := 0; i < 4; i++ {
			begin := time.Now()
			if _, err := store.Workspace(id); err != nil {
				failures <- err
				break
			}
			rows = append(rows, time.Since(begin).Microseconds())
		}
		histories <- rows
	}()
	begin := time.Now()
	close(start)
	writers.Wait()
	history := <-histories
	close(timings)
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	samples := make([]int64, 0, 300)
	for duration := range timings {
		samples = append(samples, duration.Microseconds())
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	percentile := func(p int) int64 { return samples[(len(samples)*p+99)/100-1] }
	for _, run := range ids {
		snap, err := store.Load(run)
		if err != nil || len(snap.Events) != 60 {
			t.Fatalf("telemetry lost: events=%d err=%v", len(snap.Events), err)
		}
	}
	row := struct {
		Writers, Appends                           int
		Millis                                     int64
		AppendP50, AppendP95, AppendP99, AppendMax int64
		HistoryMicros                              []int64
		Store                                      StoreDiagnostics
	}{5, len(samples), time.Since(begin).Milliseconds(), percentile(50), percentile(95), percentile(99), samples[len(samples)-1], history, store.StoreDiagnostics()}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(string(raw))
}
