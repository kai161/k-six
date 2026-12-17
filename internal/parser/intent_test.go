package parser

import (
	"testing"

	"agent-trace/internal/model"
)

func TestClassifyToolIntent_CodexWrappedScriptsAndSkills(t *testing.T) {
	cases := []struct {
		name      string
		tool      string
		arg       string
		wantInt   model.ToolIntent
		wantSkill string
		wantCheck string
	}{
		{
			name:      "skill read in codex exec",
			tool:      "exec",
			arg:       `text((await tools.exec_command({cmd:'cat /Users/kai/.agents/skills/mozi-log-query/SKILL.md'})).output)`,
			wantInt:   model.IntentSkillLoad,
			wantSkill: "mozi-log-query",
		},
		{
			name:    "kb read in codex exec",
			tool:    "exec",
			arg:     `await eval(load("cmd"))("cat /Users/kai/code/work-agent-kb/MEMORY.md")`,
			wantInt: model.IntentKBRules,
		},
		{
			name:      "unit test inside exec",
			tool:      "exec",
			arg:       "// @exec: {\"yield_time_ms\": 60000}\nawait tools.exec_command({cmd:'go test ./internal/...' })",
			wantInt:   model.IntentTestCheck,
			wantCheck: "unit_test",
		},
		{
			name:      "compliance check",
			tool:      "Bash",
			arg:       `{"command":"python3 scripts/framework-v2-compliance-checker.py --strict-spec","description":"run checks"}`,
			wantInt:   model.IntentTestCheck,
			wantCheck: "compliance",
		},
		{
			name:      "git diff inspect",
			tool:      "run_command",
			arg:       `git diff --stat`,
			wantInt:   model.IntentGitOps,
			wantCheck: "git_inspect",
		},
		{
			name:    "wait tool",
			tool:    "sleep",
			arg:     `20`,
			wantInt: model.IntentWait,
		},
		{
			name:    "explore read file",
			tool:    "read_file",
			arg:     `/Users/kai/code/studyroom-account-manager/internal/service/entitlement.go`,
			wantInt: model.IntentExploreRead,
		},
		{
			name:    "apply_patch touching SKILL.md is an edit, not a skill load",
			tool:    "exec",
			arg:     "text(await tools.apply_patch(\"*** Begin Patch\\n*** Update File: /Users/kai/.agents/skills/spear/SKILL.md\\n@@\\n-a\\n+b\\n*** End Patch\"))",
			wantInt: model.IntentCodeEdit,
		},
		{
			name:      "mixed skill + code read is exploration, skill still recorded",
			tool:      "exec",
			arg:       `await Promise.all([tools.exec_command({cmd:'cat /Users/kai/.agents/skills/spear/SKILL.md'}), tools.exec_command({cmd:'rg -n Foo /Users/kai/code/gil_admin/app'})])`,
			wantInt:   model.IntentExploreRead,
			wantSkill: "spear",
		},
		{
			name:      "multiple skills in one exec",
			tool:      "exec",
			arg:       `await Promise.all([tools.exec_command({cmd:'cat /Users/kai/.agents/skills/mozi-log-query/SKILL.md'}), tools.exec_command({cmd:'cat /Users/kai/.agent/skills/marketplace/spear/SKILL.md'})])`,
			wantInt:   model.IntentSkillLoad,
			wantSkill: "mozi-log-query,spear",
		},
		{
			name:    "heredoc write is an edit",
			tool:    "Bash",
			arg:     `{"command":"cat > /tmp/x.go <<'EOF'\npackage x\nEOF"}`,
			wantInt: model.IntentCodeEdit,
		},
		{
			name:    "codex status update is meta",
			tool:    "exec",
			arg:     `await tools.mcp__codex_app__update_running_status({status:"working"})`,
			wantInt: model.IntentMeta,
		},
		{
			name:    "description field does not drive classification",
			tool:    "Bash",
			arg:     `{"command":"grep -rn stringifyTeacherID app/","description":"select feishu logs via curl "}`,
			wantInt: model.IntentExploreRead,
		},
		{
			name:    "subagent delegation",
			tool:    "invoke_subagent",
			arg:     `{"Role":"Codebase Researcher"}`,
			wantInt: model.IntentDelegate,
		},
		{
			name:    "git switch is a git write op",
			tool:    "Bash",
			arg:     `{"command":"git switch -c feature/offline-stage3-1217"}`,
			wantInt: model.IntentGitOps,
		},
		{
			name:      "mozi official skill layer",
			tool:      "exec",
			arg:       `tools.exec_command({cmd:"cat /Users/kai/.mozi/skills/official/mozi-data-query/SKILL.md"})`,
			wantInt:   model.IntentSkillLoad,
			wantSkill: "mozi-data-query",
		},
		{
			name:    "polling a running command is waiting",
			tool:    "exec",
			arg:     `const r=await tools.write_stdin({session_id:44991,chars:"",yield_time_ms:30000})`,
			wantInt: model.IntentWait,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotInt, gotSkill, gotCheck, _ := ClassifyToolIntent(tc.tool, tc.arg)
			if gotInt != tc.wantInt {
				t.Fatalf("intent = %q, want %q", gotInt, tc.wantInt)
			}
			if gotSkill != tc.wantSkill {
				t.Fatalf("skill = %q, want %q", gotSkill, tc.wantSkill)
			}
			if gotCheck != tc.wantCheck {
				t.Fatalf("check = %q, want %q", gotCheck, tc.wantCheck)
			}
		})
	}
}

func TestRefineRepo_NoisyDirsUseHints(t *testing.T) {
	hints := map[string]int{
		"/Users/kai/code/gil_admin":   3,
		"/Users/kai/code/gil_ucenter": 1,
	}
	if got := RefineRepo("2026-12-14-a4b1c082", "/Users/kai/Documents/Codex/2026-12-14-a4b1c082", hints); got != "gil_admin" {
		t.Fatalf("got %q, want gil_admin", got)
	}
	if got := RefineRepo("~", "/Users/kai", nil); got != "(home)" {
		t.Fatalf("got %q, want (home)", got)
	}
	if got := RefineRepo("2026-12-10-ai-341f02db", "/Users/kai/Documents/Codex/2026-12-10/ai", nil); got != "(codex-scratch)" {
		t.Fatalf("got %q, want (codex-scratch)", got)
	}
	if got := RefineRepo("studyroom-account-manager", "/Users/kai/code/studyroom-account-manager", hints); got != "studyroom-account-manager" {
		t.Fatalf("clean repo should be kept, got %q", got)
	}
	paths := FindRepoPaths(`cat /Users/kai/code/work-agent-kb/MEMORY.md; rg x /Users/kai/code/gil_admin/app`)
	if len(paths) != 1 || paths[0] != "/Users/kai/code/gil_admin" {
		t.Fatalf("FindRepoPaths = %v", paths)
	}
}
