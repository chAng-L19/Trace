package agent

import (
	"fmt"
	"strings"
	"testing"
)

// Use the same history and batch size for both backends. This measures Store
// commits, not provider generation time or a browser rendering result.
func BenchmarkStorePersistenceAB(b *testing.B) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, workload := range []string{"stream", "semantic", "mixed"} {
			b.Run(backend+"/"+workload, func(b *testing.B) {
				root := b.TempDir()
				store, err := NewStore(root)
				if err != nil {
					b.Fatal(err)
				}
				if backend == "sqlite" {
					if err = store.Close(); err != nil {
						b.Fatal(err)
					}
					if err = MigrateStoreToSQLite(root); err != nil {
						b.Fatal(err)
					}
					store, err = NewStore(root)
					if err != nil {
						b.Fatal(err)
					}
				}
				b.Cleanup(func() {
					if err := store.Close(); err != nil {
						b.Error(err)
					}
				})
				snap, err := store.Create("persistence comparison", "prompt", "")
				if err != nil {
					b.Fatal(err)
				}
				history := make([]Event, 10000)
				for i := range history {
					history[i] = Event{Type: "model_stream", Data: map[string]any{"request_id": "history", "delta": StreamDelta{Kind: "text", Text: strings.Repeat("x", 700)}}}
				}
				if err = store.AppendEvents(snap.Run.ID, history); err != nil {
					b.Fatal(err)
				}
				release := store.HoldEventView(snap.Run.ID)
				defer release()
				if _, _, err = store.EventBatch(snap.Run.ID, len(history)); err != nil {
					b.Fatal(err)
				}
				b.ReportAllocs()
				b.ResetTimer()
				for n := 0; n < b.N; n++ {
					if workload != "semantic" {
						if err = store.AppendEvents(snap.Run.ID, []Event{{Type: "model_stream", Data: StreamDelta{Kind: "text", Text: "live"}}}); err != nil {
							b.Fatal(err)
						}
					}
					if workload != "stream" {
						_, err = store.Update(snap.Run.ID, func(s *Snapshot) error {
							s.Run.Goal = fmt.Sprintf("semantic-%d", n)
							addEvent(s, "semantic", "updated", nil)
							return nil
						})
						if err != nil {
							b.Fatal(err)
						}
					}
				}
				b.StopTimer()
				metrics := store.StoreDiagnostics()
				b.Logf("diagnostics include fixture setup: %+v", metrics)
				expected := 10000 + b.N
				if workload == "mixed" {
					expected += b.N
				}
				reopened, err := NewStore(root)
				if err != nil {
					b.Fatal(err)
				}
				defer reopened.Close()
				run, events, err := reopened.EventBatch(snap.Run.ID, 10000)
				if err != nil || run.EventSeq != expected || len(events) != expected-10000 {
					b.Fatalf("cursor/tail mismatch: seq=%d events=%d expected=%d err=%v", run.EventSeq, len(events), expected, err)
				}
			})
		}
	}
}
