package agent

import (
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Optional measurements use a copied, frozen historical Store. They do not
// launch providers or tools, force GC, or infer a leak from allocation counts.
func TestLongHistoryReadMeasurements(t *testing.T) {
	dir, id := os.Getenv("TRACE_TEST_HISTORY_DIR"), os.Getenv("TRACE_TEST_HISTORY_RUN")
	if dir == "" || id == "" {
		t.Skip("requires an isolated historical Store copy")
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for n := 0; n < 8; n++ {
		started := time.Now()
		snapshot, err := store.Workspace(id)
		if err != nil {
			t.Fatal(err)
		}
		var memory runtime.MemStats
		runtime.ReadMemStats(&memory)
		rss := "unavailable"
		if raw, err := os.ReadFile("/proc/self/status"); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				if strings.HasPrefix(line, "VmRSS:") {
					rss = strings.TrimSpace(strings.TrimPrefix(line, "VmRSS:"))
					break
				}
			}
		}
		row := struct {
			Iteration, Events, Requests  int
			Millis                       int64
			HeapAlloc, TotalAlloc, NumGC uint64
			RSS                          string
		}{n, len(snapshot.Events), len(snapshot.Requests), time.Since(started).Milliseconds(), memory.HeapAlloc, memory.TotalAlloc, uint64(memory.NumGC), rss}
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		t.Log(string(raw))
	}
}
