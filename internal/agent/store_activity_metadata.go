package agent

import (
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"time"
)

// Revisit only repeated metadata with the same element reuse as Snapshot's
// decoder. Canonical snapshots keep their single-pass, constant-space stamps.
func mergeActivityMetadata(source io.ReaderAt, fields map[string]json.RawMessage, index *displayRecordIndex) error {
	r := &activityReader{Reader: io.NewSectionReader(source, 0, 1<<63-1), through: activityProjectionMaxBytes}
	d := json.NewDecoder(r)
	var workers []AgentWorker
	var checkpoint *struct {
		CreatedAt time.Time `json:"created_at"`
	}
	var checks []struct {
		CreatedAt time.Time `json:"created_at"`
	}
	var findings []struct {
		UpdatedAt time.Time `json:"updated_at"`
	}
	err := readJSONObject(d, func(name string) error {
		r.through = d.InputOffset() + activityProjectionMaxBytes
		switch activityFieldName(name) {
		case "workers":
			return readActivityMetadataArray(d, r, &workers)
		case "worker_checkpoint":
			return d.Decode(&checkpoint)
		case "checks":
			return readActivityMetadataArray(d, r, &checks)
		case "findings":
			return readActivityMetadataArray(d, r, &findings)
		default:
			return discardActivityJSON(d, r)
		}
	})
	if err != nil {
		return err
	}
	if _, present := fields["workers"]; present {
		raw, err := json.Marshal(workers)
		if err != nil {
			return err
		}
		fields["workers"] = raw
	}
	index.ProgressAt = nil
	remember := func(at time.Time) {
		if !at.IsZero() && (index.ProgressAt == nil || at.After(*index.ProgressAt)) {
			index.ProgressAt = &at
		}
	}
	if checkpoint != nil {
		remember(checkpoint.CreatedAt)
	}
	for _, row := range checks {
		remember(row.CreatedAt)
	}
	for _, row := range findings {
		remember(row.UpdatedAt)
	}
	return nil
}

func readActivityMetadataArray[T any](d *json.Decoder, r *activityReader, values *[]T) error {
	count, present := 0, false
	err := readJSONArray(d, func() error {
		r.through = d.InputOffset() + activityProjectionMaxBytes
		if count >= cap(*values) {
			var zero T
			*values = append(*values, zero)
		} else if count >= len(*values) {
			*values = (*values)[:count+1]
		}
		if err := d.Decode(&(*values)[count]); err != nil {
			return err
		}
		count++
		return nil
	}, func() { present = true })
	if err != nil {
		return err
	}
	if !present {
		*values = nil
	} else if count == 0 {
		*values = []T{}
	} else {
		*values = (*values)[:count]
	}
	return nil
}

// ASCII keys keep the normal fast path. Non-ASCII legacy keys use the same
// case folding as decodeSnapshotRequests, not Unicode lowercasing aliases.
func activityFieldName(name string) string {
	for _, r := range name {
		if r <= 127 {
			continue
		}
		typ := reflect.TypeOf(Snapshot{})
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			key := strings.Split(field.Tag.Get("json"), ",")[0]
			if field.PkgPath == "" && key != "" && key != "-" && strings.EqualFold(name, key) {
				return key
			}
		}
		return name
	}
	return strings.ToLower(name)
}
