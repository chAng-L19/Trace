package agent

import (
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
)

// End is relative to the end of the "events" key, so rewriting Run cannot
// shift it. Only Store-encoded arrays have the compact delimiters used here.
const workspaceBlockSize = 128

type workspaceEventIndex struct {
	Count  int
	Blocks []workspaceEventBlock `json:",omitempty"`
}

type workspaceEventBlock struct {
	End      int64
	Metadata int    `json:",omitempty"`
	Streams  int    `json:",omitempty"`
	Request  string `json:",omitempty"`
	Replay   bool   `json:",omitempty"`
}

type workspaceIndexHeader struct {
	Sequence int    `json:"sequence"`
	Type     string `json:"type"`
	Data     struct {
		Request string `json:"request_id"`
		Call    string `json:"call_id"`
	} `json:"data"`
}

// Store writes the remaining source arrays after events, actions and responses.
// Skip the indexed bodies and their closing brackets. If an imported layout or
// an old index doesn't match, the ordinary typed projection still checks them.
func (index *displayRecordIndex) workspaceSourceTail(source io.ReaderAt) bool {
	start := index.EventEnd
	for _, name := range []string{"actions", "responses"} {
		if spans := index.Spans[name]; len(spans) > 0 {
			start = max(start, spans[len(spans)-1].End+1)
		}
	}
	if start >= index.Generation.Size {
		return false
	}
	tail := io.NewSectionReader(source, start, index.Generation.Size-start)
	d := json.NewDecoder(io.MultiReader(strings.NewReader(`{"events":null`), tail))
	err := readJSONObject(d, func(name string) error {
		if workspaceSourceArray(name) {
			// Only the first element's presence matters, even for large evidence.
			return readJSONArray(d, func() error { return errWorkspaceSources }, nil)
		}
		var skipped snapshotJSON
		return d.Decode(&skipped)
	})
	return errors.Is(err, errWorkspaceSources)
}

// Only count frames with known visibility. Always replay ownership changes,
// including those before both tails, through workspaceEventWindow.add.
func (idx *workspaceEventIndex) add(row workspaceIndexHeader, end int64, err error) error {
	if err != nil {
		// Event.Data can legally be a scalar, array, or an unrelated object.
		var mismatch *json.UnmarshalTypeError
		if !errors.As(err, &mismatch) || (mismatch.Field != "data" && !strings.HasPrefix(mismatch.Field, "data.")) {
			return err
		}
	}
	if idx.Count%workspaceBlockSize == 0 {
		idx.Blocks = append(idx.Blocks, workspaceEventBlock{})
	}
	idx.Count++
	b := &idx.Blocks[len(idx.Blocks)-1]
	b.End = end
	switch row.Type {
	case "task_claimed":
	case "model_request", "action_started", "tool_result":
		b.Replay = true
		b.Metadata++
	case "tool_output", "tool_progress", "mcp_progress":
		b.Replay = true
	case "model_stream":
		if err != nil || row.Data.Call != "" || (b.Streams != 0 && b.Request != row.Data.Request) {
			b.Replay = true
			break
		}
		b.Request = row.Data.Request
		b.Streams++
	default:
		b.Metadata++
	}
	return nil
}

func (idx *workspaceEventIndex) extend(events []snapshotJSON) bool {
	if idx.Count < 0 || idx.Count > len(events) || len(idx.Blocks) != (idx.Count+workspaceBlockSize-1)/workspaceBlockSize {
		return false
	}
	end := int64(2) // :[
	if idx.Count > 0 {
		end = idx.Blocks[len(idx.Blocks)-1].End + 1 // comma
	}
	var row workspaceIndexHeader
	for _, raw := range events[idx.Count:] {
		row = workspaceIndexHeader{}
		end += int64(len(raw))
		err := json.Unmarshal(raw, &row)
		if idx.add(row, end, err) != nil {
			return false
		}
		end++
	}
	return true
}

// Walk sparse headers backwards, then feed retained ranges in source order to
// the original decoder. Later visible counts are lower bounds, so a mixed
// block can cost extra reads but cannot evict a candidate from either ring.
func (index *displayRecordIndex) workspaceEventReader(source io.ReaderAt, start int64, window *workspaceEventWindow) (io.Reader, int64) {
	idx := index.Workspace
	if idx == nil || len(idx.Blocks) == 0 || idx.Count <= 0 || len(idx.Blocks) != (idx.Count-1)/workspaceBlockSize+1 {
		return nil, 0
	}
	end := index.EventEnd - start - 1 // exclude the closing bracket
	if idx.Blocks[len(idx.Blocks)-1].End != end {
		return nil, 0
	}
	var sections []io.Reader
	var size int64
	metadata, live := 0, 0
	for i := len(idx.Blocks) - 1; i >= 0; i-- {
		b := idx.Blocks[i]
		first := int64(2)
		if i > 0 {
			first = idx.Blocks[i-1].End + 1
		}
		if first >= b.End || b.End > end || b.Metadata < 0 || b.Streams < 0 || b.Metadata+b.Streams > workspaceBlockSize {
			return nil, 0
		}
		streams := b.Streams
		if window.archived[b.Request] || window.settled[b.Request] {
			streams = 0
		}
		if b.Replay || (b.Metadata > 0 && metadata < 200) || (streams > 0 && live < 500) {
			if len(sections) != 0 {
				sections = append(sections, strings.NewReader(","))
				size++
			}
			sections = append(sections, io.NewSectionReader(source, start+first, b.End-first))
			size += b.End - first
		}
		metadata += b.Metadata
		live += streams
	}
	if size == end-2 {
		return nil, 0
	}
	sections = append(sections, strings.NewReader("["))
	slices.Reverse(sections)
	sections = append(sections, strings.NewReader("]"))
	return io.MultiReader(sections...), size + 2
}
