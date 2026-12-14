package agent

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode/utf8"
)

// A result shares one budget for disposable body, including object keys and
// array entries. Exact references and short state fields are charged separately
// by summaryInput's final wire estimate; they must not be lost to preview text.
const summaryToolBodyBytes = 2000

// Business names and source code are body, regardless of their length. Only
// known state fields and locator-shaped values can survive body exhaustion.
func summaryResultFact(key string, value any) bool {
	key = strings.ToLower(key)
	var number int64
	switch v := value.(type) {
	case json.Number:
		var err error
		number, err = v.Int64()
		if err != nil {
			return false
		}
	case float64:
		number = int64(v)
		if v != float64(number) {
			return false
		}
	case bool:
		if strings.HasSuffix(key, "_uncertain") {
			return true
		}
		switch key {
		case "eof", "truncated", "iserror", "mcp_is_error", "interrupted", "uncertain", "unknown", "success", "ok", "redacted":
			return true
		}
		return false
	case string:
		if len(v) > 512 || strings.ContainsAny(v, "\r\n\t") {
			return false
		}
		if key == "id" || key == "hash" || key == "sha256" || key == "source_sha256" || strings.HasSuffix(key, "_id") || strings.HasSuffix(key, "_ids") || strings.HasSuffix(key, "_hash") {
			return v != "" && !strings.ContainsAny(v, " ")
		}
		if key == "path" {
			return v != ""
		}
		if key == "error" || key == "worker_cleanup_error" {
			return true
		}
		if len(v) == 0 || len(v) > 64 {
			return false
		}
		for _, c := range v {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c == ':') {
				return false
			}
		}
		if strings.HasSuffix(key, "_status") || strings.HasSuffix(key, "_state") {
			return true
		}
		switch key {
		case "kind", "role", "status", "state", "outcome", "code", "error_code", "status_code":
			return true
		}
		return false
	default:
		return false
	}
	// Numeric protocol counters/codes are integers. State names, booleans,
	// nulls and containers do not acquire meaning merely from a field name.
	switch key {
	case "lines", "bytes", "offset", "end_offset", "next_offset":
		return number >= 0
	case "code", "exit_code", "error_code", "status_code", "status":
		return true
	}
	return false
}

// Bound the JSON-encoded preview, not only its unescaped characters. Tail text
// wins over the head so a final diagnostic survives even a small allocation.
func summaryResultText(text string, budget int) (string, int) {
	// JSON quoting adds at least two bytes, even before escaping.
	if len(text) <= budget-2 {
		raw, _ := json.Marshal(text)
		if len(raw) <= budget {
			return text, len(raw)
		}
	}
	const omitted = "\n[... omitted ...]\n"
	for n := min(len(text), budget-len(omitted)-2); n > 0; n /= 2 {
		head, tail := n/4, len(text)-(n-n/4)
		for head > 0 && !utf8.RuneStart(text[head]) {
			head--
		}
		for tail < len(text) && !utf8.RuneStart(text[tail]) {
			tail++
		}
		view := text[:head] + omitted + text[tail:]
		raw, _ := json.Marshal(view)
		if len(raw) <= budget {
			return view, len(raw)
		}
	}
	return "", 0
}

func summaryResultValue(value any, field string, budget *int, preview bool) (any, bool) {
	switch v := value.(type) {
	case summaryReferenceIDs, summaryProtocolString:
		return value, true
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		// Preview tail and stderr precede optional stdout/head text. Sorting also
		// makes wide-object selection stable across process restart.
		sort.Slice(keys, func(i, j int) bool {
			priority := func(key string) int {
				switch key {
				case "artifacts", "tail", "stderr":
					return 0
				case "head", "stdout":
					return 2
				}
				return 1
			}
			if a, b := priority(keys[i]), priority(keys[j]); a != b {
				return a < b
			}
			return keys[i] < keys[j]
		})
		out := map[string]any{}
		*budget = max(0, *budget-2)
		for _, key := range keys {
			before := *budget
			*budget = 0
			if len(key)+4 < before {
				raw, _ := json.Marshal(key)
				*budget = max(0, before-len(raw)-2)
			}
			item, keep := summaryResultValue(v[key], key, budget, preview || field == "preview")
			if keep {
				out[key] = item
			} else {
				*budget = before
			}
		}
		return out, len(out) > 0
	case []any:
		if field == "artifacts" {
			sort.SliceStable(v, func(i, j int) bool {
				a, _ := v[i].(map[string]any)
				b, _ := v[j].(map[string]any)
				return a["kind"] == "stderr" && b["kind"] != "stderr"
			})
		}
		var out []any
		*budget = max(0, *budget-2)
		for _, item := range v {
			before := *budget
			*budget = max(0, *budget-1)
			// Array entries are body, not repeated copies of the enclosing
			// scalar's protocol meaning (for example a numeric line count).
			view, keep := summaryResultValue(item, "", budget, preview)
			if keep {
				out = append(out, view)
			} else {
				*budget = before
			}
		}
		return out, len(out) > 0
	case string:
		// stdout/stderr can contain JSON strings; traverse the real object so
		// short nested business states/references survive a much larger body.
		if field == "stdout" || field == "stderr" {
			var nested any
			if decodeToolJSON([]byte(v), &nested) == nil {
				switch nested.(type) {
				case map[string]any, []any:
					return summaryResultValue(nested, field, budget, preview)
				}
			}
		}
		if summaryResultFact(field, v) {
			return v, true
		}
		allowance := *budget
		if preview && field == "text" {
			allowance = min(allowance, 256)
		}
		text, size := summaryResultText(v, allowance)
		*budget -= size
		return text, size > 0
	default:
		if summaryResultFact(field, value) && (field != "lines" || preview) {
			return value, true
		}
		if *budget == 0 {
			return nil, false
		}
		raw, _ := json.Marshal(value)
		if len(raw) > *budget {
			return nil, false
		}
		*budget -= len(raw)
		return value, true
	}
}

func summaryReadResult(fields map[string]json.RawMessage, source *Message, roots ...json.RawMessage) {
	if source == nil {
		return
	}
	var stdout string
	if json.Unmarshal(fields["stdout"], &stdout) != nil {
		return
	}
	var message map[string]json.RawMessage
	if stdout != "" {
		if json.Unmarshal([]byte(stdout), &message) != nil {
			return
		}
		var id, role string
		_ = json.Unmarshal(message["id"], &id)
		_ = json.Unmarshal(message["role"], &role)
		if id != source.ID || role != source.Role {
			return
		}
		// This is a known Message returned by a matching unpaged session_read,
		// not an arbitrary tool field whose spelling happens to be thinking.
		delete(message, "thinking")
		if source.Role == "tool" {
			if len(roots) > 0 && len(roots[0]) > 0 {
				message["content"], _ = json.Marshal("projected receipt; see bounded root source view")
				fields["session_read_source_view"] = roots[0]
			} else {
				message["content"], _ = json.Marshal(source.Content)
			}
		}
		view, _ := json.Marshal(message)
		fields["stdout"], _ = json.Marshal(string(view))
		return
	}
	var artifacts []ArtifactRef
	if json.Unmarshal(fields["artifacts"], &artifacts) != nil {
		return
	}
	archived := false
	for i := range artifacts {
		if artifacts[i].Kind == "stdout" {
			archived = true
			// CAS previews may contain fragments of the embedded reasoning.
			// Its reference remains; do not read the CAS just to summarize it.
			if preview := artifacts[i].Preview; preview != nil {
				preview.Head.Text, preview.Tail.Text = "", ""
			}
		}
	}
	if archived {
		fields["artifacts"], _ = json.Marshal(artifacts)
		var root json.RawMessage
		if len(roots) > 0 && len(roots[0]) > 0 {
			root = roots[0]
		} else {
			root = summaryRootSource(source, nil)
		}
		fields["session_read_source_view"] = root
	}
}

// A page of a projected read receipt still contains original encoded bytes.
// Keep its original locators, but label the visible source as a separate view.
func summaryReadPageContent(text string, source *Message, roots ...json.RawMessage) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &fields) != nil || fields == nil {
		return text
	}
	var stdout string
	if json.Unmarshal(fields["stdout"], &stdout) != nil {
		return text
	}
	var page map[string]json.RawMessage
	if json.Unmarshal([]byte(stdout), &page) != nil || page == nil {
		return text
	}
	var id string
	var encoded string
	if json.Unmarshal(page["message_id"], &id) != nil || id != source.ID || json.Unmarshal(page["data_base64"], &encoded) != nil {
		return text
	}
	delete(page, "data_base64")
	page["summary_view"], _ = json.Marshal("original page bytes omitted; offsets and hashes describe the original source, not this view")
	raw, _ := json.Marshal(page)
	fields["stdout"], _ = json.Marshal(string(raw))
	var root json.RawMessage
	if len(roots) > 0 && len(roots[0]) > 0 {
		root = roots[0]
	} else {
		root = summaryRootSource(source, nil)
	}
	fields["session_read_source_view"] = root
	raw, _ = json.Marshal(fields)
	return string(raw)
}

func summaryReadContent(text string, source *Message, roots ...json.RawMessage) string {
	if source == nil {
		return text
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &fields) != nil || fields == nil {
		return text
	}
	summaryReadResult(fields, source, roots...)
	raw, _ := json.Marshal(fields)
	return string(raw)
}

func summaryToolText(text string, readSource *Message, mask *strings.Replacer, assets ...bool) string {
	text = summaryReadContent(text, readSource)
	if mask != nil {
		text = maskMessageText(text, mask) // Mask decoded strings before any cuts.
	}
	var value any
	if decodeToolJSON([]byte(text), &value) != nil {
		view, _ := summaryResultText(text, summaryToolBodyBytes)
		return view
	}
	if len(assets) > 0 && assets[0] {
		summaryAssetsReferences(value)
	}
	budget := summaryToolBodyBytes
	view, _ := summaryResultValue(value, "", &budget, false)
	raw, _ := json.Marshal(view)
	return string(raw) + "\n[summary view; omitted body remains in the source message]"
}
