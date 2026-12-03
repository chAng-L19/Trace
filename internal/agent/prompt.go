package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"trace/prompts"
)

var DefaultPrompt = prompts.Agent

type runtimePrompts struct {
	coordinator string
	worker      string
	recon       string
}

// UsePromptFileForNewRuns defers reading configured templates until creation.
// Existing Runs keep their saved prompt even if the files have moved.
func (a *Agent) UsePromptFileForNewRuns(path string) {
	a.newRunPromptPath = path
}

func loadRuntimePrompts(path string) (runtimePrompts, error) {
	if path == "" {
		worker := prompts.Common + "\n" + prompts.Worker
		return runtimePrompts{DefaultPrompt, worker, prompts.Common + "\n" + prompts.Recon}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return runtimePrompts{}, fmt.Errorf("load runtime prompt: %w", err)
	}
	common := string(data)
	if strings.TrimSpace(common) == "" {
		return runtimePrompts{}, fmt.Errorf("runtime prompt is empty")
	}
	// Existing custom single-file prompts keep their exact bytes for every role.
	legacyBundle := strings.HasPrefix(strings.TrimSpace(common), "<!-- trace:role-prompts:v1 -->")
	if !legacyBundle && !strings.HasPrefix(strings.TrimSpace(common), prompts.RoleMarker) {
		return runtimePrompts{common, common, common}, nil
	}
	var roles runtimePrompts
	for _, role := range []struct {
		name string
		text *string
	}{{"coordinator", &roles.coordinator}, {"worker", &roles.worker}, {"recon", &roles.recon}} {
		rolePath := filepath.Join(filepath.Dir(path), role.name+".md")
		text, err := os.ReadFile(rolePath)
		if err != nil {
			return runtimePrompts{}, fmt.Errorf("load %s runtime prompt: %w", role.name, err)
		}
		if strings.TrimSpace(string(text)) == "" {
			return runtimePrompts{}, fmt.Errorf("%s runtime prompt is empty", role.name)
		}
		*role.text = string(text)
	}
	roles.coordinator = common + "\n" + roles.coordinator
	roles.worker = common + "\n" + roles.worker
	if legacyBundle {
		roles.recon = roles.worker + "\n" + roles.recon
	} else {
		roles.recon = common + "\n" + roles.recon
	}
	return roles, nil
}

// Release bundle digests are for complete LF-delimited bytes, not markers
// or characteristic phrases that may also appear in a user's custom prompt.
var currentBuiltinHashes = []string{
	promptHash(prompts.Agent), promptHash(prompts.Common + "\n" + prompts.Worker), promptHash(prompts.Common + "\n" + prompts.Recon),
}

// Match entire stock prompt bodies, not role markers inside customized templates.
func retiredBuiltinPrompt(hash string) bool {
	switch hash {
	// 12b43cd canonical built-in composition(s).
	case "589ae6f7d15bf1baa5e549be0c0ae5ad4841efbc507ab0398bb30dd244537926": // agent
		return true
	// 63d0231 canonical built-in composition(s).
	case "f727c1d99999bfd07dd53bb758c4589615cff44076ce86bafbc04d00f890645d": // agent + coordinator
		return true
	case "2477654b83195f55b5c578664cc4805815a995ddc7361654db28232bdb937e9a": // agent + worker
		return true
	case "7dae9c2dcaa8d1af5d1cf93bb82eeb5ceecf3987ad8e20ef387a2cc7d6f357ec": // agent + worker + recon
		return true
	// 3b396af canonical built-in composition(s).
	case "0d1f5ecda84acc621b14149cc83edae0b9d250734d113a9b590981e833b5ad38": // agent + coordinator
		return true
	case "80042c543385bb62446f5a000b65005f1b35cec163b69c54f0e4cf8683522a68": // agent + worker
		return true
	case "d5f31d9e8a9bedb4706e4d3ec2642212d01a884ef4eaac32c85a53f368d7a1ae": // agent + recon
		return true
	// 4f789be canonical built-in composition(s).
	case "c907ed6856b253a22904c66753640955af46fe4216cd10df63625528b31f3c24": // agent + coordinator
		return true
	case "00212df7217f3882b593ae662b021c6dc5412e8cfe04723e6d59da37ad324881": // agent + worker
		return true
	case "00dfa5b0c678d304b09cd9e6757b8329bc8a1d36bf699bf362925ec83840aceb": // agent + recon
		return true
	}
	return false
}

// The saved bytes remain the prefix for request recovery, and the saved hash
// continues to identify those bytes, not this request-only compatibility note.
func runtimePrompt(s *Snapshot) string {
	hash := s.Run.PromptHash
	old := retiredBuiltinPrompt(hash)
	if (!old && !hasString(currentBuiltinHashes, hash)) || promptHash(s.Prompt) != hash {
		return s.Prompt
	}
	note := "\nRuntime delivery policy:"
	if old {
		note = "\nCurrent runtime instructions supersede the built-in delegation-only and mandatory work_items instructions above: use current ownership and admitted capabilities for simple work; delegate independent work, never duplicate an owner. work_items are optional unless already declared. Estimates are not deadlines. The managed CLI is curl-cffi; native curl retains its standard syntax. TLS verification is the default; only an explicit override applies, never automatic fallback or replay. Keep goals, constraints, hints, scope, source identities and user-requested deliverables. Checks, hash entry, checkpoints and report formatting are diagnostics rather than prerequisites for actions or ending a turn. Runtime delivery policy:"
	}
	note += " Respond in the user's language and fulfill explicit report requests. Missing translations, old acceptance checks, source hashes or report files do not require extra model turns, tool restrictions or a pause. Preserve incomplete outcomes and unknown execution honestly."
	return s.Prompt + note
}
