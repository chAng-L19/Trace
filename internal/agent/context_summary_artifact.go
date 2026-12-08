package agent

import (
	"encoding/json"
	"strings"
)

type summaryArtifactSource struct {
	root     json.RawMessage
	rootHash string
	bytes    int64
}

type summaryArtifactRead struct {
	Hash          string
	Offset, Limit int64
	source        summaryArtifactSource
}

// Only a real artifact_read of a previously projected stdout reaches here.
// Original ranges/hashes describe original bytes, never the visible projection.
func summaryArtifactReadContent(text string, read summaryArtifactRead) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &fields) != nil || fields == nil || len(read.source.root) == 0 {
		return text
	}
	var stdout string
	if json.Unmarshal(fields["stdout"], &stdout) != nil {
		return text
	}
	var page map[string]json.RawMessage
	if stdout != "" {
		if json.Unmarshal([]byte(stdout), &page) != nil || page == nil {
			return text
		}
		var hash string
		if json.Unmarshal(page["hash"], &hash) != nil || hash != read.Hash {
			return text
		}
		delete(page, "content")
		delete(page, "data_base64")
	} else {
		var result ToolResult
		if json.Unmarshal([]byte(text), &result) != nil || result.ExitCode != 0 || result.Error != "" {
			return text
		}
		archived := false
		for i := range result.Artifacts {
			ref := &result.Artifacts[i]
			if ref.Kind == "stdout" {
				archived = true
				if ref.Preview != nil {
					ref.Preview.Head.Text, ref.Preview.Tail.Text = "", ""
				}
			}
		}
		if !archived || read.Offset < 0 || read.Offset > read.source.bytes || read.Limit < 0 {
			return text
		}
		limit := read.Limit
		if limit == 0 {
			limit = 4096 // builtin default, distinct from Store.ReadArtifact's default
		}
		limit = min(limit, 64<<10)
		end := read.Offset + min(limit, read.source.bytes-read.Offset)
		// The known API computes these ranges from the original source size.
		page = map[string]json.RawMessage{}
		for key, value := range map[string]any{"hash": read.Hash, "bytes": read.source.bytes, "offset": read.Offset, "next_offset": end, "eof": end == read.source.bytes} {
			page[key], _ = json.Marshal(value)
		}
		fields["artifacts"], _ = json.Marshal(result.Artifacts)
	}
	page["summary_view"], _ = json.Marshal("original CAS page bytes omitted; ranges and hashes describe the original source, not this view")
	raw, _ := json.Marshal(page)
	fields["stdout"], _ = json.Marshal(string(raw))
	fields["session_read_source_view"] = read.source.root
	fields["session_read_root_hash"], _ = json.Marshal(read.source.rootHash)
	raw, _ = json.Marshal(fields)
	return string(raw)
}

// Build once from the root message's visible content, never a parent page's
// projected JSON. Every descendant shares these bounded object bytes.
func summaryRootSource(source *Message, mask *strings.Replacer) json.RawMessage {
	content := source.Content
	if mask != nil {
		content = maskMessageText(content, mask)
	}
	excerpt, _ := summaryResultText(content, 512)
	raw, _ := json.Marshal(map[string]string{"message_id": source.ID, "role": source.Role, "visible_excerpt": excerpt})
	return raw
}
