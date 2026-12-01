package agent

import (
	"fmt"
	"sort"
	"strings"
)

// A nil selection preserves auto delivery of small external directories.
// Non-core builtins use the same selection as external tools.
type ToolSelection struct {
	IDs        []string          `json:"ids"`
	MCPServers map[string]string `json:"mcp_servers,omitempty"` // Selected registration ID -> owning server.
}

// Capture ownership from live registrations, or carry it forward for a retained
// selection. IDs are opaque (including MCP method bridge IDs).
func (r *ToolRegistry) selection(ids []string, previous *ToolSelection) *ToolSelection {
	next := &ToolSelection{IDs: ids}
	for _, id := range ids {
		var server string
		if tool, ok := r.Lookup(id); ok {
			if tool.Adapter == "mcp" {
				server = tool.ServerName
			}
		} else if previous != nil {
			server = previous.MCPServers[id]
		}
		if server != "" {
			if next.MCPServers == nil {
				next.MCPServers = map[string]string{}
			}
			next.MCPServers[id] = server
		}
	}
	return next
}

func (r *ToolRegistry) disabledSelection(s *ToolSelection, id string) bool {
	server, known := s.MCPServers[id]
	return r.disabledLocal[id] || (known && r.disabledMCP[server])
}

type ToolMatch struct {
	ID           string `json:"id"`
	Description  string `json:"description"`
	Adapter      string `json:"adapter"`
	Server       string `json:"server,omitempty"`
	RemoteName   string `json:"remote_name,omitempty"`
	RemoteMethod string `json:"remote_method,omitempty"`
	LocalName    string `json:"local_name,omitempty"`
}
type ToolSearchResult struct {
	Tools      []ToolMatch `json:"tools"`
	Total      int         `json:"total"`
	NextOffset int         `json:"next_offset"`
}

func externalTool(t RegisteredTool) bool { return t.Adapter == "mcp" || t.Adapter == "local" }

// Schema selection never grants execution admission.
func selectableTool(t RegisteredTool) bool { return t.Adapter == "builtin" || externalTool(t) }

func coreTool(t RegisteredTool) bool {
	if t.Adapter != "builtin" {
		return t.Adapter == "exec"
	}
	switch t.Definition.Function.Name {
	case "tool_search", "tool_select", "session_read", "artifact_read", "read", "edit", "write", "verification_status", "read_skill":
		return true
	}
	return false
}

func stageTools(s *Snapshot) []string {
	var ids []string
	if s.Run.Responsibility == ResponsibilityCoordinator || len(s.Plan.Tasks) > 0 {
		ids = append(ids, "plan", "worker_dispatch", "worker_wait", "worker_message")
	}
	if s.WorkerContext != nil {
		ids = append(ids, "worker_message", "worker_yield")
		ids = append(ids, s.WorkerContext.RequiredToolIDs...)
	}
	if len(s.Requirements) > 0 {
		ids = append(ids, "evidence_check")
	}
	return ids
}

func toolMatch(t RegisteredTool) ToolMatch {
	return ToolMatch{ID: t.Definition.Function.Name, Description: chainSearchPreview(t.Definition.Function.Description, 180), Adapter: t.Adapter, Server: t.ServerName, RemoteName: t.RemoteName, RemoteMethod: t.RemoteMethod, LocalName: t.LocalName}
}

func (a *Agent) SearchTools(query string, offset, limit int) (ToolSearchResult, error) {
	if offset < 0 || limit < 0 || limit > 50 {
		return ToolSearchResult{}, fmt.Errorf("offset must be non-negative and limit must be 0..50")
	}
	if limit == 0 {
		limit = 10
	}
	var matches []ToolMatch
	total := 0
	terms := strings.Fields(strings.ToLower(query))
	for _, t := range a.registry.Tools() {
		if !selectableTool(t) {
			continue
		}
		haystack := strings.ToLower(t.Definition.Function.Name + " " + t.Definition.Function.Description + " " + t.RemoteName + " " + t.LocalName + " " + t.ServerName)
		matched := true
		for _, term := range terms {
			if !strings.Contains(haystack, term) {
				matched = false
				break
			}
		}
		if matched {
			if total >= offset && len(matches) < limit {
				matches = append(matches, toolMatch(t))
			}
			total++
		}
	}
	return ToolSearchResult{Tools: matches, Total: total, NextOffset: min(offset, total) + len(matches)}, nil
}

func (a *Agent) selectedDefinitions(selection *ToolSelection, stage ...string) ([]ToolDefinition, error) {
	selected := map[string]bool{}
	for _, id := range stage {
		if t, ok := a.registry.Lookup(id); ok && t.Adapter == "builtin" {
			selected[id] = true
		}
	}
	if selection != nil {
		for _, id := range selection.IDs {
			if _, ok := a.registry.Lookup(id); !ok && !a.registry.disabledSelection(selection, id) {
				return nil, fmt.Errorf("selected tool is no longer registered: %s", id)
			}
			selected[id] = true
		}
	}
	var result []ToolDefinition
	for _, t := range a.registry.Tools() {
		if coreTool(t) || selected[t.Definition.Function.Name] || selection == nil && externalTool(t) {
			result = append(result, t.Definition)
		}
	}
	return result, nil
}

const deferredToolHint = "\n\nTool schemas are loaded on demand. tool_search pages the directory; tool_select adds stable IDs for the next request, subject to runtime admission.\n"

func (a *Agent) modelTools(s *Snapshot, catalog string, runtime ...string) ([]ToolDefinition, string, error) {
	switch s.Run.ToolSchema.Mode {
	case "", "auto":
	case "deferred", "narrow":
		if s.Run.ToolSelection == nil {
			return nil, "", fmt.Errorf("saved %s tool schema selection is missing", s.Run.ToolSchema.Mode)
		}
	default:
		return nil, "", fmt.Errorf("unknown saved tool schema mode: %s", s.Run.ToolSchema.Mode)
	}
	c, err := normalizeContext(s.Run.Context)
	if err != nil {
		return nil, "", err
	}
	if s.Run.ToolSelection == nil {
		visible, _ := a.selectedDefinitions(nil, stageTools(s)...)
		all := a.runToolDefinitions(s.Run, visible)
		// Auto exposes discovery through the tool definitions themselves. Only
		// add the directory notice when projecting an explicit/deferred selection.
		fixed := appendContextHistory(s, contextPrefix(s, contextSystem(s, catalog)), []Message{{Role: "user", Content: s.Run.Goal}}, runtime)
		if EstimateContextTokens(fixed, all) <= contextInputLimit(c) {
			return all, "", nil
		}
		core, _ := a.selectedDefinitions(&ToolSelection{}, stageTools(s)...)
		core = a.runToolDefinitions(s.Run, core)
		if len(core) == len(all) {
			return all, "", nil
		}
		// A schema-only overflow defers the entire external directory. No guessed
		// relevance filter can hide an otherwise available capability.
		s.Run.ToolSelection = &ToolSelection{IDs: []string{}}
		addEvent(s, "tool_directory_deferred", "外部工具 schema 按需加载，完整目录保留", map[string]int{"auto_projected": len(all), "base": len(core)})
	}
	definitions, err := a.selectedDefinitions(s.Run.ToolSelection, stageTools(s)...)
	return a.runToolDefinitions(s.Run, definitions), deferredToolHint, err
}

func (a *Agent) SelectTools(id string, ids []string, replace bool) (Snapshot, error) {
	snapshot, err := a.store.Load(id)
	if err != nil {
		return Snapshot{}, err
	}
	workerContext := a.workerContextProjection(&snapshot)
	inherited, err := a.inheritedContextLedger(&snapshot)
	if err != nil {
		return Snapshot{}, err
	}
	return a.store.Update(id, func(s *Snapshot) error {
		selected := map[string]bool{}
		if !replace {
			if current := s.Run.ToolSelection; current != nil {
				for _, id := range current.IDs {
					selected[id] = true
				}
			} else if mode := s.Run.ToolSchema.Mode; mode == "" || mode == "auto" {
				// Nil means auto-visible externals, not an explicitly empty selection.
				// Core and stage tools still come from the next request's projection.
				for id, tool := range a.registry.tools {
					if externalTool(tool) && a.registry.permitsRunTool(s.Run, id, tool.Adapter) {
						selected[id] = true
					}
				}
			}
		}
		for _, id := range ids {
			// A disabled identity may survive this run's save, never enter a new selection.
			if s.Run.ToolSelection != nil && a.registry.disabledSelection(s.Run.ToolSelection, id) && hasString(s.Run.ToolSelection.IDs, id) {
				selected[id] = true
				continue
			}
			t, ok := a.registry.Lookup(id)
			if !ok || !selectableTool(t) {
				return fmt.Errorf("unknown selectable tool ID: %s", id)
			}
			selected[id] = true
		}
		nextIDs := make([]string, 0, len(selected))
		for id := range selected {
			nextIDs = append(nextIDs, id)
		}
		sort.Strings(nextIDs)
		next := a.registry.selection(nextIDs, s.Run.ToolSelection)
		definitions, err := a.selectedDefinitions(next, stageTools(s)...)
		if err != nil {
			return err
		}
		c, err := normalizeContext(s.Run.Context)
		if err != nil {
			return err
		}
		s.workerContextMessage = workerContext
		planner, _ := plannerContextFrom(s)
		runtime := planner + verificationContext(s) + contextLedgerContext(s, inherited) + a.stageModelContext() + a.reconContext(s)
		fixed := appendContextHistory(s, contextPrefix(s, contextSystem(s, a.skillCatalog()+deferredToolHint)), []Message{{Role: "user", Content: s.Run.Goal}}, []string{runtime})
		projectedRun := s.Run
		projectedRun.ToolSelection = next
		if EstimateContextTokens(fixed, a.runToolDefinitions(projectedRun, definitions)) > contextInputLimit(c) {
			return fmt.Errorf("selected schemas exceed context budget; select fewer tools")
		}
		s.Run.ToolSelection = next
		addEvent(s, "tools_selected", "工具 schema 选择已持久化", next)
		return nil
	})
}

func (a *Agent) toolDirectory(name, id, raw string) (any, error) {
	if name == "tool_search" {
		var r struct {
			Query         string
			Offset, Limit int
		}
		if err := decodeBuiltin(raw, &r); err != nil {
			return nil, err
		}
		return a.SearchTools(r.Query, r.Offset, r.Limit)
	}
	var r struct {
		IDs     []string
		Replace bool
	}
	if err := decodeBuiltin(raw, &r); err != nil {
		return nil, err
	}
	if r.IDs == nil {
		return nil, fmt.Errorf("ids is required (empty array clears selection with replace=true)")
	}
	s, err := a.SelectTools(id, r.IDs, r.Replace)
	if err != nil {
		return nil, err
	}
	return map[string]any{"selected_ids": s.Run.ToolSelection.IDs, "schema_delivery": "full schemas are included in the next model request"}, nil
}
