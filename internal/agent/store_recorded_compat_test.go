package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRecordedCompatSQLiteLegacyAuthority(t *testing.T) {
	for _, overridden := range []bool{false, true} {
		t.Run(fmt.Sprintf("override=%t", overridden), func(t *testing.T) {
			s := sqliteTestStore(t)
			db := s.sqlitePool
			const id = "abcdabcdabcdabcdabcdabcdabcdabcd"
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := db.Exec(query, args...); err != nil {
					t.Fatal(err)
				}
			}
			state := `{"run":{"parent_task_id":"old-task","deleted":true},"actions":[{"request_id":"r","call_id":"c"}],"events":[{"sequence":1,"type":"action_started","summary":"state-only","data":{"request_id":"r","call_id":"c"}},{"sequence":2,"summary":"state-before-row"}]}`
			header := `{"id":"` + id + `","goal":"base","event_seq":3,"deleted":false}`
			exec("INSERT INTO runs(id,run,state,observation) VALUES(?,?,?,?)", id, []byte(header), []byte(state), []byte(`{}`))
			for seq := 2; seq <= 3; seq++ {
				exec("INSERT INTO events(run_id,sequence,body) VALUES(?,?,?)", id, seq, []byte(fmt.Sprintf(`{"sequence":%d,"summary":"row-%d"}`, seq, seq)))
			}
			goal, parent := "base", "old-task"
			stateOnly := []string{"state-only"}
			overlap := []string{"state-before-row", "row-2"}
			if overridden {
				// Store a real control header. The base runs.result_override stays NULL.
				exec("INSERT INTO run_control(run_id,run,result) VALUES(?,?,?)", id, []byte(`{"id":"`+id+`","goal":"control","event_seq":3}`), []byte(`{}`))
				goal, parent = "control", ""
				stateOnly = nil
				overlap = []string{"row-2"}
			}
			for _, tc := range []struct {
				seq       int
				summaries []string
			}{{0, nil}, {1, stateOnly}, {2, overlap}, {3, []string{"row-3"}}, {4, nil}} {
				t.Run(fmt.Sprintf("sequence=%d", tc.seq), func(t *testing.T) {
					got, err := s.RecordedSnapshot(context.Background(), id, tc.seq)
					if err != nil {
						t.Fatal(err)
					}
					if got.Run.ID != id || got.Run.Goal != goal || got.Run.ParentTaskID != parent || got.Run.Deleted || len(got.Actions) != 1 || got.Actions[0].CallID != "c" {
						t.Fatalf("header/actions: %+v %+v", got.Run, got.Actions)
					}
					var summaries []string
					for _, e := range got.Events {
						if e.Sequence != tc.seq {
							t.Fatalf("extra sequence %d", e.Sequence)
						}
						summaries = append(summaries, e.Summary)
					}
					if !slices.Equal(summaries, tc.summaries) {
						t.Fatalf("event summaries %q, want %q", summaries, tc.summaries)
					}
				})
			}
			_, events, err := s.TimelineEvents(context.Background(), id, 3)
			if err != nil || len(events) != 2 || events[0].Summary != "row-2" || events[1].Summary != "row-3" {
				t.Fatalf("raw timeline must remain table-only: %+v %v", events, err)
			}
		})
	}
}

func TestRecordedCompatSQLiteNullState(t *testing.T) {
	s := sqliteTestStore(t)
	snap, err := s.Create("from header", "", "")
	if err != nil {
		t.Fatal(err)
	}
	id := snap.Run.ID
	if err = s.AppendEvents(id, []Event{{Type: "model_stream", Summary: "from table"}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, state string
		invalid     bool
	}{{"null", " \t null \n", false}, {"trailing", "null true", true}} {
		t.Run(tc.name, func(t *testing.T) {
			if _, e := s.sqlitePool.Exec("UPDATE runs SET state=? WHERE id=?", []byte(tc.state), id); e != nil {
				t.Fatal(e)
			}
			got, e := s.RecordedSnapshot(context.Background(), id, 1)
			if tc.invalid {
				if e == nil {
					t.Fatal("accepted trailing data")
				}
				return
			}
			if e != nil || got.Run.ID != id || got.Run.Goal != "from header" || len(got.Events) != 1 || got.Events[0].Summary != "from table" {
				t.Fatalf("null state: %+v %+v %v", got.Run, got.Events, e)
			}
		})
	}
}

func TestRecordedCompatJSONUnorderedWindow(t *testing.T) {
	s, id := optimisticFixture(t)
	for _, tc := range []struct{ name, events string }{{"unordered", `[{"sequence":9},{"sequence":3}]`}, {"above-cursor", `[{"sequence":9},{"sequence":10},{"sequence":3}]`}} {
		t.Run(tc.name, func(t *testing.T) {
			// Field order is not part of the saved JSON contract.
			raw := `{"events":` + tc.events + `,"run":{"id":"` + id + `","event_seq":9}}`
			if err := os.WriteFile(filepath.Join(s.root, id+".json"), []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			run, events, err := s.TimelineEvents(context.Background(), id, 1)
			if err != nil || run.EventSeq != 9 || len(events) != 1 || events[0].Sequence != 9 {
				t.Fatalf("cursor %d, events %+v, err %v; want [9]", run.EventSeq, events, err)
			}
		})
	}
}

func TestRecordedCompatMigrationPinsAuthority(t *testing.T) {
	for _, kind := range []string{"snapshot", "timeline"} {
		t.Run(kind, func(t *testing.T) {
			old, id := optimisticFixture(t)
			root := old.root
			stale := migrationReopen(t, root, false)
			set := func(s *Store, value string) {
				t.Helper()
				_, err := s.Update(id, func(snap *Snapshot) error {
					snap.Run.Goal = value
					snap.Run.EventSeq = 1
					snap.Events = []Event{{Sequence: 1, Type: "model_stream", Summary: value}}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			read := func(s *Store) (Run, []Event, error) {
				if kind == "timeline" {
					return s.TimelineEvents(context.Background(), id, 1)
				}
				snap, err := s.RecordedSnapshot(context.Background(), id, 1)
				return snap.Run, snap.Events, err
			}
			check := func(s *Store, want string) {
				t.Helper()
				run, events, err := read(s)
				if err != nil || run.Goal != want || len(events) != 1 || events[0].Summary != want {
					t.Fatalf("want %q, got header %q, events %+v, err %v", want, run.Goal, events, err)
				}
			}
			set(old, "pinned")
			var current *Store
			old.beforeRecordedRead = func(string) {
				// Acquisition must end before decoding. Fail here rather than deadlocking a bad reader.
				unlock, err := acquireFileLock(filepath.Join(root, ".store.lock"), false)
				if err != nil {
					t.Fatal("scan still holds writer fence", err)
				}
				unlock()
				// Replace the original JSON inode; returning its old contents now actually requires the pinned fd.
				set(stale, "imported")
				path := filepath.Join(root, id+".json")
				raw := migrationFile(t, path)
				stop := errors.New("stop after marker")
				err = migrateStoreToSQLite(root, func() error {
					if e := os.WriteFile(filepath.Join(root, "sqlite-migration-json-backup", id+".json"), []byte("foreign backup"), 0600); e != nil {
						return e
					}
					return stop
				})
				if !errors.Is(err, stop) {
					t.Fatal(err)
				}
				migrationMissing(t, filepath.Join(root, sqliteStoreName))
				if _, _, err = read(stale); err == nil {
					t.Fatal("stale reader crossed marker before DB publication")
				}
				current = migrationReopen(t, root, true)
				set(current, "SQL update")
				if !bytes.Equal(migrationFile(t, path), raw) {
					t.Fatal("collision did not retain the imported JSON")
				}
				if _, _, err = read(stale); err == nil {
					t.Fatal("stale reader used retained JSON after publication")
				}
			}
			check(old, "pinned")
			if current == nil {
				t.Fatal("read did not interleave migration")
			}
			check(current, "SQL update")
		})
	}
}

func TestRecordedCompatDuplicateRunCursor(t *testing.T) {
	for _, tc := range []struct {
		name         string
		first, final int
	}{{"raised", 3, 9}, {"lowered", 9, 3}} {
		t.Run(tc.name, func(t *testing.T) {
			s, id := optimisticFixture(t)
			path := filepath.Join(s.root, id+".json")
			raw := fmt.Sprintf(`{"run":{"id":%q,"goal":"pinned","event_seq":%d},"events":[{"sequence":9},{"sequence":3}],"run":{"event_seq":%d}}`, id, tc.first, tc.final)
			if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			replacement := fmt.Sprintf(`{"run":{"id":%q,"goal":"next","event_seq":77},"events":[{"sequence":77}]}`, id)
			if err := os.WriteFile(path+".next", []byte(replacement), 0600); err != nil {
				t.Fatal(err)
			}
			s.beforeRecordedRead = func(string) {
				// Any pass that reopens the name now sees a different valid history.
				if err := os.Rename(path+".next", path); err != nil {
					t.Fatal(err)
				}
			}
			run, events, err := s.TimelineEvents(context.Background(), id, 1)
			if err != nil || run.ID != id || run.Goal != "pinned" || run.EventSeq != tc.final || len(events) != 1 || events[0].Sequence != tc.final {
				t.Fatalf("want pinned cursor and event %d; got %+v, %+v, %v", tc.final, run, events, err)
			}
			s.beforeRecordedRead = nil
			next, events, err := s.TimelineEvents(context.Background(), id, 1)
			if err != nil || next.Goal != "next" || next.EventSeq != 77 || len(events) != 1 || events[0].Sequence != 77 {
				t.Fatal("new read did not see replacement", next, events, err)
			}
		})
	}
}

func TestRecordedCompatFoldedFields(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			var s *Store
			if backend == "sqlite" {
				s = sqliteTestStore(t)
			} else {
				s = migrationReopen(t, t.TempDir(), false)
			}
			r, err := s.Create("seed", "", "")
			if err != nil {
				t.Fatal(err)
			}
			id := r.Run.ID
			raw := fmt.Sprintf(`{"EVENTS":[{"sequence":9,"summary":"old event"}],"RUN":{"id":%q,"event_seq":9,"goal":"folded"},"AcTiOnS":[{"call_id":"c"}],"EVIDENCE":[{"id":"e"}]}`, id)
			if backend == "sqlite" {
				// No control override: the header supplies id, state supplies the omitted fields.
				_, err = s.sqlitePool.Exec("UPDATE runs SET state=?,run=? WHERE id=?", []byte(raw), []byte(fmt.Sprintf(`{"id":%q}`, id)), id)
			} else {
				err = os.WriteFile(filepath.Join(s.root, id+".json"), []byte(raw), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.RecordedSnapshot(context.Background(), id, 9)
			if err != nil || got.Run.ID != id || got.Run.Goal != "folded" || got.Run.EventSeq != 9 || len(got.Events) != 1 || got.Events[0].Sequence != 9 || got.Events[0].Summary != "old event" || len(got.Actions) != 1 || got.Actions[0].CallID != "c" || len(got.Evidence) != 1 || got.Evidence[0].ID != "e" {
				t.Fatalf("folded recorded fields: %+v, %v", got, err)
			}
			if backend == "json" {
				run, events, err := s.TimelineEvents(context.Background(), id, 1)
				if err != nil || run.ID != id || run.EventSeq != 9 || len(events) != 1 || events[0].Sequence != 9 {
					t.Fatalf("folded prefix/window: %+v %+v %v", run, events, err)
				}
			}
		})
	}
}

func TestRecordedCompatCursorCancelsBeforeRun(t *testing.T) {
	const size = 1 << 20
	for _, tc := range []struct{ name, prefix string }{
		{"in-event", `{"events":[{"sequence":1,"summary":"` + strings.Repeat("x", size) + `"}]`},
		{"between-fields", `{"events":[]` + strings.Repeat(" ", size)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			source := &cancelRecordedReader{Reader: strings.NewReader(tc.prefix + `,"run":{"event_seq":9}}`), cancel: cancel}
			_, err := recordedCursor(ctx, source)
			if !errors.Is(err, context.Canceled) || source.bytes <= 4096 || source.bytes > 8192 {
				t.Fatalf("prefix scan: read %d bytes, err=%v; want bounded context.Canceled", source.bytes, err)
			}
		})
	}
}
