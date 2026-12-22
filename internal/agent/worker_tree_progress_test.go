package agent

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestWorkerTreeProgressTimestampFields(t *testing.T) {
	at := time.Unix(1700000000, 0).UTC()
	for _, kind := range []string{"worker_checkpoint", "checks", "findings"} {
		expected, extension := "created_at", "updated_at"
		if kind == "findings" {
			expected, extension = extension, expected
		}
		for _, unknown := range []string{`"not-a-date"`, `42`, `{ "future": true }`} {
			t.Run(kind+"/"+unknown, func(t *testing.T) {
				record := fmt.Sprintf(`{"%s":%q,"%s":%s}`, expected, at.Format(time.RFC3339), extension, unknown)
				value := record
				if kind != "worker_checkpoint" {
					value = "[" + record + "]"
				}
				raw := fmt.Sprintf(`{"run":{"id":"source"},"%s":%s}`, kind, value)
				index, err := buildDisplayRecordIndex(strings.NewReader(raw), nil, nil)
				if err != nil {
					t.Fatalf("unrelated timestamp extension rejected: %v", err)
				}
				if index.ProgressAt == nil || !index.ProgressAt.Equal(at) {
					t.Fatalf("lost typed progress timestamp: %+v", index.ProgressAt)
				}
			})
		}
		t.Run(kind+"/extension_only", func(t *testing.T) {
			value := fmt.Sprintf(`{"%s":%q}`, extension, at.Format(time.RFC3339))
			if kind != "worker_checkpoint" {
				value = "[" + value + "]"
			}
			raw := fmt.Sprintf(`{"run":{"id":"source"},"%s":%s}`, kind, value)
			index, err := buildDisplayRecordIndex(strings.NewReader(raw), nil, nil)
			if err != nil || index.ProgressAt != nil {
				t.Fatalf("extension invented progress: %+v %v", index, err)
			}
		})
	}
	// The latest timestamp still wins across distinct record types.
	raw := fmt.Sprintf(`{"run":{"id":"source"},"worker_checkpoint":{"created_at":%q},"checks":[{"created_at":%q}],"findings":[{"updated_at":%q}]}`, at.Format(time.RFC3339), at.Add(time.Second).Format(time.RFC3339), at.Add(2*time.Second).Format(time.RFC3339))
	index, err := buildDisplayRecordIndex(strings.NewReader(raw), nil, nil)
	if err != nil || index.ProgressAt == nil || !index.ProgressAt.Equal(at.Add(2*time.Second)) {
		t.Fatalf("latest milestone=%+v err=%v", index, err)
	}
}
