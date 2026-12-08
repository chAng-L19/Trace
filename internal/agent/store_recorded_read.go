package agent

import (
	"bufio"
	"container/heap"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func recordedRun(snap Snapshot, id string) error {
	if snap.Run.ID != id {
		return fmt.Errorf("snapshot identity mismatch: %s", id)
	}
	if snap.Run.Deleted {
		return os.ErrNotExist
	}
	return nil
}

func recordedJSON(ctx context.Context, source io.Reader, eventSequence, window int, details bool, through int) (Snapshot, error) {
	var snap Snapshot
	reader := bufio.NewReader(capacityContextReader{ctx, source})
	for {
		first, err := reader.ReadByte()
		if err != nil {
			return snap, err
		}
		if first == ' ' || first == '\n' || first == '\r' || first == '\t' {
			continue
		}
		if err = reader.UnreadByte(); err != nil {
			return snap, err
		}
		break
	}
	d := json.NewDecoder(reader)
	if first, _ := reader.Peek(1); len(first) == 1 && first[0] == 'n' {
		err := d.Decode(&snap)
		if err == nil {
			if _, end := d.Token(); end != io.EOF {
				err = errors.New("invalid trailing snapshot data")
			}
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return snap, err
	}
	ring := make(recordedEventWindow, 0, window)
	err := readJSONObject(d, func(name string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		switch strings.ToLower(name) {
		case "run":
			return d.Decode(&snap.Run)
		case "actions":
			if details {
				return d.Decode(&snap.Actions)
			}
		case "evidence":
			if details {
				return d.Decode(&snap.Evidence)
			}
		case "events":
			ring = ring[:0]
			snap.Events = nil
			return readJSONArray(d, func() error {
				if err := ctx.Err(); err != nil {
					return err
				}
				var event Event
				if err := d.Decode(&event); err != nil {
					return err
				}
				if eventSequence > 0 {
					if event.Sequence == eventSequence {
						snap.Events = append(snap.Events, event)
					}
					return nil
				}
				if window > 0 && event.Sequence <= through {
					if len(ring) < window {
						heap.Push(&ring, event)
					} else if event.Sequence > ring[0].Sequence {
						ring[0] = event
						heap.Fix(&ring, 0)
					}
				}
				return nil
			}, func() {})
		}
		return discardJSON(d)
	})
	if window > 0 {
		sort.Slice(ring, func(i, j int) bool { return ring[i].Sequence < ring[j].Sequence })
		after := max(0, snap.Run.EventSeq-window)
		for _, event := range ring {
			if event.Sequence > after && event.Sequence <= snap.Run.EventSeq {
				snap.Events = append(snap.Events, event)
			}
		}
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return snap, err
}

type recordedEventWindow []Event

func (w recordedEventWindow) Len() int           { return len(w) }
func (w recordedEventWindow) Less(i, j int) bool { return w[i].Sequence < w[j].Sequence }
func (w recordedEventWindow) Swap(i, j int)      { w[i], w[j] = w[j], w[i] }
func (w *recordedEventWindow) Push(v any)        { *w = append(*w, v.(Event)) }
func (w *recordedEventWindow) Pop() any          { v := (*w)[len(*w)-1]; *w = (*w)[:len(*w)-1]; return v }

func (s *Store) openRecordedJSON(ctx context.Context, id string) (*os.File, error) {
	if id == "" || strings.ContainsAny(id, "/\\") || id == "." || id == ".." {
		return nil, os.ErrNotExist
	}
	// Pin the immutable generation while migration is excluded. This read fence
	// deliberately skips purge recovery and provenance writes.
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		unlock, err := acquireFileLock(filepath.Join(s.root, ".store.lock"), false)
		if errors.Is(err, ErrRunLockBusy) {
			timer := time.NewTimer(10 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		defer unlock()
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		for _, name := range []string{sqliteStoreMarker, sqliteStoreName} {
			if _, err = os.Stat(filepath.Join(s.root, name)); err == nil {
				return nil, fmt.Errorf("store backend changed; reopen Store")
			} else if !os.IsNotExist(err) {
				return nil, err
			}
		}
		f, _, err := openRegularMigrationJSON(filepath.Join(s.root, id+".json"), false)
		return f, err
	}
}

// RecordedSnapshot reads only the selected Run's saved records. It never
// revalidates provenance, archives a report, reads CAS, or changes lifecycle.
func (s *Store) RecordedSnapshot(ctx context.Context, id string, eventSequence int) (Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	if !s.sqlite {
		f, err := s.openRecordedJSON(ctx, id)
		if err != nil {
			return Snapshot{}, err
		}
		defer f.Close()
		if s.beforeRecordedRead != nil {
			s.beforeRecordedRead(id)
		}
		snap, err := recordedJSON(ctx, f, eventSequence, 0, true, 0)
		if err == nil {
			err = recordedRun(snap, id)
		}
		return snap, err
	}
	db, err := s.sqliteDB()
	if err != nil {
		return Snapshot{}, err
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Snapshot{}, err
	}
	defer tx.Rollback()
	var raw []byte
	var overridden bool
	if err = tx.QueryRowContext(ctx, "SELECT run,result_override IS NOT NULL FROM run_headers WHERE id=?", id).Scan(&raw, &overridden); errors.Is(err, sql.ErrNoRows) {
		return Snapshot{}, os.ErrNotExist
	} else if err != nil {
		return Snapshot{}, err
	}
	if s.beforeRecordedRead != nil {
		s.beforeRecordedRead(id)
	}
	source := newSQLiteStateReader(ctx, tx, id)
	snap, err := recordedJSON(ctx, source, eventSequence, 0, true, 0)
	closeErr := source.Close()
	if err != nil {
		return Snapshot{}, err
	}
	if closeErr != nil {
		return Snapshot{}, closeErr
	}
	if overridden {
		snap.Run = Run{}
		snap.Events = nil
	}
	if err = json.Unmarshal(raw, &snap.Run); err != nil {
		return Snapshot{}, err
	}
	if err = recordedRun(snap, id); err != nil {
		return Snapshot{}, err
	}
	if eventSequence > 0 {
		var body []byte
		err = tx.QueryRowContext(ctx, "SELECT body FROM events WHERE run_id=? AND sequence=?", id, eventSequence).Scan(&body)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Snapshot{}, err
		}
		if err == nil {
			var event Event
			if err = json.Unmarshal(body, &event); err != nil {
				return Snapshot{}, err
			}
			snap.Events = append(snap.Events, event)
		}
	}
	return snap, tx.Commit()
}

// TimelineEvents pins the cursor and bounded raw event window in one immutable
// JSON generation or SQLite read transaction. The JSON fallback scans records
// with cancellation and retains only the requested window, never a full view.
func (s *Store) TimelineEvents(ctx context.Context, id string, window int) (Run, []Event, error) {
	if window < 1 || window > 500 {
		return Run{}, nil, fmt.Errorf("timeline window must be between 1 and 500")
	}
	if err := ctx.Err(); err != nil {
		return Run{}, nil, err
	}
	if !s.sqlite {
		f, err := s.openRecordedJSON(ctx, id)
		if err != nil {
			return Run{}, nil, err
		}
		defer f.Close()
		if s.beforeRecordedRead != nil {
			s.beforeRecordedRead(id)
		}
		cursor, err := recordedCursor(ctx, f)
		if err != nil {
			return Run{}, nil, err
		}
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			return Run{}, nil, err
		}
		snap, err := recordedJSON(ctx, f, 0, window, false, cursor)
		if err == nil && snap.Run.EventSeq != cursor {
			if _, err = f.Seek(0, io.SeekStart); err != nil {
				return Run{}, nil, err
			}
			snap, err = recordedJSON(ctx, f, 0, window, false, snap.Run.EventSeq)
		}
		if err == nil {
			err = recordedRun(snap, id)
		}
		return snap.Run, snap.Events, err
	}
	db, err := s.sqliteDB()
	if err != nil {
		return Run{}, nil, err
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Run{}, nil, err
	}
	defer tx.Rollback()
	var raw []byte
	err = tx.QueryRowContext(ctx, "SELECT run FROM run_headers WHERE id=?", id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, nil, os.ErrNotExist
	}
	if err != nil {
		return Run{}, nil, err
	}
	var run Run
	if err = json.Unmarshal(raw, &run); err != nil {
		return run, nil, err
	}
	if err = recordedRun(Snapshot{Run: run}, id); err != nil {
		return run, nil, err
	}
	if s.beforeRecordedRead != nil {
		s.beforeRecordedRead(id)
	}
	rows, err := tx.QueryContext(ctx, "SELECT body FROM events WHERE run_id=? AND sequence>? AND sequence<=? ORDER BY sequence", id, max(0, run.EventSeq-window), run.EventSeq)
	if err != nil {
		return run, nil, err
	}
	var events []Event
	for rows.Next() {
		var body []byte
		if err = rows.Scan(&body); err != nil {
			rows.Close()
			return run, nil, err
		}
		var event Event
		if err = json.Unmarshal(body, &event); err != nil {
			rows.Close()
			return run, nil, err
		}
		events = append(events, event)
	}
	err = rows.Err()
	closeErr := rows.Close()
	if err != nil {
		return run, nil, err
	}
	if closeErr != nil {
		return run, nil, closeErr
	}
	return run, events, tx.Commit()
}

// Run normally precedes events; legacy JSON may order fields differently.
// Read only through its cursor first, then scan this same pinned file. This
// keeps the selected sequence window bounded even with events above the cursor.
func recordedCursor(ctx context.Context, source io.Reader) (int, error) {
	d := json.NewDecoder(capacityContextReader{ctx, source})
	first, err := d.Token()
	if err != nil {
		return 0, err
	}
	if first != json.Delim('{') {
		return 0, errors.New("invalid run snapshot")
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return 0, err
		}
		if name, ok := key.(string); ok && strings.EqualFold(name, "run") {
			var run Run
			err = d.Decode(&run)
			return run.EventSeq, err
		}
		if err = discardJSON(d); err != nil {
			return 0, err
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return 0, errors.New("snapshot run is missing")
}
