package parser

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"

	"agent-trace/internal/model"
)

var (
	// skillNameRe 匹配 SKILL.md 所在目录名（即 Skill 名称）。
	skillNameRe = regexp.MustCompile(`(?i)([A-Za-z0-9_.\-]+)/SKILL\.md`)
	// skillsDirRe 匹配 skills/ 目录下的 Skill 名称（兼容 marketplace/builtin 中间层）。
	skillsDirRe = regexp.MustCompile(`skills/(?:marketplace/|builtin/|built-in/|official/)?([A-Za-z0-9_.\-]+)`)
	// skillToolArgRe 匹配 Claude Skill 工具入参中的 Skill 名称。
	skillToolArgRe = regexp.MustCompile(`"(?:skill|command|name)"\s*:\s*"([^"]+)"`)
	// filePathRe 提取参数中的文件路径。
	filePathRe = regexp.MustCompile(`(?:/Users/[^\s"'` + "`" + `),;]+|[\w./-]+\.(?:go|ts|tsx|js|jsx|py|md|yaml|yml|json|toml|sql|proto))`)
	// segmentSplitRe 把一段脚本拆成多条子命令（换行、分号、&&、||、多次 exec_command、数组中的多条命令字符串）。
	segmentSplitRe = regexp.MustCompile(`\n|;|&&|\|\||exec_command\(|'\s*,\s*'|"\s*,\s*"|\x60\s*,\s*\x60`)
	// readVerbRe 匹配只读查看类命令。
	readVerbRe = regexp.MustCompile(`(?:^|[\s'"\x60(])(?:cat|sed\s+-n|rg|grep|head|tail|nl|find|ls|less|wc)\s`)
	// writeRe 匹配写文件 / 打补丁类操作。
	writeRe = regexp.MustCompile(`(?i)apply_patch|\*\*\* begin patch|\bcat\s*>{1,2}|\bcat\s*<<|\btee\s|\bsed\s+-i`)
)

// primaryArgKeys 是工具 JSON 入参中真正代表"操作对象"的字段（排除 description / toolSummary 等描述性字段，避免误判）。
var primaryArgKeys = []string{
	"CommandLine", "command", "cmd", "input",
	"file_path", "path", "Path", "AbsolutePath", "TargetFile", "SearchPath", "DirectoryPath",
	"pattern", "Pattern", "query", "Query", "url", "Url", "skill",
}

// IntentLabel 返回业务意图的中文展示名称。
func IntentLabel(intent model.ToolIntent) string {
	switch intent {
	case model.IntentExploreRead:
		return "探索读代码"
	case model.IntentCodeEdit:
		return "写/改代码"
	case model.IntentTestCheck:
		return "测试/构建/合规"
	case model.IntentGitOps:
		return "Git 巡检/提交"
	case model.IntentQueryEnv:
		return "查DB/日志/接口"
	case model.IntentWait:
		return "阻塞等待"
	case model.IntentKBRules:
		return "规则/知识库加载"
	case model.IntentSkillLoad:
		return "Skill 触发加载"
	case model.IntentDelegate:
		return "子 Agent 委派"
	case model.IntentMeta:
		return "计划/状态更新"
	case model.IntentFinalAnswer:
		return "最终总结回复"
	default:
		return "其他脚本/工具"
	}
}

// CheckKindLabel 返回检查子类型的中文名称。
func CheckKindLabel(kind string) string {
	switch kind {
	case "unit_test":
		return "单元/集成测试 (go test / pytest)"
	case "compliance":
		return "框架合规检查 (framework-v2)"
	case "build_lint":
		return "构建/静态检查 (build / vet / lint)"
	case "git_inspect":
		return "Git 状态/差异巡检"
	default:
		return kind
	}
}

// ExtractPrimaryArg 若入参是 JSON，则只取代表操作对象的字段（命令/路径/查询），丢弃描述性字段；否则原样返回。
func ExtractPrimaryArg(fullArg string) string {
	trimmed := strings.TrimSpace(fullArg)
	if !strings.HasPrefix(trimmed, "{") {
		return fullArg
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
		return fullArg
	}
	var parts []string
	for _, k := range primaryArgKeys {
		if v, ok := m[k]; ok {
			switch val := v.(type) {
			case string:
				if strings.TrimSpace(val) != "" {
					parts = append(parts, val)
				}
			case []any:
				for _, item := range val {
					if s, ok := item.(string); ok {
						parts = append(parts, s)
					}
				}
			}
		}
	}
	if len(parts) == 0 {
		return fullArg
	}
	return strings.Join(parts, "\n")
}

// segResult 表示单条子命令的分类结果。
type segResult struct {
	intent model.ToolIntent
	prio   int
	check  string
	target string
	skill  string
}

// 子命令优先级：一段脚本的主意图取优先级最高的子命令（真正"干活"的动作压过附带的读取）。
const (
	prioOther      = 0
	prioMeta       = 5
	prioSkill      = 20
	prioKB         = 30
	prioGitInspect = 40
	prioExplore    = 50
	prioGitWrite   = 60
	prioQuery      = 70
	prioTest       = 80
	prioEdit       = 90
)

// ClassifyToolIntent 基于工具名与完整入参，识别业务意图、Skill 名称（可能多个，逗号分隔）、检查类型与目标标识。
// 对 shell/exec 类脚本会拆成子命令逐条分类，避免整段脚本被其中一个关键词带偏。
func ClassifyToolIntent(toolName, fullArg string) (intent model.ToolIntent, skillName, checkKind, targetKey string) {
	name := strings.ToLower(strings.TrimSpace(toolName))
	arg := ExtractPrimaryArg(fullArg)

	if ClassifyToolCategory(name) == model.ToolCatWait || name == "request_user_input_async" || name == "request_user_input" {
		return model.IntentWait, "", "", name
	}

	switch {
	case isMetaTool(name):
		return model.IntentMeta, "", "", ""
	case isDelegateTool(name):
		return model.IntentDelegate, "", "", ""
	case name == "skill":
		if m := skillToolArgRe.FindStringSubmatch(fullArg); len(m) == 2 {
			return model.IntentSkillLoad, m[1], "", m[1]
		}
		return model.IntentSkillLoad, "(unknown)", "", ""
	case isWebTool(name):
		return model.IntentQueryEnv, "", "", ""
	case isEditTool(name):
		return model.IntentCodeEdit, "", "", extractShortFileTarget(arg)
	case isReadTool(name):
		r := classifyReadTarget(arg, fullArg)
		return r.intent, r.skill, "", r.target
	case strings.Contains(name, "mcp"):
		if containsMetaKeyword(strings.ToLower(arg)) {
			return model.IntentMeta, "", "", ""
		}
		return model.IntentQueryEnv, "", "", ""
	}

	// shell / exec / 未知工具：拆子命令逐条分类
	best := segResult{intent: model.IntentOther, prio: -1}
	bestCheck, bestCheckRank := "", 0
	var skills []string
	seenSkill := make(map[string]bool)

	for _, seg := range segmentSplitRe.Split(arg, -1) {
		if strings.TrimSpace(seg) == "" {
			continue
		}
		r := classifySegment(seg, arg)
		if r.skill != "" && !seenSkill[r.skill] {
			seenSkill[r.skill] = true
			skills = append(skills, r.skill)
		}
		if rank := checkRank(r.check); rank > bestCheckRank {
			bestCheck, bestCheckRank = r.check, rank
		}
		if r.prio > best.prio {
			best = r
		}
	}
	if best.prio < 0 {
		best = segResult{intent: model.IntentOther}
	}
	target := best.target
	if target == "" && best.check != "" {
		target = best.check
	}
	return best.intent, strings.Join(skills, ","), bestCheck, target
}

// classifySegment 对单条子命令做分类。
func classifySegment(seg, whole string) segResult {
	l := strings.ToLower(seg)
	switch {
	case containsMetaKeyword(l):
		return segResult{intent: model.IntentMeta, prio: prioMeta}
	case strings.Contains(l, "write_stdin"):
		// 轮询一个已启动的长命令（等 go test / 部署等输出），本质是等待
		return segResult{intent: model.IntentWait, prio: 15}
	case strings.Contains(l, "tab.") || strings.Contains(l, "cua.") || strings.Contains(l, "agent.browsers"):
		// 浏览器 / 桌面自动化操作，归入环境交互
		return segResult{intent: model.IntentQueryEnv, prio: prioQuery}
	case writeRe.MatchString(seg):
		return segResult{intent: model.IntentCodeEdit, prio: prioEdit, target: extractShortFileTarget(seg)}
	case strings.Contains(l, "framework-v2-compliance") || strings.Contains(l, "compliance-checker") || strings.Contains(l, "compliance_checker"):
		return segResult{intent: model.IntentTestCheck, prio: prioTest, check: "compliance"}
	case strings.Contains(l, "go test") || strings.Contains(l, "pytest") || strings.Contains(l, "npm test") ||
		strings.Contains(l, "pnpm test") || strings.Contains(l, "vitest") || strings.Contains(l, "jest "):
		return segResult{intent: model.IntentTestCheck, prio: prioTest, check: "unit_test"}
	case strings.Contains(l, "golangci") || strings.Contains(l, "go vet") || strings.Contains(l, "go build") ||
		strings.Contains(l, "eslint") || strings.Contains(l, "tsc ") || strings.Contains(l, "make build") ||
		strings.Contains(l, "make test") || strings.Contains(l, "make lint"):
		return segResult{intent: model.IntentTestCheck, prio: prioTest, check: "build_lint"}
	case strings.Contains(l, "git commit") || strings.Contains(l, "git push") || strings.Contains(l, "git merge") ||
		strings.Contains(l, "git checkout") || strings.Contains(l, "git switch") || strings.Contains(l, "git worktree") ||
		strings.Contains(l, "git pull") || strings.Contains(l, "git rebase") || strings.Contains(l, "git fetch") ||
		strings.Contains(l, "git cherry-pick") || strings.Contains(l, "git stash"):
		return segResult{intent: model.IntentGitOps, prio: prioGitWrite, target: "git_write"}
	case (readVerbRe.MatchString(seg) || strings.Contains(l, "read(")) &&
		(strings.Contains(l, "skill.md") || strings.Contains(l, "/skills/") || strings.Contains(l, "work-agent-kb")):
		// 读 Skill/知识库文件：路径里可能出现 mozi 等字样，必须先于"查环境"判断
		return classifyReadTarget(seg, whole)
	case strings.Contains(l, "mozi") || strings.Contains(l, "psql") || strings.Contains(l, "nacos") ||
		strings.Contains(l, "curl ") || strings.Contains(l, "sls ") || strings.Contains(l, "feishu") ||
		strings.Contains(l, "lark-cli") || strings.Contains(l, "select ") || strings.Contains(l, "mcp__") ||
		strings.Contains(l, "web_search") || strings.Contains(l, "urllib") || strings.Contains(l, "requests.") ||
		strings.Contains(l, "node:sqlite") || strings.Contains(l, "sqlite3"):
		return segResult{intent: model.IntentQueryEnv, prio: prioQuery}
	case strings.Contains(l, "git status") || strings.Contains(l, "git diff") || strings.Contains(l, "git log") ||
		strings.Contains(l, "git branch") || strings.Contains(l, "git show") || strings.Contains(l, "git rev-parse"):
		return segResult{intent: model.IntentGitOps, prio: prioGitInspect, check: "git_inspect", target: "git_inspect"}
	case readVerbRe.MatchString(seg) || strings.Contains(l, "read("):
		return classifyReadTarget(seg, whole)
	default:
		return segResult{intent: model.IntentOther, prio: prioOther}
	}
}

// classifyReadTarget 判断一次只读操作读的是 Skill、知识库/规则还是业务代码。
func classifyReadTarget(seg, whole string) segResult {
	l := strings.ToLower(seg)
	if strings.Contains(l, "skill.md") || strings.Contains(l, "/skills/") {
		return segResult{intent: model.IntentSkillLoad, prio: prioSkill, skill: extractSkillName(seg, whole), target: extractShortFileTarget(seg)}
	}
	if strings.Contains(l, "work-agent-kb") || strings.Contains(l, "memory.md") ||
		strings.Contains(l, "agents.md") || strings.Contains(l, "gemini.md") || strings.Contains(l, "claude.md") {
		return segResult{intent: model.IntentKBRules, prio: prioKB, target: extractShortFileTarget(seg)}
	}
	return segResult{intent: model.IntentExploreRead, prio: prioExplore, target: extractShortFileTarget(seg)}
}

// extractSkillName 依次从 SKILL.md 所在目录、skills/<name> 路径中提取 Skill 名称。
func extractSkillName(seg, whole string) string {
	if m := skillNameRe.FindStringSubmatch(seg); len(m) == 2 && !isGenericDir(m[1]) {
		return m[1]
	}
	if m := skillsDirRe.FindStringSubmatch(seg); len(m) == 2 && !isGenericDir(m[1]) {
		return m[1]
	}
	if m := skillsDirRe.FindStringSubmatch(whole); len(m) == 2 && !isGenericDir(m[1]) {
		return m[1]
	}
	return "(unknown)"
}

func isGenericDir(name string) bool {
	switch strings.ToLower(name) {
	case "", ".", "..", "skills", "marketplace", "builtin", "built-in", "official", "scripts", "references":
		return true
	}
	return false
}

func checkRank(kind string) int {
	switch kind {
	case "compliance":
		return 4
	case "unit_test":
		return 3
	case "build_lint":
		return 2
	case "git_inspect":
		return 1
	}
	return 0
}

func containsMetaKeyword(l string) bool {
	return strings.Contains(l, "update_running_status") || strings.Contains(l, "update_plan") ||
		strings.Contains(l, "update_focus") || strings.Contains(l, "update_steps")
}

func isMetaTool(name string) bool {
	switch name {
	case "update_focus", "update_steps", "todowrite", "update_plan", "update_running_status", "task_boundary", "notify_user", "system_message":
		return true
	}
	return false
}

func isDelegateTool(name string) bool {
	switch name {
	case "task", "agent", "invoke_subagent", "send_message", "spawn_agent", "run_workflow", "close_agent",
		"list_agents", "followup_task", "interrupt_agent", "manage_subagents":
		return true
	}
	return false
}

func isWebTool(name string) bool {
	return strings.Contains(name, "search_web") || strings.Contains(name, "websearch") ||
		strings.Contains(name, "web_search") || strings.Contains(name, "webfetch") ||
		strings.Contains(name, "read_url") || strings.Contains(name, "browser")
}

func isEditTool(name string) bool {
	return strings.Contains(name, "edit") || strings.Contains(name, "write") ||
		strings.Contains(name, "patch") || strings.Contains(name, "replace") ||
		strings.Contains(name, "save") || name == "create_file"
}

func isReadTool(name string) bool {
	switch name {
	case "ls", "find", "glob", "grep", "list_dir", "grep_search", "find_by_name", "codebase_search", "codebase-retrieval":
		return true
	}
	return strings.Contains(name, "read") || strings.Contains(name, "view")
}

// IsBatchedCommand 判断单次 shell/exec 调用内部是否已做批处理或并行（如 Promise.all、多次 exec_command、多条命令合并）。
func IsBatchedCommand(toolName, fullArg string) bool {
	name := strings.ToLower(strings.TrimSpace(toolName))
	if name != "exec" && name != "bash" && name != "run_command" && name != "js" {
		return false
	}
	if strings.Contains(fullArg, "Promise.all") || strings.Contains(fullArg, "Promise.allSettled") {
		return true
	}
	if strings.Count(fullArg, "tools.exec_command") >= 2 ||
		strings.Count(fullArg, ";;") >= 1 ||
		strings.Count(fullArg, "&&") >= 2 {
		return true
	}
	return false
}

// PrimaryInvocationIntent 选出一次模型调用批次的主业务意图：按各意图的工具耗时加权，耗时最多者胜出（同耗时按优先级）。
func PrimaryInvocationIntent(tools []model.ToolSpan) model.ToolIntent {
	if len(tools) == 0 {
		return model.IntentFinalAnswer
	}
	weight := make(map[model.ToolIntent]int64, len(tools))
	for _, t := range tools {
		intent := t.Intent
		if intent == "" {
			intent, _, _, _ = ClassifyToolIntent(t.Name, t.ArgSummary)
		}
		weight[intent] += t.DurationMs + 1
	}
	best := model.IntentOther
	var bestW int64 = -1
	for intent, w := range weight {
		if w > bestW || (w == bestW && intentPriority(intent) > intentPriority(best)) {
			best, bestW = intent, w
		}
	}
	return best
}

func intentPriority(intent model.ToolIntent) int {
	switch intent {
	case model.IntentCodeEdit:
		return prioEdit
	case model.IntentTestCheck:
		return prioTest
	case model.IntentQueryEnv:
		return prioQuery
	case model.IntentGitOps:
		return prioGitWrite
	case model.IntentExploreRead:
		return prioExplore
	case model.IntentKBRules:
		return prioKB
	case model.IntentSkillLoad:
		return prioSkill
	case model.IntentWait:
		return 15
	case model.IntentDelegate:
		return 10
	case model.IntentMeta:
		return prioMeta
	}
	return prioOther
}

// extractShortFileTarget 从工具参数中提取精简可读的文件路径（保留最后两级目录/文件名）。
func extractShortFileTarget(fullArg string) string {
	m := filePathRe.FindString(fullArg)
	if m == "" {
		return ""
	}
	clean := filepath.Clean(strings.Trim(m, "\"'`"))
	base := filepath.Base(clean)
	dir := filepath.Base(filepath.Dir(clean))
	if dir != "" && dir != "." && dir != "/" {
		return dir + "/" + base
	}
	return base
}
