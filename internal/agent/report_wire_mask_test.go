package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReportDeliveryMasksRetiredExistingOnWire(t *testing.T) {
	testReportDeliveryMaskOnWire(t, false, false)
}

func TestReportDeliveryLegacyWholeMaskOnWire(t *testing.T) {
	t.Run("verified", func(t *testing.T) { testReportDeliveryMaskOnWire(t, true, false) })
	t.Run("invalid_pin_no_request", func(t *testing.T) { testReportDeliveryMaskOnWire(t, true, true) })
}

func testReportDeliveryMaskOnWire(t *testing.T, legacy, corrupt bool) {
	const old = "retired-translation-fixture"
	zh := u7Text.ZhCN + " 保留提示：" + old
	wire := make(chan []Message, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Messages []Message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			http.Error(w, "invalid request", 400)
			return
		}
		wire <- q.Messages
		var docs []reportDeliveryDocument
		if len(q.Messages) == 0 || json.Unmarshal([]byte(strings.TrimPrefix(q.Messages[len(q.Messages)-1].Content, reportDeliveryInstruction)), &docs) != nil || len(docs) != 1 {
			http.Error(w, "missing requested document", 400)
			return
		}
		reply, _ := json.Marshal(map[string]ReportText{"trace_report": {SourceDigest: docs[0].SourceDigest, ZhCN: "展示副本不应替换已验收的原始中文正文。", En: u7Text.En}})
		delta, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]string{"content": string(reply)}, "finish_reason": "stop"}}})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", delta)
	}))
	defer server.Close()
	prov := &OpenAIProvider{BaseURL: server.URL, Model: "fixture"}
	a, store := newTestAgent(t, prov)
	id := createTestRun(t, a)
	store.ConfigureReportSecrets([]string{old})
	snap, err := store.Update(id, func(s *Snapshot) error {
		s.Run.ReportPolicy = "all"
		s.Messages = append(s.Messages, Message{Role: "user", Content: "Keep operator hint: " + old})
		resultValidationClaim(t, s, Result{Status: "failed", Summary: "短结论", Report: &ReportText{ZhCN: zh}})
		if !continueForReport(s) {
			return fmt.Errorf("fixture did not request translation")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Reports) != 1 || len(snap.Reports[0].MaskSpans[reportFieldKey(zh)]) == 0 {
		t.Fatal("missing original field pin")
	}
	if legacy {
		r := &snap.Reports[0]
		c := deliveryReportCandidates(&snap)[0]
		body, _ := c.bodies()
		r.MaskSpans = nil
		raw := renderArchivedReport(c, *r, "zh-CN", body.ZhCN)
		start := strings.Index(raw, old)
		if start < 1 {
			t.Fatal("missing raw old field")
		}
		r.MaskSpans = map[string][][2]int{"zh-CN": {{start, start + len(old)}}}
		view, ok := applyReportMask(raw, r.MaskSpans["zh-CN"])
		if !ok || view != u7Read(t, store, r.Files[0].Hash) {
			t.Fatal("fixture is not the exact originally issued file")
		}
		if corrupt {
			r.MaskSpans["zh-CN"][0][0]--
		}
		if err := store.savePreparedLocked(snap); err != nil {
			t.Fatal(err)
		}
	}
	pinned := valueHash(snap.Reports[0])
	reopened, err := NewStore(store.root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopened.ConfigureReportSecrets([]string{"replacement-fixture"})
	resumed, err := New(reopened, prov, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	req, err := resumed.preparePiRequest(ctx, id)
	if corrupt {
		if err == nil {
			t.Fatal("damaged old mask admitted for delivery")
		}
		s, loadErr := reopened.loadRawLocked(id)
		if loadErr != nil || s.Run.Status != StatusPaused || s.ReportDelivery == nil || !strings.Contains(s.ReportDelivery.Error, "issued zh-CN file") || len(s.Requests) != len(snap.Requests) || valueHash(s.Reports[0]) != pinned {
			t.Fatalf("missing durable rejection before request: %v", loadErr)
		}
		select {
		case <-wire:
			t.Fatal("request sent after rejection")
		default:
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	resp, err := resumed.complete(ctx, id, req)
	if err != nil {
		t.Fatal(err)
	}
	archived, err := reopened.loadRawLocked(id)
	if err != nil {
		t.Fatal(err)
	}
	var received []Message
	select {
	case received = <-wire:
	default:
		t.Fatal("provider did not send the request")
	}
	if len(archived.Requests) != len(snap.Requests)+1 {
		t.Fatal("expected one archived delivery request")
	}
	for _, messages := range [][]Message{archived.Requests[len(archived.Requests)-1].Messages, received} {
		for _, m := range messages {
			if strings.Contains(m.Content, old) {
				t.Fatal("retired key in request")
			}
		}
		if len(messages) != 3 || !strings.Contains(messages[1].Content, "Keep operator hint: [redacted]") || !strings.Contains(messages[2].Content, "保留提示：[redacted]") {
			t.Fatal("projection lost source facts or accepted text")
		}
	}
	retries := 0
	_, _, err = resumed.settlePiResponse(ctx, id, req, resp, nil, &retries)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := reopened.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	refreshResult(&saved)
	if legacy {
		if len(saved.Reports) < 2 || len(saved.Reports[len(saved.Reports)-1].Files) != 2 || saved.Reports[len(saved.Reports)-1].TranslationStatus != "complete" {
			t.Fatal("missing completed bilingual revision")
		}
		for _, f := range saved.Reports[len(saved.Reports)-1].Files {
			content := u7Read(t, reopened, f.Hash)
			if strings.Contains(content, old) {
				t.Fatal("retired credential in translated CAS")
			}
		}
	}
	if saved.Result.Report == nil || saved.Result.Report.ZhCN != zh || saved.Result.Report.En != u7Text.En || valueHash(saved.Reports[0]) != pinned {
		t.Fatal("outbound projection replaced the accepted source or old receipt")
	}
}
