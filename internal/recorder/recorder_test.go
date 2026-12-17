package recorder

import (
	"bytes"
	"strings"
	"testing"

	"agent-trace/internal/model"
	"agent-trace/internal/store"
)

func TestHandleHook_GeminiAndClaudeContracts(t *testing.T) {
	tmp := t.TempDir()
	cfg := store.Config{DataDir: tmp}

	cases := []struct {
		name       string
		agent      model.AgentType
		event      string
		stdin      string
		wantStdout string
	}{
		{
			name:       "gemini PreToolUse returns allow",
			agent:      model.AgentGemini,
			event:      "PreToolUse",
			stdin:      `{"conversationId":"conv-1","hookEventName":"PreToolUse","cwd":"/Users/kai/code/studyroom-account-manager","toolCall":{"id":"t1","name":"run_command","args":{"CommandLine":"go test ./..."}}}`,
			wantStdout: `{"decision":"allow"}`,
		},
		{
			name:       "gemini Stop returns empty decision",
			agent:      model.AgentGemini,
			event:      "Stop",
			stdin:      `{"conversationId":"conv-1","hookEventName":"Stop","terminationReason":"NO_TOOL_CALL"}`,
			wantStdout: `{"decision":""}`,
		},
		{
			name:       "claude PreToolUse returns empty object",
			agent:      model.AgentClaude,
			event:      "PreToolUse",
			stdin:      `{"session_id":"c-1","hook_event_name":"PreToolUse","cwd":"/Users/kai/code/study_manager_api","tool_use_id":"tu_1","tool_name":"Bash","tool_input":{"command":"git status"}}`,
			wantStdout: `{}`,
		},
		{
			name:       "malformed JSON still fails open",
			agent:      model.AgentGemini,
			event:      "PreToolUse",
			stdin:      `{bad json`,
			wantStdout: `{"decision":"allow"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			HandleHook(cfg, tc.agent, tc.event, strings.NewReader(tc.stdin), &out)
			got := strings.TrimSpace(out.String())
			if got != tc.wantStdout {
				t.Fatalf("stdout = %q, want %q", got, tc.wantStdout)
			}
		})
	}

	evs, err := store.ReadEvents(cfg.EventFilePath("gemini", "conv-1"))
	if err != nil {
		t.Fatalf("ReadEvents failed: %v", err)
	}
	if len(evs) != 2 {
		t.Fatalf("expected 2 events, got %d", len(evs))
	}
	if evs[0].ToolName != "run_command" || evs[0].ArgSummary != "go test ./..." {
		t.Fatalf("unexpected tool event: %+v", evs[0])
	}
}
