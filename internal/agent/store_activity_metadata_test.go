package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestWorkerTreeRepeatedMetadataMatchesSnapshot(t *testing.T) {
	at := time.Unix(1700000000, 0).UTC().Format(time.RFC3339)
	later := time.Unix(1700000010, 0).UTC().Format(time.RFC3339)
	for _, tc := range []struct {
		fields    string
		canonical bool
	}{
		{fmt.Sprintf(`"checks":[{"created_at":%q}],"check\u017f":[]`, at), false},
		{fmt.Sprintf(`"findings":[{"updated_at":%q}],"f\u0130ndings":[]`, at), true},
		{fmt.Sprintf(`"checks":[{"created_at":%q}],"checks":[]`, at), false},
		{fmt.Sprintf(`"findings":[{"updated_at":%q}],"findings":[{"updated_at":%q}]`, later, at), false},
		{fmt.Sprintf(`"checks":[{"created_at":%q}],"CHECKS":[{}]`, at), false},
		{fmt.Sprintf(`"worker_checkpoint":{"created_at":%q},"worker_checkpoint":null`, at), false},
		{fmt.Sprintf(`"worker_checkpoint":{"created_at":%q},"worker_checkpoint":{}`, at), false},
		{fmt.Sprintf(`"findings":[{"updated_at":%q}],"findings":null,"findings":[{}]`, at), false},
		{fmt.Sprintf(`"checks":[{"created_at":%q},{"created_at":%q}],"checks":[{}],"checks":[{},{}]`, at, later), false},
		{fmt.Sprintf(`"checks":[{"created_at":%q}],"checks":[],"findings":[{"updated_at":%q}]`, later, at), false},
	} {
		fields := tc.fields
		t.Run(fields, func(t *testing.T) {
			raw := []byte(`{"run":{"id":"source"},` + fields + `}`)
			var full Snapshot
			if err := decodeSnapshot(bytes.NewReader(raw), &full); err != nil {
				t.Fatal(err)
			}
			var want time.Time
			remember := func(v time.Time) {
				if v.After(want) {
					want = v
				}
			}
			if full.WorkerCheckpoint != nil {
				remember(full.WorkerCheckpoint.CreatedAt)
			}
			for _, row := range full.Checks {
				remember(row.CreatedAt)
			}
			for _, row := range full.Findings {
				remember(row.UpdatedAt)
			}
			index, err := buildDisplayRecordIndex(bytes.NewReader(raw), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if index.Canonical != tc.canonical || (index.ProgressAt == nil) != want.IsZero() || index.ProgressAt != nil && !index.ProgressAt.Equal(want) {
				t.Fatalf("progress=%v want=%v canonical=%v", index.ProgressAt, want, index.Canonical)
			}
		})
	}
}

func TestWorkerTreeRepeatedMetadataColdStore(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			s, root, child, _ := progressTreeFixture(t, backend)
			parent, err := s.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			original, err := json.Marshal(parent)
			if err != nil {
				t.Fatal(err)
			}
			suffix := fmt.Sprintf(`,"workers":[{"id":"w","task_id":"t","run_id":%q}],"checks":[{"created_at":"2023-11-14T22:13:20Z"}],"checks":[]}`, child)
			raw := append(append([]byte(nil), original[:len(original)-1]...), suffix...)
			if backend == "json" {
				err = os.WriteFile(filepath.Join(s.root, root+".json"), raw, 0600)
			} else {
				_, err = s.sqlitePool.Exec("UPDATE runs SET state=? WHERE id=?", raw, root)
			}
			if err != nil {
				t.Fatal(err)
			}
			dir := s.root
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			cold, err := NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer cold.Close()
			for pass := 0; pass < 2; pass++ {
				projection, err := cold.ActivityWorkspace(root)
				if err != nil {
					t.Fatal(err)
				}
				full, err := cold.Load(root)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(projection.Snapshot.Workers, full.Workers) {
					t.Fatalf("workers lost merged metadata: got=%+v want=%+v", projection.Snapshot.Workers, full.Workers)
				}
				_, rows, err := cold.ActivityWorkerTreeContext(context.Background(), projection)
				if err != nil || len(rows) != 2 || !rows[0].Available || rows[0].ParentVisit != 2 {
					t.Fatalf("rows=%+v err=%v", rows, err)
				}
				var after []byte
				if backend == "json" {
					after, err = os.ReadFile(filepath.Join(dir, root+".json"))
				} else {
					err = cold.sqlitePool.QueryRow("SELECT state FROM runs WHERE id=?", root).Scan(&after)
				}
				if err != nil || !bytes.Equal(after, raw) {
					t.Fatalf("display changed original: %v", err)
				}
			}
		})
	}
}

func TestWorkerTreeRepeatedMetadataWorkersMerge(t *testing.T) {
	for _, tail := range []string{`[{"id":"w"}]`, `[]`, `null`, `[{"visit":0}]`} {
		raw := `{"run":{"id":"root"},"workers":[{"id":"w","run_id":"child","task_id":"task","visit":3,"status":"running"}],"workers":` + tail + `}`
		var full Snapshot
		if err := decodeSnapshot(strings.NewReader(raw), &full); err != nil {
			t.Fatal(err)
		}
		index, err := buildDisplayRecordIndex(strings.NewReader(raw), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		var got []AgentWorker
		if err := json.Unmarshal(index.Fields["workers"], &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, full.Workers) {
			t.Fatalf("tail=%s got=%+v want=%+v", tail, got, full.Workers)
		}
	}
}

func TestWorkerTreeLegacyIndexCapacityFirstRead(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		t.Run(fmt.Sprint("mixed=", mixed), func(t *testing.T) {
			s, root, child, leaf := progressTreeFixture(t, "sqlite")
			ids := []string{root, child, leaf}
			want, err := (&Agent{store: s}).WorkerCapacityContext(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			states := map[string][]byte{}
			for _, id := range ids {
				var raw, hash []byte
				var state []byte
				if err := s.sqlitePool.QueryRow("SELECT state FROM runs WHERE id=?", id).Scan(&state); err != nil {
					t.Fatal(err)
				}
				states[id] = state
				if mixed && id == root {
					continue
				}
				if err := s.sqlitePool.QueryRow("SELECT state_hash,data FROM run_display_index WHERE run_id=?", id).Scan(&hash, &raw); err != nil {
					t.Fatal(err)
				}
				var index displayRecordIndex
				if err := json.Unmarshal(raw, &index); err != nil {
					t.Fatal(err)
				}
				index.Version = 1
				raw, err = json.Marshal(index)
				if err != nil {
					t.Fatal(err)
				}
				checksum := sha256.Sum256(raw)
				if _, err := s.sqlitePool.Exec("INSERT OR REPLACE INTO run_display_index(run_id,version,state_hash,data,checksum) VALUES(?,?,?,?,?)", id, 1, hash, raw, checksum[:]); err != nil {
					t.Fatal(err)
				}
			}
			dir := s.root
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			for pass := 0; pass < 2; pass++ {
				cold, err := NewStore(dir)
				if err != nil {
					t.Fatal(err)
				}
				got, err := (&Agent{store: cold}).WorkerCapacityContext(context.Background(), root)
				if err != nil || got != want {
					cold.Close()
					t.Fatalf("capacity-first read=%+v want=%+v err=%v", got, want, err)
				}
				for _, id := range ids {
					var version int
					var raw []byte
					if err := cold.sqlitePool.QueryRow("SELECT version FROM run_display_index WHERE run_id=?", id).Scan(&version); err != nil {
						t.Fatal(err)
					}
					if version != displayIndexVersion {
						t.Fatalf("index %s version=%d", id, version)
					}
					if err := cold.sqlitePool.QueryRow("SELECT state FROM runs WHERE id=?", id).Scan(&raw); err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(raw, states[id]) {
						t.Fatal("capacity migration changed authoritative state")
					}
				}
				if err := cold.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
