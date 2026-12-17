package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"agent-trace/internal/model"
	"agent-trace/internal/store"
)

func TestWebServerAPI(t *testing.T) {
	tmp := t.TempDir()
	cfg := store.Config{DataDir: tmp}
	inv0 := 0
	_ = cfg.AppendEvent(model.TraceEvent{TimestampMs: 1797490800000, Agent: model.AgentCodex, Event: "TurnStart", SessionID: "x1", Repo: "studyroom-account-manager", Model: "gpt-6.3-astra", PromptPreview: "测试"})
	_ = cfg.AppendEvent(model.TraceEvent{TimestampMs: 1797490802000, Agent: model.AgentCodex, Event: "PreToolUse", SessionID: "x1", InvocationNum: &inv0, ToolID: "c1", ToolName: "exec", ArgSummary: "go test"})
	_ = cfg.AppendEvent(model.TraceEvent{TimestampMs: 1797490805000, Agent: model.AgentCodex, Event: "PostToolUse", SessionID: "x1", ToolID: "c1", ToolName: "exec"})
	_ = cfg.AppendEvent(model.TraceEvent{TimestampMs: 1797490806000, Agent: model.AgentCodex, Event: "Stop", SessionID: "x1", TerminationReason: "done"})

	srv := NewServer(cfg, 0)
	h := srv.Handler()

	// 1. 静态首页与图标
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.Len() < 500 {
		t.Fatalf("GET / status=%d len=%d", rec.Code, rec.Body.Len())
	}
	reqIcon := httptest.NewRequest(http.MethodGet, "/favicon.svg", nil)
	recIcon := httptest.NewRecorder()
	h.ServeHTTP(recIcon, reqIcon)
	if recIcon.Code != http.StatusOK || recIcon.Body.Len() < 100 {
		t.Fatalf("GET /favicon.svg status=%d len=%d", recIcon.Code, recIcon.Body.Len())
	}

	// 2. 总览 API
	req2 := httptest.NewRequest(http.MethodGet, "/api/overview?days=0&repo=studyroom-account-manager", nil)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET /api/overview status=%d", rec2.Code)
	}
	var ov overviewResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &ov); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	if ov.Summary.SessionCount != 1 || len(ov.Sessions) != 1 {
		t.Fatalf("unexpected overview: sessions=%d summary=%+v", len(ov.Sessions), ov.Summary)
	}

	// 3. 单会话详情 API
	req3 := httptest.NewRequest(http.MethodGet, "/api/session?agent=codex&id=x1", nil)
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("GET /api/session status=%d", rec3.Code)
	}
	var rep model.SessionReport
	if err := json.Unmarshal(rec3.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	if rep.SessionID != "x1" || rep.TotalDurationMs != 6000 {
		t.Fatalf("unexpected session report: %+v", rep)
	}
}
