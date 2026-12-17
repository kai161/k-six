package analyzer

import (
	"os"
	"path/filepath"
	"testing"

	"agent-trace/internal/model"
	"agent-trace/internal/store"
)

func TestAnalyzeSession_HooksParallelToolsAndApproval(t *testing.T) {
	tmp := t.TempDir()
	cfg := store.Config{DataDir: tmp}

	inv0 := 0
	inv1 := 1
	events := []model.TraceEvent{
		{TimestampMs: 1000, Agent: model.AgentGemini, Event: "PreInvocation", SessionID: "s1", InvocationNum: &inv0, Repo: "studyroom-account-manager", Model: "gemini-4-neon-high", PromptPreview: "排查问题"},
		// LLM 推理 3000ms (1000 -> 4000)
		// 两个并行工具：t1 (4000->6000, 2000ms) 与 t2 (4500->7000, 2500ms)，合并墙钟应为 3000ms，累计 4500ms
		{TimestampMs: 4000, Agent: model.AgentGemini, Event: "PreToolUse", SessionID: "s1", ToolID: "t1", ToolName: "read_file", ArgSummary: "a.go"},
		{TimestampMs: 4500, Agent: model.AgentGemini, Event: "PreToolUse", SessionID: "s1", ToolID: "t2", ToolName: "read_file", ArgSummary: "b.go"},
		{TimestampMs: 6000, Agent: model.AgentGemini, Event: "PostToolUse", SessionID: "s1", ToolID: "t1", ToolName: "read_file"},
		{TimestampMs: 7000, Agent: model.AgentGemini, Event: "PostToolUse", SessionID: "s1", ToolID: "t2", ToolName: "read_file"},
		{TimestampMs: 7100, Agent: model.AgentGemini, Event: "PostInvocation", SessionID: "s1", InvocationNum: &inv0},
		// 第二次 LLM 推理 2900ms (7200 -> 10100) 后直接结束
		{TimestampMs: 7200, Agent: model.AgentGemini, Event: "PreInvocation", SessionID: "s1", InvocationNum: &inv1, Model: "gemini-4-neon-high"},
		{TimestampMs: 10100, Agent: model.AgentGemini, Event: "Stop", SessionID: "s1", TerminationReason: "NO_TOOL_CALL"},
	}
	for _, ev := range events {
		if err := cfg.AppendEvent(ev); err != nil {
			t.Fatalf("AppendEvent: %v", err)
		}
	}

	src := store.SessionSource{
		Agent:     model.AgentGemini,
		SessionID: "s1",
		HookPath:  cfg.EventFilePath("gemini", "s1"),
	}
	rep, err := AnalyzeSession(src)
	if err != nil {
		t.Fatalf("AnalyzeSession: %v", err)
	}
	if len(rep.Turns) != 1 {
		t.Fatalf("turns = %d, want 1", len(rep.Turns))
	}
	turn := rep.Turns[0]
	if turn.TotalDurationMs != 9100 {
		t.Fatalf("total = %d, want 9100", turn.TotalDurationMs)
	}
	if turn.LLMDurationMs != 5900 {
		t.Fatalf("llm = %d, want 5900", turn.LLMDurationMs)
	}
	if turn.ToolWallMs != 3000 {
		t.Fatalf("toolWall = %d, want 3000", turn.ToolWallMs)
	}
	if turn.ToolSumMs != 4500 {
		t.Fatalf("toolSum = %d, want 4500", turn.ToolSumMs)
	}
	if turn.OverheadMs != 200 {
		t.Fatalf("overhead = %d, want 200", turn.OverheadMs)
	}
}

func TestAnalyzeSession_ClaudeWithPermissionOverlayAndRepoSummary(t *testing.T) {
	tmp := t.TempDir()
	cfg := store.Config{DataDir: tmp}

	claudeLog := filepath.Join(tmp, "c1.jsonl")
	lines := `{"type":"user","timestamp":"2026-12-17T07:00:00.000Z","cwd":"/Users/kai/code/study_manager_api","sessionId":"c1","turnOrigin":"human","message":{"role":"user","content":"检查接口性能"}}
{"type":"api-request","id":"req1","timestamp":"2026-12-17T07:00:00.100Z"}
{"type":"assistant","timestamp":"2026-12-17T07:00:02.100Z","requestRef":"req1","cwd":"/Users/kai/code/study_manager_api","message":{"id":"m1","model":"claude-opus-5-5","role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"go test ./..."}}],"usage":{"input_tokens":1000,"cache_read_input_tokens":9000,"cache_creation_input_tokens":0,"output_tokens":200}}}
{"type":"user","timestamp":"2026-12-17T07:00:12.100Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","is_error":false}]}}
{"type":"api-request","id":"req2","timestamp":"2026-12-17T07:00:12.200Z"}
{"type":"assistant","timestamp":"2026-12-17T07:00:14.200Z","requestRef":"req2","message":{"id":"m2","model":"claude-opus-5-5","role":"assistant","content":[{"type":"text","text":"完成"}],"usage":{"input_tokens":500,"cache_read_input_tokens":9500,"cache_creation_input_tokens":0,"output_tokens":100}}}
`
	if err := os.WriteFile(claudeLog, []byte(lines), 0o644); err != nil {
		t.Fatalf("write claude log: %v", err)
	}

	// 叠加一条 PermissionRequest Hook，模拟审批等待 8 秒
	permTs := int64(1797490804100) // 2026-12-17T07:00:04.100Z
	if err := cfg.AppendEvent(model.TraceEvent{
		TimestampMs: permTs,
		Agent:       model.AgentClaude,
		Event:       "PermissionRequest",
		SessionID:   "c1",
		Repo:        "study_manager_api",
		ToolID:      "tu1",
		ToolName:    "Bash",
	}); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}

	rep, err := AnalyzeSession(store.SessionSource{
		Agent:          model.AgentClaude,
		SessionID:      "c1",
		HookPath:       cfg.EventFilePath("claude", "c1"),
		TranscriptPath: claudeLog,
	})
	if err != nil {
		t.Fatalf("AnalyzeSession: %v", err)
	}
	if rep.DataSource != "hook+transcript" {
		t.Fatalf("dataSource = %q, want hook+transcript", rep.DataSource)
	}
	if rep.LLMDurationMs != 4000 {
		t.Fatalf("llm = %d, want 4000", rep.LLMDurationMs)
	}
	if rep.ApprovalMs != 8000 {
		t.Fatalf("approval = %d, want 8000", rep.ApprovalMs)
	}
	if rep.ToolWallMs != 2000 {
		t.Fatalf("toolWall = %d, want 2000", rep.ToolWallMs)
	}
	if rep.CacheHitRate < 92.0 || rep.CacheHitRate > 93.0 {
		t.Fatalf("cacheHitRate = %.2f, want ~92.5", rep.CacheHitRate)
	}

	sum := BuildSummary([]*model.SessionReport{rep}, 7, "", "", "")
	if len(sum.Repos) != 1 || sum.Repos[0].Repo != "study_manager_api" {
		t.Fatalf("unexpected repos summary: %+v", sum.Repos)
	}
}

func TestWaitSplitApprovalDeductionAndInsights(t *testing.T) {
	tmp := t.TempDir()
	cfg := store.Config{DataDir: tmp}

	// 构造 Codex rollout 日志：含 1 个真实 exec (自报 Wall time 0.5 seconds，总耗时 10.5s 含 10s 审批) + 1 个 sleep 20s 阻塞等待
	codexLog := filepath.Join(tmp, "rollout-x2.jsonl")
	lines := `{"timestamp":"2026-12-17T07:00:00.000Z","type":"session_meta","payload":{"id":"x2","cwd":"/Users/kai/code/studyroom-account-manager"}}
{"timestamp":"2026-12-17T07:00:00.000Z","type":"turn_context","payload":{"turn_id":"t1","cwd":"/Users/kai/code/studyroom-account-manager","model":"gpt-6.3-astra"}}
{"timestamp":"2026-12-17T07:00:00.000Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}
{"timestamp":"2026-12-17T07:00:00.100Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"运行集成测试并等待完成"}]}}}
{"timestamp":"2026-12-17T07:00:04.000Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"c1","name":"exec","input":"go test ./..."}}
{"timestamp":"2026-12-17T07:00:14.500Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c1","output":"Script completed\nWall time 0.5 seconds\nPASS"}}
{"timestamp":"2026-12-17T07:00:16.500Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"c2","name":"sleep","input":"20"}}
{"timestamp":"2026-12-17T07:00:36.500Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c2","output":"done"}}
{"timestamp":"2026-12-17T07:00:38.500Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t1"}}
`
	if err := os.WriteFile(codexLog, []byte(lines), 0o644); err != nil {
		t.Fatalf("write codex log: %v", err)
	}

	// 叠加 PermissionRequest Hook
	if err := cfg.AppendEvent(model.TraceEvent{
		TimestampMs: 1797490804100, // 07:00:04.100Z
		Agent:       model.AgentCodex,
		Event:       "PermissionRequest",
		SessionID:   "x2",
		ToolID:      "c1",
		ToolName:    "exec",
	}); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}

	rep, err := AnalyzeSession(store.SessionSource{
		Agent:          model.AgentCodex,
		SessionID:      "x2",
		HookPath:       cfg.EventFilePath("codex", "x2"),
		TranscriptPath: codexLog,
	})
	if err != nil {
		t.Fatalf("AnalyzeSession: %v", err)
	}
	if rep.Kind != model.KindInteractive {
		t.Fatalf("kind = %q, want interactive", rep.Kind)
	}
	// exec 总耗时 10500ms，自报 Wall time 500ms -> 精准扣减后 ApprovalMs = 10000ms，真实 ToolWallMs = 500ms
	if rep.ApprovalMs != 10000 {
		t.Fatalf("approvalMs = %d, want 10000", rep.ApprovalMs)
	}
	if rep.ToolWallMs != 500 {
		t.Fatalf("toolWallMs = %d, want 500", rep.ToolWallMs)
	}
	// sleep 20000ms 应独立计入 WaitMs
	if rep.WaitMs != 20000 {
		t.Fatalf("waitMs = %d, want 20000", rep.WaitMs)
	}
	// 应自动生成 wait_heavy 和 approval_wait 两条慢因诊断
	hasWait, hasAppr := false, false
	for _, ins := range rep.Insights {
		if ins.Code == "wait_heavy" {
			hasWait = true
		}
		if ins.Code == "approval_wait" {
			hasAppr = true
		}
	}
	if !hasWait || !hasAppr {
		t.Fatalf("expected wait_heavy and approval_wait insights, got: %+v", rep.Insights)
	}
}

func TestClassifySessionKind(t *testing.T) {
	if got := ClassifySessionKind(&model.SessionReport{Model: "codex-auto-review"}); got != model.KindAutoReview {
		t.Fatalf("got %q, want auto-review", got)
	}
	if got := ClassifySessionKind(&model.SessionReport{FirstPrompt: "[WORKBENCH_EXECUTION: 执行]"}); got != model.KindWorkbench {
		t.Fatalf("got %q, want workbench", got)
	}
	if got := ClassifySessionKind(&model.SessionReport{FirstPrompt: "Look around: find what is waiting"}); got != model.KindCron {
		t.Fatalf("got %q, want cron", got)
	}
	if got := ClassifySessionKind(&model.SessionReport{FirstPrompt: "帮我排查权益退订"}); got != model.KindInteractive {
		t.Fatalf("got %q, want interactive", got)
	}
}
