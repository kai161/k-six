package installer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent-trace/internal/model"
)

func TestInstallUninstall_IdempotentAndPreservesExistingHooks(t *testing.T) {
	home := t.TempDir()
	// 模拟三端目录与已有 Orca / 飞书配置（含 && 不应被转义成 \u0026）
	for _, d := range []string{".gemini/config", ".claude", ".codex"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	geminiPath := filepath.Join(home, ".gemini/config/hooks.json")
	claudePath := filepath.Join(home, ".claude/settings.json")
	codexPath := filepath.Join(home, ".codex/hooks.json")

	_ = os.WriteFile(geminiPath, []byte(`{"orca-status":{"Stop":[{"type":"command","command":"echo a && echo b"}]}}`), 0o644)
	_ = os.WriteFile(claudePath, []byte(`{"env":{"FOO":"bar"},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"orca && ok"}]}]}}`), 0o644)
	_ = os.WriteFile(codexPath, []byte(`{"hooks":{"PermissionRequest":[{"hooks":[{"type":"command","command":"feishu-notify && ok"}]}]}}`), 0o644)

	opts := Options{
		Home:    home,
		BinPath: "/usr/local/bin/agent-trace",
		Now:     time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC),
	}

	// 1. 默认安装：Gemini 6 事件，Claude 2 事件，Codex 默认不装
	changes, err := Install(opts)
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	byAgent := map[model.AgentType]Change{}
	for _, c := range changes {
		byAgent[c.Agent] = c
	}
	if byAgent[model.AgentGemini].Action != "installed" || len(byAgent[model.AgentGemini].Events) != 6 {
		t.Fatalf("gemini change unexpected: %+v", byAgent[model.AgentGemini])
	}
	if byAgent[model.AgentClaude].Action != "installed" || len(byAgent[model.AgentClaude].Events) != 2 {
		t.Fatalf("claude change unexpected: %+v", byAgent[model.AgentClaude])
	}
	if byAgent[model.AgentCodex].Action != "unchanged" || len(byAgent[model.AgentCodex].Events) != 0 {
		t.Fatalf("codex should be unchanged by default: %+v", byAgent[model.AgentCodex])
	}

	// 校验已有 Hook 完好且没有把 && 转义成 \u0026
	for _, p := range []string{geminiPath, claudePath, codexPath} {
		raw, _ := os.ReadFile(p)
		s := string(raw)
		if strings.Contains(s, `\u0026`) {
			t.Fatalf("%s escaped && to \\u0026", p)
		}
		if !strings.Contains(s, "&&") {
			t.Fatalf("%s lost existing hook command", p)
		}
	}

	// 2. 再次安装应完全幂等（unchanged）
	changes2, err := Install(opts)
	if err != nil {
		t.Fatalf("second Install failed: %v", err)
	}
	for _, c := range changes2 {
		if c.Action != "unchanged" {
			t.Fatalf("expected unchanged on second install, got %+v", c)
		}
	}

	// 3. 开启 --codex-approval 应只装 2 条 Codex Hook
	opts.CodexApproval = true
	changes3, err := Install(opts)
	if err != nil {
		t.Fatalf("Install with codex approval failed: %v", err)
	}
	for _, c := range changes3 {
		if c.Agent == model.AgentCodex {
			if c.Action != "installed" || len(c.Events) != 2 {
				t.Fatalf("codex approval install unexpected: %+v", c)
			}
		}
	}

	// 4. 卸载应移除所有 agent-trace Hook 且保留 Orca/飞书
	unChanges, err := Uninstall(opts)
	if err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	for _, c := range unChanges {
		if c.Action != "removed" {
			t.Fatalf("expected removed for %s, got %+v", c.Agent, c)
		}
	}
	for _, p := range []string{geminiPath, claudePath, codexPath} {
		raw, _ := os.ReadFile(p)
		s := string(raw)
		if strings.Contains(s, HookMarker) {
			t.Fatalf("%s still contains agent-trace hook after uninstall", p)
		}
		if !strings.Contains(s, "&&") {
			t.Fatalf("%s lost existing user hook after uninstall", p)
		}
	}
}
