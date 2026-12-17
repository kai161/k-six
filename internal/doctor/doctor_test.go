package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent-trace/internal/store"
)

func TestCheckCodex_UntrustedHooksAreReported(t *testing.T) {
	tmp := t.TempDir()
	hooksPath := filepath.Join(tmp, "hooks.json")
	configPath := filepath.Join(tmp, "config.toml")

	hooks := `{"hooks":{
	  "PostToolUse":[
	    {"hooks":[{"type":"command","command":"orca-hook"}]},
	    {"hooks":[{"type":"command","command":"/x/agent-trace hook --agent codex --event PostToolUse"}]}
	  ],
	  "Stop":[{"hooks":[{"type":"command","command":"/x/agent-trace hook --agent codex --event Stop"}]}]
	}}`
	if err := os.WriteFile(hooksPath, []byte(hooks), 0o644); err != nil {
		t.Fatal(err)
	}
	// 只有 Stop 已信任；PostToolUse 第 2 组没有信任记录
	config := "[hooks.state.\"" + hooksPath + ":post_tool_use:0:0\"]\ntrusted_hash = \"sha256:a\"\n\n" +
		"[hooks.state.\"" + hooksPath + ":stop:0:0\"]\nenabled = true\ntrusted_hash = \"sha256:b\"\n"
	if err := os.WriteFile(configPath, []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}

	c := checkCodex(store.Config{DataDir: tmp}, Paths{CodexHooks: hooksPath, CodexConfig: configPath})
	if c.Status != StatusFail {
		t.Fatalf("status = %s, want FAIL", c.Status)
	}
	joined := strings.Join(c.Details, "\n")
	if !strings.Contains(joined, "1/2") || !strings.Contains(joined, "PostToolUse") || strings.Contains(joined, "Stop") && strings.Contains(joined, "尚未信任（Codex 会直接跳过不执行）：Stop") {
		t.Fatalf("unexpected details: %s", joined)
	}
	if !strings.Contains(c.Fix, "/hooks") {
		t.Fatalf("fix should point to /hooks: %s", c.Fix)
	}
}

func TestToSnake(t *testing.T) {
	for in, want := range map[string]string{
		"PostToolUse":       "post_tool_use",
		"UserPromptSubmit":  "user_prompt_submit",
		"Stop":              "stop",
		"PermissionRequest": "permission_request",
	} {
		if got := toSnake(in); got != want {
			t.Fatalf("toSnake(%q) = %q, want %q", in, got, want)
		}
	}
}
