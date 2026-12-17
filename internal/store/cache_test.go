package store

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"agent-trace/internal/model"
)

func TestLoadReportsCached_IncrementalHitAndInvalidate(t *testing.T) {
	tmp := t.TempDir()
	cfg := Config{DataDir: tmp}

	// 创建一个模拟会话事件文件
	if err := cfg.AppendEvent(model.TraceEvent{
		TimestampMs: 1797490800000,
		Agent:       model.AgentGemini,
		Event:       "SessionStart",
		SessionID:   "s1",
	}); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}

	sources := []SessionSource{{
		Agent:     model.AgentGemini,
		SessionID: "s1",
		HookPath:  cfg.EventFilePath("gemini", "s1"),
		ModTime:   time.Now(),
	}}

	var parseCalls atomic.Int32
	fakeParse := func(src SessionSource) (*model.SessionReport, error) {
		parseCalls.Add(1)
		return &model.SessionReport{
			SessionID:    src.SessionID,
			Agent:        src.Agent,
			Kind:         model.KindInteractive,
			Repo:         "agent-trace",
			LastActiveAt: time.Now(),
			Turns:        []model.TurnMetrics{{Index: 1, TotalDurationMs: 1000}},
		}, nil
	}

	// 第一次应 miss 并落盘缓存
	reps1, cs1 := LoadReportsCached(cfg, sources, fakeParse)
	if len(reps1) != 1 || cs1.Hits != 0 || cs1.Misses != 1 || parseCalls.Load() != 1 {
		t.Fatalf("first load unexpected: reps=%d stats=%+v calls=%d", len(reps1), cs1, parseCalls.Load())
	}

	// 第二次未变动应 100% 命中缓存，不调用 parseFn
	reps2, cs2 := LoadReportsCached(cfg, sources, fakeParse)
	if len(reps2) != 1 || cs2.Hits != 1 || cs2.Misses != 0 || parseCalls.Load() != 1 {
		t.Fatalf("second load should hit cache: reps=%d stats=%+v calls=%d", len(reps2), cs2, parseCalls.Load())
	}

	// 追加新事件改变文件大小后，应触发增量重解析
	if err := cfg.AppendEvent(model.TraceEvent{
		TimestampMs: 1797490805000,
		Agent:       model.AgentGemini,
		Event:       "Stop",
		SessionID:   "s1",
	}); err != nil {
		t.Fatalf("AppendEvent 2: %v", err)
	}
	reps3, cs3 := LoadReportsCached(cfg, sources, fakeParse)
	if len(reps3) != 1 || cs3.Hits != 0 || cs3.Misses != 1 || parseCalls.Load() != 2 {
		t.Fatalf("third load should re-parse changed file: reps=%d stats=%+v calls=%d", len(reps3), cs3, parseCalls.Load())
	}
}

func TestResolveRepo_CustomRules(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("AGENT_TRACE_DIR", tmp)
	ClearRepoCache()
	defer ClearRepoCache()

	rulesJSON := `{"exact":{"k-k":"studyroom-account-manager"},"prefix":{"req-":"workbench"}}`
	if err := os.WriteFile(filepath.Join(tmp, "repos.json"), []byte(rulesJSON), 0o644); err != nil {
		t.Fatalf("write repos.json: %v", err)
	}

	if got := ResolveRepo("/tmp/nonexistent/k-k"); got != "studyroom-account-manager" {
		t.Fatalf("exact rule = %q, want studyroom-account-manager", got)
	}
	if got := ResolveRepo("/tmp/nonexistent/req-20261217-001"); got != "workbench" {
		t.Fatalf("prefix rule = %q, want workbench", got)
	}
}
