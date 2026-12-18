package agent

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

type reportTranslation struct {
	ReportText
	Kind      string `json:"kind"`
	SubjectID string `json:"subject_id"`
}

type reportSubmission struct {
	ReportText
	Documents []reportTranslation `json:"documents,omitempty"`
}

type ReportDeliveryState struct {
	Pending           bool           `json:"pending"`
	DocumentsDigest   string         `json:"documents_digest,omitempty"`
	ProgressDigest    string         `json:"progress_digest,omitempty"`
	Error             string         `json:"error,omitempty"`
	Remaining         map[string]int `json:"remaining,omitempty"`
	FinalSourceDigest string         `json:"final_source_digest,omitempty"`
}

func reportDeliveryPending(s *Snapshot) bool {
	return s.ReportDelivery != nil && s.ReportDelivery.Pending && s.Run.Status != StatusCancelled
}

// Retire report-only scheduling state while retaining missing-document diagnostics.
func retireAutomaticReportWait(s *Snapshot) bool {
	if !reportDeliveryPending(s) && !reportPause(s.Run) {
		return false
	}
	pending := reportDeliveryPending(s)
	if s.ReportDelivery != nil {
		s.ReportDelivery.Pending = false
	}
	if reportPause(s.Run) || s.Run.Status == StatusRunning && pending {
		s.Run.Status, s.Run.PauseReason = StatusCompleted, ""
		if len(pendingToolCalls(s)) > 0 {
			s.Run.Status = StatusPaused
		} else if runningChildCount(s.Workers) > 0 {
			s.Run.Status = StatusRunning
		}
	}
	return true
}

func reportDeliveryBlocked(s *Snapshot) bool {
	return reportDeliveryPending(s) && (s.Run.PauseReason == "report_delivery_error" || s.Run.PauseReason == "report_delivery_no_progress")
}

func pauseReportDelivery(s *Snapshot, reason, message string) {
	s.Run.Status, s.Run.PauseReason = StatusPaused, reason
	s.Run.Error = ""
	if s.ReportDelivery == nil {
		s.ReportDelivery = &ReportDeliveryState{}
	}
	s.ReportDelivery.Pending = true
	s.ReportDelivery.Error = message
	addEvent(s, reason, "报告交付待处理；保留业务结果、来源与清理状态", map[string]string{"error": message})
}

type reportResumeKey struct{}

func reportResumeOnly(ctx context.Context) bool {
	return ctx.Value(reportResumeKey{}) != nil || workerReportOnly(ctx)
}

func needsReportDelivery(s *Snapshot) bool {
	if s.Run.ReportPolicy == "on_request" {
		return reportDeliveryPending(s) || len(deliveryReportCandidates(s)) > 0
	}
	return reportDeliveryPending(s) || reportSourceNeedsDelivery(s)
}

func reportSourceNeedsDelivery(s *Snapshot) bool {
	if s.Result.Report != nil || len(s.Requirements)+len(s.Findings)+len(s.ChildReports) > 0 || s.WorkerCheckpoint != nil || s.Run.SuccessContains != "" {
		return true
	}
	for _, action := range s.Actions {
		if observationAction(action) || action.Name == "artifact_register" || action.Name == "source_search" && action.Result != nil {
			return true
		}
	}
	return false
}

// Reports can accompany natural completion prose without a trace_result claim.
// Translation-only replies retain the preceding business result and bind to
// its exact source digest; they never replace evidence or execution state.
func finalReportContent(s *Snapshot) (string, *ReportText) {
	source, _, body := finalReportTurn(s)
	return source, body
}

// Only the original business message may declare a result. Its display
// summary can be report prose, including quoted examples of result envelopes.
func finalReportTurn(s *Snapshot) (source, summary string, body *ReportText) {
	for i := len(s.Messages) - 1; i >= 0; i-- {
		m := s.Messages[i]
		if m.Role != "assistant" || len(m.ToolCalls) > 0 {
			continue
		}
		submission := scopedReportReply(s, i)
		if m.ReportOnly && submission != nil && s.ReportDelivery != nil && s.ReportDelivery.FinalSourceDigest != "" && submission.SourceDigest != s.ReportDelivery.FinalSourceDigest {
			submission = nil
		}
		if body == nil && submission != nil && (!m.ReportOnly || submission.SourceDigest != "") && (submission.ZhCN != "" || submission.En != "") {
			copy := submission.ReportText
			body = &copy
		} else if body != nil && submission != nil {
			merged := preserveReportLanguages(*body, submission.ReportText)
			body = &merged
		}
		if m.ReportOnly {
			continue
		}
		source, summary = m.Content, m.Content
		if submission != nil {
			if plain := stripReportEnvelope(m.Content); plain != "" {
				// A bare result can sit beside a separate report fence.
				source, summary = plain, plain
			} else {
				// A report alone is still the current turn; its body is display text only.
				summary = submission.ZhCN
				if summary == "" {
					summary = submission.En
				}
			}
		}
		return source, summary, body
	}
	return "", "", body
}

func stripReportEnvelope(text string) string {
	if _, present := traceEnvelopeJSON[reportSubmission](strings.TrimSpace(text), "trace_report"); present {
		if _, claim := traceEnvelopeJSON[Result](strings.TrimSpace(text), "trace_result"); !claim {
			return ""
		}
		return text
	}
	lines := strings.Split(text, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		fence := strings.TrimSpace(lines[i])
		if fence != "```json" && fence != "~~~json" {
			out = append(out, lines[i])
			continue
		}
		end := i + 1
		for end < len(lines) && strings.TrimSpace(lines[end]) != fence[:3] {
			end++
		}
		if end == len(lines) {
			out = append(out, lines[i:]...)
			break
		}
		raw := strings.Join(lines[i+1:end], "\n")
		_, report := traceEnvelopeJSON[reportSubmission](raw, "trace_report")
		_, result := traceEnvelopeJSON[Result](raw, "trace_result")
		if !report || result {
			out = append(out, lines[i:end+1]...)
		}
		i = end
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// Stored on the accepted provider response, not inferred from receipt timestamps.
type businessReportPin struct {
	TextDigest   string `json:"text_digest"`
	SourceDigest string `json:"source_digest,omitempty"`
}

func submittedBusinessReport(content string) *businessReportPin {
	var body *ReportText
	if sub, _ := traceEnvelope[reportSubmission](content, "trace_report"); sub != nil && (sub.ZhCN != "" || sub.En != "") {
		body = &sub.ReportText
	} else if claim, _ := traceResultEnvelope(content); claim != nil {
		body = claim.Report
	}
	if body == nil || body.SourceDigest != "" || body.ZhCN == "" && body.En == "" {
		return nil
	}
	return &businessReportPin{TextDigest: valueHash(*body)}
}

func finalBusinessReportPin(s *Snapshot, body *ReportText) *businessReportPin {
	if body == nil || body.SourceDigest != "" {
		return nil
	}
	for i := len(s.Messages) - 1; i >= 0; i-- {
		m := &s.Messages[i]
		if m.Role != "assistant" || m.ReportOnly || len(m.ToolCalls) != 0 {
			continue
		}
		if m.RequestID == "" {
			return nil
		}
		for j := len(s.Responses) - 1; j >= 0; j-- {
			r := &s.Responses[j]
			if r.RequestID != m.RequestID {
				continue
			}
			if r.FinalReport != nil && r.Error == "" && len(r.Response.ToolCalls) == 0 && r.Response.Content == m.Content && r.FinalReport.TextDigest == valueHash(*body) {
				return r.FinalReport
			}
			break
		}
		break
	}
	return nil
}

// Freeze the first final projection of this particular response in the write
// transaction, even if an identical receipt already exists. Reads never rebind.
func pinFinalBusinessReport(s *Snapshot) {
	if s.Run.Status != StatusCompleted || reportDeliveryPending(s) {
		return
	}
	for i := len(s.Messages) - 1; i >= 0; i-- {
		if s.Messages[i].Role != "assistant" {
			continue
		}
		if s.Messages[i].ReportOnly || len(s.Messages[i].ToolCalls) != 0 {
			return
		}
		break
	}
	pin := finalBusinessReportPin(s, s.Result.Report)
	if pin == nil || pin.SourceDigest != "" {
		return
	}
	for _, c := range projectedReportCandidates(s, 1) {
		if c.source.Kind == "final" {
			pin.SourceDigest = c.digest()
			return
		}
	}
}

// A structured business claim may supply the original language without a digest.
// Only borrow a language that the delivery request already accepted for this source.
func mergeFinalReport(delivery *ReportDeliveryState, submitted, original *ReportText) *ReportText {
	if submitted == nil {
		return original
	}
	if original == nil {
		return submitted
	}
	earlier := *original
	if earlier.SourceDigest == "" && delivery != nil && delivery.Remaining != nil && submitted.SourceDigest == delivery.FinalSourceDigest {
		earlier.SourceDigest = delivery.FinalSourceDigest
		key := reportDocumentKey("final", "result", earlier.SourceDigest) + "\x00language:"
		if delivery.Remaining[key+"zh-CN"] != 0 {
			earlier.ZhCN = ""
		}
		if delivery.Remaining[key+"en"] != 0 {
			earlier.En = ""
		}
	}
	merged := preserveReportLanguages(*submitted, earlier)
	return &merged
}

func preserveReportLanguages(body, earlier ReportText) ReportText {
	if body.SourceDigest == "" || body.SourceDigest != earlier.SourceDigest {
		return body
	}
	if !substantiveReportText(body.ZhCN, "zh-CN") && substantiveReportText(earlier.ZhCN, "zh-CN") {
		body.ZhCN = earlier.ZhCN
	}
	if !substantiveReportText(body.En, "en") && substantiveReportText(earlier.En, "en") {
		body.En = earlier.En
	}
	return body
}

// Use the instruction saved for this response, not today's remaining mask: the
// result is also reconstructed after later requests or after Pending clears.
func scopedReportReply(s *Snapshot, index int) *reportSubmission {
	m := &s.Messages[index]
	sub, _ := traceEnvelope[reportSubmission](m.Content, "trace_report")
	if sub == nil || !m.ReportOnly {
		return sub
	}
	for i := index - 1; i >= 0; i-- {
		prior := &s.Messages[i]
		if prior.Role == "assistant" && !prior.ReportOnly {
			break
		}
		if prior.Role != "user" {
			continue
		}
		raw, found := reportDeliveryPayload(prior.Content)
		if !found {
			continue
		}
		var requested []reportDeliveryDocument
		if json.Unmarshal([]byte(raw), &requested) != nil || len(requested) == 0 {
			return nil
		}
		d := requested[0]
		// Historical requests accepted both languages, but only for listed sources.
		if d.Scope == "" {
			legacy := &reportSubmission{}
			matched := false
			for _, doc := range requested {
				if doc.Scope != "" {
					return nil
				}
				if doc.SourceDigest == "" {
					continue
				}
				if doc.Kind == "final" && doc.SubjectID == "result" && sub.SourceDigest == doc.SourceDigest {
					legacy.ReportText = issuedLegacyReport(s, doc, sub.ReportText)
					matched = true
				}
				for _, body := range sub.Documents {
					if body.Kind == doc.Kind && body.SubjectID == doc.SubjectID && body.SourceDigest == doc.SourceDigest {
						body.ReportText = issuedLegacyReport(s, doc, body.ReportText)
						legacy.Documents = append(legacy.Documents, body)
						matched = true
					}
				}
			}
			if !matched {
				return nil
			}
			return legacy
		}
		if d.Scope != "language" || len(requested) != 1 {
			return nil
		}
		var body ReportText
		if d.Kind == "final" {
			body = sub.ReportText
		} else {
			for _, doc := range sub.Documents {
				if doc.Kind == d.Kind && doc.SubjectID == d.SubjectID && doc.SourceDigest == d.SourceDigest {
					body = doc.ReportText
					break
				}
			}
		}
		if body.SourceDigest == "" || body.SourceDigest != d.SourceDigest {
			return nil
		}
		language := reportDeliveryLanguage(d)
		// A valid response may echo or rewrite another language. Its bytes are
		// not the submission requested by this turn.
		fixed := d.Existing
		fixed.SourceDigest = d.SourceDigest
		switch language {
		case "zh-CN":
			if substantiveReportText(body.ZhCN, language) {
				fixed.ZhCN = body.ZhCN
			}
		case "en":
			if substantiveReportText(body.En, language) {
				fixed.En = body.En
			}
		default:
			return nil
		}
		if d.Kind == "final" {
			return &reportSubmission{ReportText: fixed}
		}
		return &reportSubmission{Documents: []reportTranslation{{Kind: d.Kind, SubjectID: d.SubjectID, ReportText: fixed}}}
	}
	// Old explicit translations without a per-turn instruction still go through
	// the original source checks. A current delivery without its scope fails closed.
	if s.ReportDelivery != nil {
		return nil
	}
	return sub
}

func applyReportTranslations(s *Snapshot) {
	for i := len(s.Messages) - 1; i >= 0; i-- {
		if s.Messages[i].Role != "assistant" {
			continue
		}
		submission := scopedReportReply(s, i)
		if submission == nil {
			return
		}
		candidates := reportCandidates(s)
		for _, doc := range submission.Documents {
			if doc.SourceDigest == "" {
				continue
			}
			for _, c := range candidates {
				if c.source.Kind != doc.Kind || c.source.SubjectID != doc.SubjectID || c.digest() != doc.SourceDigest {
					continue
				}
				body := doc.ReportText
				if c.text != nil {
					body = preserveReportLanguages(body, *c.text)
				}
				if doc.Kind == "finding" {
					if finding := findingByID(s, doc.SubjectID); finding != nil {
						finding.Report = &body
					}
				} else if doc.Kind == "stage" && s.WorkerCheckpoint != nil {
					s.WorkerCheckpoint.Report = &body
				}
			}
		}
		return
	}
}

// Use pi's existing continuation path for delivery. Every incomplete response
// receives source-bound correction feedback under the existing run budget.
func continueForReport(s *Snapshot, preparing ...bool) bool {
	refreshResult(s)
	if !needsReportDelivery(s) {
		return false
	}
	// Freeze automatic source references before issuing a translation digest.
	// The post-callback archive pass must not invalidate the request it just saved.
	archiveConclusionChains(s)
	pinFinalBusinessReport(s)
	applyReportTranslations(s)
	missing := pendingReportDocuments(s)
	if len(missing) == 0 {
		if len(preparing) > 0 && preparing[0] {
			return false
		}
		if s.ReportDelivery != nil {
			s.ReportDelivery.Pending = false
			s.ReportDelivery.Error = ""
			s.ReportDelivery.ProgressDigest = ""
		}
		return false
	}
	progress := reportDeliveryProgressDigest(missing)
	remaining := reportDeliveryRemaining(missing)
	finalSource := ""
	for _, c := range deliveryReportCandidates(s) {
		if c.source.Kind == "final" {
			finalSource = c.digest()
		}
	}
	raw, _ := json.Marshal(nextReportDeliveryDocuments(missing))
	text := reportDeliveryInstruction + string(raw)
	if reportDeliveryPending(s) {
		preparation := len(preparing) > 0 && preparing[0]
		if !preparation && (s.ReportDelivery.Remaining != nil && !reportDeliveryAdvanced(s.ReportDelivery.Remaining, remaining) || s.ReportDelivery.Remaining == nil && s.ReportDelivery.ProgressDigest == progress) {
			pauseReportDelivery(s, "report_delivery_no_progress", "the report response did not resolve a pending document, language or attachment; explicit report resume is required")
			return false
		}
		s.ReportDelivery.ProgressDigest = progress
		s.ReportDelivery.Remaining = remaining
		s.ReportDelivery.FinalSourceDigest = finalSource
		s.ReportDelivery.Error = ""
		instructionChanged := false
		if preparation {
			instructionChanged = true
			for i := len(s.Messages) - 1; i >= 0; i-- {
				m := &s.Messages[i]
				if m.Role == "user" && strings.HasPrefix(m.Content, reportDeliveryInstruction) {
					instructionChanged = m.Content != text
					break
				}
			}
		}
		if !preparation || instructionChanged || s.ReportDelivery.DocumentsDigest != valueHash(missing) {
			s.Messages = append(s.Messages, Message{Role: "user", Content: text, CreatedAt: time.Now().UTC()})
			s.ReportDelivery.DocumentsDigest = valueHash(missing)
		}
		// Refresh source-bound delivery context before a resumed model request,
		// without another retry or another business/tool execution phase.
		if preparation {
			return false
		}
		s.Run.Status, s.Run.PauseReason = StatusRunning, ""
		addEvent(s, "report_translation_missing", "报告正文译文未齐；自动继续当前补译回合", map[string]any{"documents": missing})
		return true
	}
	s.Messages = append(s.Messages, Message{Role: "user", Content: text, CreatedAt: time.Now().UTC()})
	s.ReportDelivery = &ReportDeliveryState{Pending: true, DocumentsDigest: valueHash(missing), ProgressDigest: progress, Remaining: remaining, FinalSourceDigest: finalSource}
	s.Run.Status = StatusRunning
	addEvent(s, "report_translation_requested", "沿现有模型回合补齐中英报告正文", map[string]any{"documents": len(missing)})
	return true
}

func reportDocumentKey(kind, subjectID, sourceDigest string) string {
	return kind + "\x00" + subjectID + "\x00" + sourceDigest
}

func reportDeliveryRemaining(documents []reportDeliveryDocument) map[string]int {
	remaining := make(map[string]int)
	for _, d := range documents {
		key := reportDocumentKey(d.Kind, d.SubjectID, d.SourceDigest)
		remaining[key+"\x00source"] = 0
		for _, language := range d.MissingLanguages {
			remaining[key+"\x00language:"+language] = 1
		}
		if len(d.MissingAttachments) > 0 {
			// The manifest deduplicates URLs across languages, but each reply repairs one language.
			zh := reportMissingImages(ReportText{ZhCN: d.Existing.ZhCN}, d.Source.Attachments)
			en := reportMissingImages(ReportText{En: d.Existing.En}, d.Source.Attachments)
			remaining[key+"\x00attachments"] = len(zh) + len(en)
		}
	}
	return remaining
}

// Missing URLs may change arbitrarily. Only a resolved language or fewer broken
// attachments for the same source is delivery progress.
func reportDeliveryAdvanced(before, after map[string]int) bool {
	languagesRemoved, attachmentsRemoved := false, false
	for key, count := range after {
		previous, known := before[key]
		if strings.HasSuffix(key, "\x00source") && !known {
			return false
		}
		if strings.Contains(key, "\x00language:") && (!known || count > previous) {
			return false
		}
	}
	for key, count := range before {
		if strings.Contains(key, "\x00language:") && after[key] < count {
			languagesRemoved = true
		}
	}
	if languagesRemoved {
		return true
	}
	for key, count := range after {
		if strings.HasSuffix(key, "\x00attachments") && count > before[key] {
			return false
		}
	}
	for key, count := range before {
		if strings.HasSuffix(key, "\x00attachments") && after[key] < count {
			attachmentsRemoved = true
		}
	}
	return attachmentsRemoved
}

func reportDeliveryProgressDigest(documents []reportDeliveryDocument) string {
	type pending struct {
		Kind, SubjectID, SourceDigest string
		Languages, Attachments        []string
	}
	remaining := make([]pending, 0, len(documents))
	for _, d := range documents {
		remaining = append(remaining, pending{d.Kind, d.SubjectID, d.SourceDigest, d.MissingLanguages, d.MissingAttachments})
	}
	return valueHash(remaining)
}

func reportTextSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{"zh_cn": map[string]string{"type": "string"}, "en": map[string]string{"type": "string"}}, "required": []string{"zh_cn", "en"}, "description": "Substantive Chinese and English Markdown report prose: conclusions, reproduction, impact, remediation and open items. Cite exact commands and evidence without dumping protocol JSON or duplicating source manifests. Include actual registered screenshots with Markdown image links; state missing captures explicitly. Translation is not execution proof."}
}

// Unmarked single-language turns existed before scope was persisted. A receipt
// disambiguates their issued text from older bilingual replies without rewriting history.
func issuedLegacyReport(s *Snapshot, d reportDeliveryDocument, body ReportText) ReportText {
	if len(d.MissingLanguages) > 1 {
		return body
	}
	fixed := d.Existing
	fixed.SourceDigest = d.SourceDigest
	switch language := reportDeliveryLanguage(d); language {
	case "zh-CN":
		if substantiveReportText(body.ZhCN, language) {
			fixed.ZhCN = body.ZhCN
		}
	case "en":
		if substantiveReportText(body.En, language) {
			fixed.En = body.En
		}
	default:
		return body
	}
	raw, scoped := body, fixed
	raw.SourceDigest, scoped.SourceDigest = "", ""
	raw, _ = (reportCandidate{text: &raw, original: d.Original}).bodies()
	scoped, _ = (reportCandidate{text: &scoped, original: d.Original}).bodies()
	var issued *ReportText
	switch d.Kind {
	case "final":
		issued = s.Result.Report
	case "finding":
		if finding := findingByID(s, d.SubjectID); finding != nil {
			issued = finding.Report
		}
	case "stage":
		if s.WorkerCheckpoint != nil {
			issued = s.WorkerCheckpoint.Report
		}
	}
	if issued != nil && issued.SourceDigest == d.SourceDigest {
		for _, r := range s.Reports {
			if r.Kind == d.Kind && r.SubjectID == d.SubjectID && r.SourceDigest == d.SourceDigest &&
				(*issued == body && r.DocumentDigest == valueHash(raw) || *issued == fixed && r.DocumentDigest == valueHash(scoped)) {
				return *issued
			}
		}
	}
	for i := len(s.Reports) - 1; i >= 0; i-- {
		r := s.Reports[i]
		if r.Kind == d.Kind && r.SubjectID == d.SubjectID && r.SourceDigest == d.SourceDigest {
			if r.DocumentDigest == valueHash(scoped) {
				if r.DocumentDigest == valueHash(raw) && issued != nil && issued.SourceDigest == d.SourceDigest && (*issued == body || *issued == fixed) {
					return *issued
				}
				return fixed
			}
			return body
		}
	}
	return body
}

func reportDeliveryLanguage(d reportDeliveryDocument) string {
	if len(d.MissingLanguages) > 0 {
		return d.MissingLanguages[0]
	}
	if len(d.MissingAttachments) > 0 {
		if len(reportMissingImages(ReportText{ZhCN: d.Existing.ZhCN}, d.Source.Attachments)) > 0 {
			return "zh-CN"
		}
		return "en"
	}
	return ""
}
