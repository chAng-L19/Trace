package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"trace/internal/agent"
)

func TestReportRepairIsExplicitAndDoesNotExecute(t *testing.T) {
	calls := 0
	server, a := fixture(t, providerFunc(func(context.Context, agent.ModelRequest) (agent.ModelResponse, error) {
		calls++
		return agent.ModelResponse{Content: "unused"}, nil
	}))
	s, err := a.Create("Preserve the report files")
	if err != nil {
		t.Fatal(err)
	}
	report := agent.ReportText{ZhCN: "已保存本次检查结论，来源与清理状态保持原样。缺少文件仅需按原字节恢复，不重新执行目标。", En: "The saved conclusion and source state remain unchanged. Missing files are restored from the exact saved report bytes without executing the target again."}
	raw, _ := json.Marshal(map[string]any{"trace_result": agent.Result{Status: "incomplete", Summary: "Saved conclusion", Report: &report}})
	s, err = a.Store().Update(s.Run.ID, func(saved *agent.Snapshot) error {
		saved.Run.Status = agent.StatusCompleted
		saved.Messages = append(saved.Messages, agent.Message{Role: "assistant", Content: string(raw)})
		return nil
	})
	if err != nil || len(s.Reports) != 1 {
		t.Fatalf("archive fixture: %+v %v", s.Reports, err)
	}
	receipt := s.Reports[0]
	var original []byte
	var missing string
	for _, ref := range receipt.Files {
		if len(ref.Name) > 6 && ref.Name[len(ref.Name)-6:] == ".en.md" {
			f, err := a.Store().OpenArtifact(ref.Hash)
			if err != nil {
				t.Fatal(err)
			}
			missing = f.Name()
			original, err = io.ReadAll(f)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(missing); err != nil {
				t.Fatal(err)
			}
		}
	}
	if missing == "" {
		t.Fatal("missing English fixture")
	}
	get := httptest.NewRecorder()
	server.Handler().ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/api/runs/"+s.Run.ID+"/export?format=report&language=en&report_id="+receipt.ID, nil))
	if get.Code == 200 {
		t.Fatal("GET silently reconstructed a missing file")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("download changed CAS")
	}
	post := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/runs/"+s.Run.ID+"/reports/repair", bytes.NewBufferString("{}"))
	request.Header.Set("Content-Type", "application/json")
	server.Handler().ServeHTTP(post, request)
	var result struct{ Complete bool }
	json.Unmarshal(post.Body.Bytes(), &result)
	restored, err := os.ReadFile(missing)
	if post.Code != 200 || !result.Complete || err != nil || !bytes.Equal(original, restored) || calls != 0 {
		t.Fatalf("explicit reconstruction: HTTP %d, body=%s err=%v calls=%d", post.Code, post.Body, err, calls)
	}
	after, err := a.Store().Load(s.Run.ID)
	if err != nil || len(after.Requests) != len(s.Requests) || len(after.Actions) != len(s.Actions) || after.Reports[0].ID != receipt.ID || after.Run.PromptHash != s.Run.PromptHash {
		t.Fatal("repair created execution or rewrote the saved identity")
	}
}
