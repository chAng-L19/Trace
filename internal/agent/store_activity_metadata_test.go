package agent

import (
	"bytes"
	"context"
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
	for _, fields := range []string{
		fmt.Sprintf(`"checks":[{"created_at":%q}],"checks":[]`, at),
		fmt.Sprintf(`"findings":[{"updated_at":%q}],"findings":[{"updated_at":%q}]`, later, at),
		fmt.Sprintf(`"checks":[{"created_at":%q}],"CHECKS":[{}]`, at),
		fmt.Sprintf(`"worker_checkpoint":{"created_at":%q},"worker_checkpoint":null`, at),
		fmt.Sprintf(`"worker_checkpoint":{"created_at":%q},"worker_checkpoint":{}`, at),
		fmt.Sprintf(`"findings":[{"updated_at":%q}],"findings":null,"findings":[{}]`, at),
		fmt.Sprintf(`"checks":[{"created_at":%q},{"created_at":%q}],"checks":[{}],"checks":[{},{}]`, at, later),
		fmt.Sprintf(`"checks":[{"created_at":%q}],"checks":[],"findings":[{"updated_at":%q}]`, later, at),
	} {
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
			if index.Canonical || (index.ProgressAt == nil) != want.IsZero() || index.ProgressAt != nil && !index.ProgressAt.Equal(want) {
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
