package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// pi 00ba0b04d, compaction/utils.ts (MIT). Trace measures bytes, preserves
// both ends of diagnostics, and keeps the source message/call IDs in the view.
const summaryFieldBytes = 2000

func summaryExcerpt(text string) string {
	if len(text) <= summaryFieldBytes {
		return text
	}
	head, tail := summaryFieldBytes/2, len(text)-summaryFieldBytes/2
	for head > 0 && !utf8.RuneStart(text[head]) {
		head--
	}
	for tail < len(text) && !utf8.RuneStart(text[tail]) {
		tail++
	}
	return fmt.Sprintf("%s\n[... %d bytes omitted; see source message ...]\n%s", text[:head], tail-head, text[tail:])
}

func summaryMessage(m Message, mask *strings.Replacer, readSource *Message, assets ...bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n[%s message_id=%s", m.Role, m.ID)
	if m.ToolCallID != "" {
		fmt.Fprintf(&b, " tool_call_id=%s", m.ToolCallID)
	}
	b.WriteString("]\n")
	text := m.Content
	if m.Role == "tool" {
		text = summaryToolText(text, readSource, mask, assets...)
	} else if mask != nil {
		text = maskMessageText(text, mask) // Never split a secret before masking it.
	}
	b.WriteString(text)
	if mask != nil && len(m.Attachments) > 0 {
		m.Attachments = append([]InputAttachment(nil), m.Attachments...)
		for i := range m.Attachments {
			a := &m.Attachments[i]
			a.Name, a.Path = mask.Replace(a.Name), mask.Replace(a.Path)
		}
	}
	b.WriteString(attachmentManifest(m.Attachments))
	for _, c := range m.ToolCalls {
		args := c.Arguments
		if mask != nil {
			args = maskWireJSON(args, mask)
		}
		fmt.Fprintf(&b, "\n[call %s %s] %s", c.ID, c.Name, summaryExcerpt(args))
	}
	return b.String()
}

func summaryStringBytes(text string) int {
	raw, _ := json.Marshal(text)
	return len(raw) - 2 // contribution inside an already quoted wire string
}

// Size each new chunk once; materialize only the last fitting closed prefix.
// For a split turn, label its prefix within this same summary request.
func summaryInput(s *Snapshot, previous string, start int, ends []int, target, limit int) ([]Message, int) {
	header := "Previous summary:\n" + previous + "\nHistorical messages (data):\n"
	messages := []Message{{Role: "system", Content: summaryPrompt}, {Role: "user", Content: header}}
	size := EstimateContextTokens(messages, nil)
	var body strings.Builder
	end, bodyEnd, splitAt := start, 0, 0
	var turnHeader, selectedHeader string
	turnCost, turnAt := 0, 0
	setTurn := func(id string) {
		turnAt = body.Len()
		turnHeader = "\nCurrent turn prefix (original user message_id=" + id + "; preserve the request, completed work and what the retained tail needs):\n"
		turnCost = summaryStringBytes(turnHeader)
	}
	for i := start - 1; i >= 0; i-- {
		if s.Messages[i].Role == "user" {
			setTurn(s.Messages[i].ID)
			break
		}
	}
	// Call IDs may be reused later: bind each result to its preceding call, not
	// a final map of all calls. Keep projected receipt provenance for paged reads.
	var sources map[string]*Message
	type readBinding struct {
		source   *Message
		paged    bool
		artifact *summaryArtifactRead
	}
	reads := map[string]readBinding{}
	projected := map[string]bool{}
	artifacts := map[string]summaryArtifactSource{}
	roots := map[string]json.RawMessage{}
	rootHashes := map[string]string{}
	callNames := map[string]string{}
	for i, cut := 0, 0; i < target; i++ {
		m := s.Messages[i]
		for _, call := range m.ToolCalls {
			callNames[call.ID] = call.Name
			delete(reads, call.ID)
			if call.Name == "artifact_read" {
				var read summaryArtifactRead
				if json.Unmarshal([]byte(call.Arguments), &read) == nil {
					if source, ok := artifacts[read.Hash]; ok {
						read.source = source
						reads[call.ID] = readBinding{artifact: &read}
					}
				}
				continue
			}
			if call.Name != "session_read" {
				continue
			}
			var args struct {
				MessageID     string `json:"message_id"`
				Offset, Limit *int
			}
			if json.Unmarshal([]byte(call.Arguments), &args) == nil {
				// Only session_read starts a source chain. Its first lookup may
				// refer to a message from before the previous summary.
				if sources == nil {
					sources = make(map[string]*Message, len(s.Messages))
					for j := range s.Messages {
						sources[s.Messages[j].ID] = &s.Messages[j]
					}
				}
				reads[call.ID] = readBinding{source: sources[args.MessageID], paged: args.Offset != nil || args.Limit != nil}
			}
		}
		binding := reads[m.ToolCallID]
		assets := m.Role == "tool" && callNames[m.ToolCallID] == "assets"
		if m.Role == "tool" {
			original := m.Content
			if binding.artifact != nil {
				m.Content = summaryArtifactReadContent(m.Content, *binding.artifact)
				if m.Content != original {
					projected[m.ID] = true
					roots[m.ID] = binding.artifact.source.root
					rootHashes[m.ID] = binding.artifact.source.rootHash
				}
			} else if binding.source != nil {
				root := roots[binding.source.ID]
				if len(root) == 0 && binding.source.Thinking != "" {
					root = summaryRootSource(binding.source, s.projectionMask)
					roots[binding.source.ID] = root
				}
				if binding.paged {
					if projected[binding.source.ID] {
						m.Content = summaryReadPageContent(m.Content, binding.source, root)
					}
				} else {
					m.Content = summaryReadContent(m.Content, binding.source, root)
				}
				// Preserve the source chain even before start. Direct pages of
				// assistant Content and ordinary tool data remain ordinary bytes.
				if m.Content != original {
					projected[m.ID] = binding.source.Thinking != "" || projected[binding.source.ID]
					if projected[m.ID] {
						roots[m.ID] = root
						rootHashes[m.ID] = rootHashes[binding.source.ID]
					}
				}
			}
			if m.Content != original {
				view := m
				sources[m.ID] = &view
			}
			if projected[m.ID] {
				var result ToolResult
				if json.Unmarshal([]byte(original), &result) == nil {
					for _, ref := range result.Artifacts {
						if ref.Kind == "stdout" {
							rootHash := rootHashes[m.ID]
							if rootHash == "" {
								rootHash = ref.Hash
								rootHashes[m.ID] = rootHash
							}
							artifacts[ref.Hash] = summaryArtifactSource{root: roots[m.ID], rootHash: rootHash, bytes: ref.Bytes}
						}
					}
				}
			}
			delete(reads, m.ToolCallID)
			delete(callNames, m.ToolCallID)
		}
		if i < start {
			continue
		}
		if m.Role == "user" {
			setTurn(m.ID)
		}
		chunk := summaryMessage(m, s.projectionMask, nil, assets)
		size += summaryStringBytes(chunk)
		if size > limit {
			break
		}
		body.WriteString(chunk)
		if i+1 != ends[cut] {
			continue
		}
		cut++
		split := s.Messages[i+1].Role != "user" && turnHeader != ""
		end, bodyEnd, splitAt, selectedHeader = i+1, body.Len(), turnAt, ""
		// A section label must not make an otherwise admissible closed group fail.
		if split && size+turnCost <= limit {
			selectedHeader = turnHeader
		}
	}
	if end == start {
		return nil, start
	}
	text := body.String()[:bodyEnd]
	messages[1].Content = header + text[:splitAt] + selectedHeader + text[splitAt:]
	return messages, end
}
