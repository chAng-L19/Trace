package agent

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"time"
)

// ReconContext is a bounded index into the existing Store, never another
// knowledge store or acceptance gate. Unknowns are reasons to inspect only
// when material to the goal; they do not mandate network collection.
type ReconContext struct {
	Digest           string         `json:"digest"`
	SourceRunID      string         `json:"source_run_id"`
	RootContractHash string         `json:"root_contract_hash,omitempty"`
	ExecutionRole    string         `json:"execution_role,omitempty"`
	ObjectVersion    *EvidenceScope `json:"object_version,omitempty"`
	Sources          []ReconSource  `json:"sources,omitempty"`
	Tools            []string       `json:"tools,omitempty"`
	ToolCount        int            `json:"tool_count"`
	SearchSources    []string       `json:"search_sources,omitempty"`
	Gaps             []string       `json:"gaps,omitempty"`
	Truncated        bool           `json:"truncated,omitempty"`
	PreparedAt       time.Time      `json:"prepared_at"`
}

type ReconSource struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Hash   string `json:"hash"`
	Status string `json:"status"`
	Label  string `json:"label,omitempty"`
	Value  string `json:"value,omitempty"`
}

// Task credentials belong in the existing local-tool or MCP environment. A
// TRACE_TASK_SECRET_* key explicitly marks a nonstandard credential name.
func credentialEnv(name string) bool {
	name = strings.ToUpper(name)
	if strings.HasPrefix(name, "TRACE_TASK_SECRET_") {
		return true
	}
	for _, suffix := range []string{"API_KEY", "TOKEN", "PASSWORD", "SECRET", "PRIVATE_KEY"} {
		if name == suffix || strings.HasSuffix(name, "_"+suffix) {
			return true
		}
	}
	return false
}

func ToolCredentialValues(env, headers map[string]string) []string {
	var values []string
	for key, value := range env {
		if credentialEnv(key) {
			values = append(values, value)
		}
	}
	for key, value := range headers {
		values = append(values, value)
		if strings.EqualFold(key, "Authorization") || strings.EqualFold(key, "Proxy-Authorization") {
			scheme, token, ok := strings.Cut(value, " ")
			if ok && (strings.EqualFold(scheme, "Bearer") || strings.EqualFold(scheme, "Basic")) {
				values = append(values, strings.TrimSpace(token))
			}
		}
	}
	return values
}

func (a *Agent) contextSecrets() []string {
	values := make(map[string]bool)
	if a.store != nil {
		if configured := a.store.reportSecrets.Load(); configured != nil {
			for _, value := range *configured {
				values[value] = true
			}
		}
	}
	// List names, never values, in the service environment. Only these
	// inherited task credentials are read; do not enumerate the host environment.
	for _, name := range strings.Split(os.Getenv("TRACE_TASK_SECRET_ENVS"), ",") {
		if name = strings.TrimSpace(name); name != "" {
			values[os.Getenv(name)] = true
		}
	}
	for _, provider := range a.modelProviders {
		values[provider.APIKey] = true
	}
	if a.searchSources != nil {
		for _, config := range a.searchSources.configs {
			values[config.APIKey], values[config.Email] = true, true
		}
	}
	if a.registry != nil {
		for _, tool := range a.registry.tools {
			if tool.Local != nil {
				for _, v := range ToolCredentialValues(tool.Local.Env, nil) {
					values[v] = true
				}
			}
		}
		for _, config := range a.registry.configs {
			for _, v := range ToolCredentialValues(config.Env, config.Headers) {
				values[v] = true
			}
		}
	}
	delete(values, "")
	secrets := make([]string, 0, len(values))
	for value := range values {
		secrets = append(secrets, value)
	}
	// A shorter key must not expose the suffix of a longer credential.
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	return secrets
}

// Include the escaped spelling used when a tool receipt embeds a JSON string
// inside ordinary prose. Match longer spellings first and never rescan a mask.
func secretSpellings(secrets []string) []string {
	const mask = "[redacted]"
	if len(secrets) == 0 {
		return nil
	}
	forms := map[string]bool{mask: true}
	for _, secret := range secrets {
		forms[secret] = true
		quoted, _ := json.Marshal(secret)
		forms[string(quoted[1:len(quoted)-1])] = true
		var buf bytes.Buffer
		encoder := json.NewEncoder(&buf)
		encoder.SetEscapeHTML(false)
		_ = encoder.Encode(secret)
		forms[buf.String()[1:buf.Len()-2]] = true // final quote and newline
	}
	keys := make([]string, 0, len(forms))
	for key := range forms {
		if key != "" {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	return keys
}

func contextRedactor(secrets []string) *strings.Replacer {
	const mask = "[redacted]"
	keys := secretSpellings(secrets)
	pairs := make([]string, 0, 2*len(keys))
	for _, key := range keys {
		pairs = append(pairs, key, mask)
	}
	return strings.NewReplacer(pairs...)
}

// ConfigureReportSecrets takes an immutable copy of the accepted service
// configuration. Store-only report writes have no Agent/registry to consult.
func (s *Store) ConfigureReportSecrets(values []string) {
	values = slices.Clone(values)
	s.reportSecrets.Store(&values)
}

// Pin only byte ranges in the deterministic render, never credentials. Repair
// replays the same omissions after key rotation and still verifies the CAS hash.
func reportMask(text string, spellings []string, c reportCandidate, r ReportArchive) [][2]int {
	if len(spellings) == 0 {
		return nil
	}
	// Protect only the renderer's content-addressed references, not a credential
	// just because its value happens to look like a digest.
	pins := map[string]bool{r.SourceDigest: true, r.DocumentDigest: true}
	for _, e := range c.source.Evidence {
		pins[e.Hash] = true
	}
	for _, child := range c.source.Children {
		pins[child.SourceHash] = true
	}
	for _, a := range c.source.Attachments {
		pins[a.Artifact.Hash] = true
	}
	var candidates [256][]string
	for _, key := range spellings {
		if strings.Contains(text, key) {
			candidates[key[0]] = append(candidates[key[0]], key)
		}
	}
	var spans [][2]int
	for i := 0; i < len(text); {
		if i+64 <= len(text) && pins[text[i:i+64]] && ((i > 0 && text[i-1] == '`' && strings.HasPrefix(text[i+64:], "`")) || (strings.HasSuffix(text[:i], "/api/artifacts/") && strings.HasPrefix(text[i+64:], "/download"))) {
			i += 64
			continue
		}
		n := 1
		for _, key := range candidates[text[i]] {
			if strings.HasPrefix(text[i:], key) {
				n = len(key)
				if key != "[redacted]" {
					spans = append(spans, [2]int{i, i + n})
				}
				break
			}
		}
		i += n
	}
	return spans
}

// Source-field ranges are keyed by the digest of the complete original field.
// Never apply positions from one revision to text with a different digest.
func reportFields(c reportCandidate, body ReportText) []string {
	fields := []string{body.En, body.ZhCN}
	if c.source.Kind == "finding" {
		fields = append(fields, c.original)
		switch f := c.source.Subject.(type) {
		case Finding:
			fields = append(fields, f.Title, f.RootCause, f.Impact, f.Remediation)
		case map[string]any: // Subject reloaded from a pinned delivery instruction.
			for _, key := range []string{"title", "root_cause", "impact", "remediation"} {
				if v, ok := f[key].(string); ok {
					fields = append(fields, v)
				}
			}
		}
	}
	fields = append(fields, c.source.Reproduction...)
	for _, ref := range c.source.Attachments {
		fields = append(fields, ref.Artifact.Name, ref.Artifact.Purpose)
	}
	return fields
}

func reportFieldKey(text string) string { return "source:" + promptHash(text) }

// An old credential is recovered only from an exact, still present source
// field. Persist neither a secret dictionary nor a digest of each token.
func (store *Store) reportSecretsFor(s *Snapshot, fields []string) []string {
	// Non-CAS display callers use the recoverable subset. New CAS and delivery
	// requests require the complete history via historicalReportSecrets.
	values, _ := receiptSecretsFor(s, fields)
	return append((&Agent{store: store}).contextSecrets(), values...)
}

func receiptSecretsFor(s *Snapshot, fields []string, payloads ...[]byte) ([]string, error) {
	var secrets []string
	var invalid error
	// Each receipt orders its own ranges; the same field may be pinned by
	// several revisions, with identical or different masks.
	pins := map[string][][][2]int{}
	for key, spans := range s.pendingFieldMasks {
		pins[key] = append(pins[key], spans)
	}
	for _, r := range s.Reports {
		for k, v := range r.MaskSpans {
			if strings.HasPrefix(k, "source:") && len(v) != 0 {
				pins[k] = append(pins[k], v)
			}
		}
	}
	if len(pins) == 0 {
		return nil, nil
	}
	visit := func(text string) {
		if text == "" || len(pins) == 0 {
			return
		}
		key := reportFieldKey(text)
		for _, spans := range pins[key] {
			if _, ok := applyReportMask(text, spans); !ok {
				invalid = errors.New("invalid historical report field mask")
				continue
			}
			for _, span := range spans {
				secrets = append(secrets, text[span[0]:span[1]])
			}
		}
		delete(pins, key)
	}
	for _, f := range fields {
		visit(f)
	}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			visit(x)
		case []any:
			for _, i := range x {
				walk(i)
			}
		case map[string]any:
			for _, i := range x {
				walk(i)
			}
		}
	}
	for _, f := range s.Findings {
		if len(pins) == 0 {
			break
		}
		visit(f.Title)
		visit(f.RootCause)
		visit(f.Impact)
		visit(f.Remediation)
		for _, step := range f.ReproductionSteps {
			visit(step)
		}
		if f.Report != nil {
			visit(f.Report.ZhCN)
			visit(f.Report.En)
		}
	}
	for _, raw := range payloads {
		if len(pins) == 0 {
			break
		}
		var v any
		if decodeToolJSON(raw, &v) == nil {
			walk(v)
		}
	}
	for i := len(s.Messages) - 1; len(pins) > 0 && i >= 0; i-- {
		m := s.Messages[i]
		visit(m.Content)
		var v any
		if json.Unmarshal([]byte(m.Content), &v) == nil {
			walk(v)
		} else if m.Role == "assistant" {
			for _, kind := range []string{"trace_result", "trace_report"} {
				if envelope, _ := traceEnvelope[map[string]any](m.Content, kind); envelope != nil {
					walk(*envelope)
				}
			}
		}
	}
	for _, r := range s.Reports {
		for _, a := range r.Attachments {
			visit(a.Artifact.Name)
			visit(a.Artifact.Purpose)
		}
	}
	visitCandidate := func(c reportCandidate) {
		body, _ := c.bodies()
		for _, field := range reportFields(c, body) {
			visit(field)
		}
	}
	if len(pins) != 0 {
		// Includes composed finding originals, even for a completed document
		// absent from the current delivery payload.
		for _, c := range reportCandidates(s) {
			visitCandidate(c)
			if len(pins) == 0 {
				break
			}
		}
	}
	for _, r := range s.Reports {
		if len(pins) == 0 {
			break
		}
		for k := range r.MaskSpans {
			if _, missing := pins[k]; !missing {
				continue
			}
			if c := receiptCandidate(s, nil, r); c != nil {
				visitCandidate(*c)
			}
			break
		}
	}
	if len(pins) != 0 {
		return secrets, fmt.Errorf("historical report field mask unverifiable: %d unmatched fields", len(pins))
	}
	return secrets, invalid
}

// Mask original strings before Markdown indentation or label escaping. Keep
// source/model/ledger values intact; reconstruction uses only receipt ranges.
func renderReportProjection(c reportCandidate, r ReportArchive, lang, text string) (string, bool) {
	valid := true
	mask := func(v string) string {
		if len(r.MaskSpans) == 0 || v == "" {
			return v
		}
		out, ok := applyReportMask(v, r.MaskSpans[reportFieldKey(v)])
		valid = valid && ok
		return out
	}
	c.source.Reproduction = slices.Clone(c.source.Reproduction)
	for i, v := range c.source.Reproduction {
		c.source.Reproduction[i] = mask(v)
	}
	c.source.Attachments = slices.Clone(c.source.Attachments)
	for i := range c.source.Attachments {
		ref := &c.source.Attachments[i].Artifact
		ref.Name = mask(ref.Name)
		ref.Purpose = mask(ref.Purpose)
	}
	out := renderArchivedReport(c, r, lang, mask(text))
	return out, valid
}

func applyReportMask(text string, spans [][2]int) (string, bool) {
	if len(spans) == 0 {
		return text, true
	}
	var b strings.Builder
	start := 0
	for _, span := range spans {
		if span[0] < start || span[1] <= span[0] || span[1] > len(text) {
			return "", false
		}
		b.WriteString(text[start:span[0]])
		b.WriteString("[redacted]")
		start = span[1]
	}
	b.WriteString(text[start:])
	return b.String(), true
}

func (a *Agent) redactConfiguredSecrets(text string) string {
	return maskMessageText(text, contextRedactor(a.contextSecrets()))
}

func (a *Agent) projectArchivedRequest(s *Snapshot, request *ModelRequest) error {
	*request = a.redactModelRequest(*request)
	if request.Purpose == "" || request.Purpose == "outcome_delivery" || request.Purpose == "report_delivery" {
		prefix, ok := projectedSystemPrefix(s)
		if !ok || len(request.Messages) == 0 || request.Messages[0].Role != "system" || !strings.HasPrefix(request.Messages[0].Content, prefix) {
			return errors.New("system prompt projection does not match its archived prefix")
		}
		request.SystemPrefix = &SystemPrefixPin{SourceHash: promptHash(s.Prompt), ViewHash: promptHash(prefix), Bytes: len(prefix)}
	}
	request.ToolMetrics = measureToolRequest(request.Tools, s)
	request.ContextManifest = buildContextManifest(s, *request, a.registry.Definitions())
	a.stampRequest(request)
	return nil
}

// The request ledger and the provider receive a projection, not an alias of
// source messages, calls, attachments, or a registry-owned schema.
func (a *Agent) redactModelRequest(request ModelRequest) ModelRequest {
	secrets := a.contextSecrets()
	if len(secrets) == 0 {
		return request
	}
	redactor := contextRedactor(secrets)
	request.Messages = slices.Clone(request.Messages)
	for i := range request.Messages {
		m := &request.Messages[i]
		m.Content = maskMessageText(m.Content, redactor)
		m.Thinking = redactor.Replace(m.Thinking)
		m.Attachments = slices.Clone(m.Attachments)
		for j := range m.Attachments {
			input := &m.Attachments[j]
			input.Name, input.Path = redactor.Replace(input.Name), redactor.Replace(input.Path)
		}
		m.ToolCalls = slices.Clone(m.ToolCalls)
		for j := range m.ToolCalls {
			call := &m.ToolCalls[j]
			call.Arguments = maskWireJSON(call.Arguments, redactor)
		}
	}
	request.Tools = slices.Clone(request.Tools)
	for i := range request.Tools {
		f := &request.Tools[i].Function
		f.Description = redactor.Replace(f.Description)
		raw, err := json.Marshal(f.Parameters)
		if err != nil {
			continue // the wire encoder rejects this schema too
		}
		if masked := maskWireJSON(string(raw), redactor); masked != string(raw) {
			var schema any
			if decodeToolJSON(json.RawMessage(masked), &schema) == nil {
				f.Parameters = schema
			}
		}
	}
	return request
}

func maskMessageText(text string, redactor *strings.Replacer) string {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		return maskWireJSON(text, redactor)
	}
	return redactor.Replace(text)
}

func maskWireJSON(raw string, redactor *strings.Replacer) string {
	// Decode string tokens instead of replacing JSON delimiters. This also
	// catches the alternate Unicode escapes accepted in historical tool calls.
	if !strings.Contains(raw, `\`) && redactor.Replace(raw) == raw {
		return raw
	}
	var value any
	if decodeToolJSON(json.RawMessage(raw), &value) != nil {
		return redactor.Replace(raw) // preserve malformed historical argument text
	}
	original, _ := json.Marshal(value)
	masked, _ := json.Marshal(maskContextValue(value, "", redactor, false))
	if bytes.Equal(original, masked) {
		return raw
	}
	return string(masked)
}

// Redact decoded JSON strings, not JSON syntax or numeric evidence. This is
// a display projection, never input to the Store or evidence hash functions.
func (a *Agent) redactedContextJSON(raw []byte) string {
	secrets := a.contextSecrets()
	if len(secrets) == 0 {
		return string(raw)
	}
	var value any
	if err := decodeToolJSON(raw, &value); err != nil {
		return maskWireJSON(string(raw), contextRedactor(secrets))
	}
	redactor := contextRedactor(secrets)
	before, _ := json.Marshal(value)
	masked, _ := json.Marshal(maskContextValue(value, "", redactor, true))
	if bytes.Equal(before, masked) {
		return string(raw)
	}
	return string(masked)
}

func maskContextValue(value any, field string, redactor *strings.Replacer, ledger bool) any {
	switch v := value.(type) {
	case json.Number:
		if redactor.Replace(v.String()) == "[redacted]" {
			return "[redacted]"
		}
	case string:
		if ledger && redactor.Replace(v) != "[redacted]" && len(v) == 64 && (field == "hash" || field == "digest" || field == "sha256" || strings.HasSuffix(field, "_hash")) {
			if _, err := hex.DecodeString(v); err == nil {
				return v
			}
		}
		return redactor.Replace(v)
	case []any:
		for i, item := range v {
			v[i] = maskContextValue(item, field, redactor, ledger)
		}
	case map[string]any:
		var renamed []string
		for key, item := range v {
			v[key] = maskContextValue(item, key, redactor, ledger)
			if redactor.Replace(key) != key {
				renamed = append(renamed, key)
			}
		}
		sort.Strings(renamed)
		for _, key := range renamed {
			name := redactor.Replace(key)
			for {
				if _, exists := v[name]; !exists {
					break
				}
				name += "_"
			}
			v[name] = v[key]
			delete(v, key)
		}
	}
	return value
}

func reconText(text string, redactor *strings.Replacer) string {
	text = redactor.Replace(text)
	if u, err := url.Parse(text); err == nil && u.Host != "" {
		u.User, u.RawQuery, u.Fragment = nil, "", ""
		text = u.String()
	}
	return excerpt(text, 512)
}

func (a *Agent) collectKnownInputs(s *Snapshot, task *PlanTask) *ReconContext {
	c := &ReconContext{SourceRunID: s.Run.ID}
	if s.RootContract != nil {
		c.RootContractHash = valueHash(s.RootContract)
	}
	if task != nil {
		c.ExecutionRole, c.ObjectVersion = task.ExecutionRole, task.EvidenceScope
	} else if s.WorkerContext != nil {
		c.ExecutionRole, c.ObjectVersion = s.WorkerContext.ExecutionRole, s.WorkerContext.EvidenceScope
	}
	if c.ObjectVersion != nil {
		scope := *c.ObjectVersion
		c.ObjectVersion = &scope
	}
	redactor := contextRedactor(a.contextSecrets())
	add := func(source ReconSource) {
		if len(c.Sources) >= 32 {
			c.Truncated = true
			return
		}
		source.Label, source.Value = reconText(source.Label, redactor), reconText(source.Value, redactor)
		c.Sources = append(c.Sources, source)
	}
	seen := map[string]bool{}
	for _, message := range s.Messages {
		for _, attachment := range message.Attachments {
			if seen[attachment.ID] || task != nil && !hasString(task.InputAttachmentIDs, attachment.ID) {
				continue
			}
			seen[attachment.ID] = true
			add(ReconSource{Kind: "attachment", ID: attachment.ID, Hash: attachment.Hash, Label: attachment.Name, Status: "user_input_not_evidence"})
		}
	}
	for _, asset := range s.Assets {
		if task != nil && task.ExecutionRole != "recon" && !hasString(task.AssetIDs, asset.ID) && !hasString(task.RequiredAssetIDs, asset.ID) {
			continue
		}
		add(ReconSource{Kind: "asset", ID: asset.ID, Hash: workerContextHash(asset), Label: asset.Kind, Value: asset.Value, Status: "declared_" + asset.Coverage})
	}
	// Keep a small tail of source references, not a copy of outputs/history.
	count := 0
	for i := len(s.Evidence) - 1; i >= 0 && count < 8; i-- {
		evidence := s.Evidence[i]
		if task != nil && !hasString(task.ContextEvidenceIDs, evidence.ID) {
			continue
		}
		status := "unverified_source"
		if verifyEvidence(s, &evidence) == "verified" {
			status = "source_verified_not_target_verified"
		}
		label := ""
		for _, action := range s.Actions {
			if action.CallID == evidence.CallID && action.RequestID == evidence.RequestID {
				label = action.Name
				break
			}
		}
		add(ReconSource{Kind: "evidence", ID: evidence.ID, Hash: evidence.ContentHash, Label: label, Status: status})
		count++
	}
	for _, tool := range a.registry.Tools() {
		c.ToolCount++
		name := tool.Definition.Function.Name
		if hasString([]string{"read", "artifact_read", "tool_search", "assets", "search_sources", "source_search", "exec", "write", "edit"}, name) || task != nil && hasString(task.RequiredToolIDs, name) {
			c.Tools = append(c.Tools, name)
		}
	}
	sort.Strings(c.Tools)
	for _, status := range a.SearchSourceStatus() {
		if status.Enabled && status.Configured {
			c.SearchSources = append(c.SearchSources, status.Source)
		}
	}
	if c.ObjectVersion == nil {
		c.Gaps = append(c.Gaps, "Object/version is unspecified; inspect only if needed for this task. Do not infer versions from search hits.")
	}
	for _, action := range s.Actions {
		if action.Status == "uncertain" || action.Status == "started" {
			c.Gaps = append(c.Gaps, "Unsettled action "+action.CallID+" ("+action.Name+"): reconcile its existing receipt; never automatically repeat it.")
			if len(c.Gaps) >= 5 {
				c.Truncated = true
				break
			}
		}
	}
	if c.Truncated {
		c.Gaps = append(c.Gaps, "Input index is bounded; use existing assets, artifact_read and tool_search to inspect omitted sources when relevant.")
	}
	c.Digest = valueHash(c)
	return c
}

func (a *Agent) prepareRecon(s *Snapshot) {
	c := a.collectKnownInputs(s, nil)
	if s.Recon != nil && s.Recon.Digest == c.Digest {
		return
	}
	c.PreparedAt = time.Now().UTC()
	s.Recon = c
	addEvent(s, "recon_prepared", "已整理已知输入、对象版本、工具与待核缺口", map[string]any{"digest": c.Digest, "sources": len(c.Sources), "root_contract_hash": c.RootContractHash})
}

func (a *Agent) reconContext(s *Snapshot) string {
	if s.Recon == nil {
		return ""
	}
	data, _ := json.Marshal(s.Recon)
	return "\nPrepared inputs (source data): root intent is already fixed. Use these existing attachments/facts/version references and available tools before new collection. Unknowns are not a prerequisite or a reason to scan. Simple input-only tasks need no external calls. If a material gap remains, use read/HTTP/browser/tool_search or configured source_search, and record only relevant sourced facts. For an independent collection stage use plan execution_role=recon within the same worker pool; pass selected asset_ids/context_evidence_ids/input_attachment_ids to later tasks. Discovery candidates never establish ownership/current target state or satisfy acceptance.\n" + a.redactedContextJSON(data)
}

func (a *Agent) reprojectKnownInputs(parent *Snapshot, pinned *ReconContext) *ReconContext {
	if pinned == nil {
		return nil
	}
	raw, _ := json.Marshal(pinned)
	var projected ReconContext
	_ = json.Unmarshal(raw, &projected)
	for i := range projected.Sources {
		ref := &projected.Sources[i]
		currentHash := ""
		switch ref.Kind {
		case "attachment":
			for _, message := range parent.Messages {
				for _, attachment := range message.Attachments {
					if attachment.ID == ref.ID {
						currentHash = attachment.Hash
					}
				}
			}
		case "asset":
			if asset := contextAsset(parent, ref.ID); asset != nil {
				currentHash = workerContextHash(asset)
			}
		case "evidence":
			for _, evidence := range parent.Evidence {
				if evidence.ID == ref.ID {
					currentHash = evidence.ContentHash
					if verifyEvidence(parent, &evidence) != "verified" {
						ref.Status = "unverified_source"
					}
				}
			}
		}
		if currentHash == "" {
			ref.Status, ref.Value = "missing", ""
		} else if currentHash != ref.Hash {
			ref.Status, ref.Value = "changed", ""
		}
	}
	return &projected
}
