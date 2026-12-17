// Package doctor 检查 agent-trace 在三端的安装与采集健康度：Hook 是否安装、Codex Hook 是否已信任、最近是否真的采集到数据、本地缓存是否膨胀。
package doctor

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"agent-trace/internal/store"
)

// Status 表示单项检查结果等级。
type Status string

const (
	// StatusOK 检查通过。
	StatusOK Status = "OK"
	// StatusWarn 存在风险但不影响主要功能。
	StatusWarn Status = "WARN"
	// StatusFail 功能未生效，需要处理。
	StatusFail Status = "FAIL"
)

// Check 表示一项诊断结果。
type Check struct {
	// Area 检查对象（Binary / Gemini / Claude / Codex / Data）。
	Area string `json:"area"`
	// Status 检查结论。
	Status Status `json:"status"`
	// Summary 一句话结论。
	Summary string `json:"summary"`
	// Details 补充明细。
	Details []string `json:"details,omitempty"`
	// Fix 修复建议（Status 非 OK 时给出）。
	Fix string `json:"fix,omitempty"`
}

// Paths 汇总 doctor 需要读取的三端配置文件路径，便于测试注入。
type Paths struct {
	// Binary agent-trace 可执行文件路径。
	Binary string
	// GeminiHooks Antigravity 全局 hooks.json。
	GeminiHooks string
	// ClaudeSettings Claude Code 全局 settings.json。
	ClaudeSettings string
	// CodexHooks Codex 全局 hooks.json。
	CodexHooks string
	// CodexConfig Codex 全局 config.toml（存放 Hook 信任状态）。
	CodexConfig string
}

// DefaultPaths 返回当前用户下三端配置的默认路径。
func DefaultPaths(home string) Paths {
	return Paths{
		Binary:         filepath.Join(home, ".local", "bin", "agent-trace"),
		GeminiHooks:    filepath.Join(home, ".gemini", "config", "hooks.json"),
		ClaudeSettings: filepath.Join(home, ".claude", "settings.json"),
		CodexHooks:     filepath.Join(home, ".codex", "hooks.json"),
		CodexConfig:    filepath.Join(home, ".codex", "config.toml"),
	}
}

const hookMarker = "agent-trace hook"

// Run 执行全部检查。
func Run(cfg store.Config, p Paths) []Check {
	return []Check{
		checkBinary(p),
		checkGemini(cfg, p),
		checkClaude(cfg, p),
		checkCodex(cfg, p),
		checkData(cfg),
	}
}

func checkBinary(p Paths) Check {
	info, err := os.Stat(p.Binary)
	if err != nil {
		return Check{Area: "Binary", Status: StatusFail, Summary: "未找到 " + p.Binary,
			Fix: "在项目目录执行 go build 后安装到 ~/.local/bin/agent-trace，三端 Hook 都指向这个路径"}
	}
	if info.Mode()&0o111 == 0 {
		return Check{Area: "Binary", Status: StatusFail, Summary: p.Binary + " 没有可执行权限", Fix: "chmod +x " + p.Binary}
	}
	return Check{Area: "Binary", Status: StatusOK, Summary: fmt.Sprintf("%s（更新于 %s）", p.Binary, info.ModTime().Local().Format("01-02 15:04"))}
}

// hookEntry 表示 hooks 配置中一条指向 agent-trace 的 Hook。
type hookEntry struct {
	event      string
	groupIdx   int
	handlerIdx int
}

// findHookEntries 在 Claude/Codex 风格的 {"hooks": {Event: [{hooks:[{command}]}]}} 中查找 agent-trace Hook。
func findHookEntries(hooks map[string][]struct {
	Hooks []struct {
		Command string `json:"command"`
	} `json:"hooks"`
}) []hookEntry {
	var out []hookEntry
	for event, groups := range hooks {
		for gi, g := range groups {
			for hi, h := range g.Hooks {
				if strings.Contains(h.Command, hookMarker) {
					out = append(out, hookEntry{event: event, groupIdx: gi, handlerIdx: hi})
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].event < out[j].event })
	return out
}

type groupedHooksFile struct {
	Hooks map[string][]struct {
		Hooks []struct {
			Command string `json:"command"`
		} `json:"hooks"`
	} `json:"hooks"`
}

func checkGemini(cfg store.Config, p Paths) Check {
	data, err := os.ReadFile(p.GeminiHooks)
	if err != nil {
		return Check{Area: "Gemini", Status: StatusFail, Summary: "读取失败：" + p.GeminiHooks, Fix: "确认 Antigravity 全局 hooks.json 存在并包含 agent-trace 配置"}
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return Check{Area: "Gemini", Status: StatusFail, Summary: "hooks.json 不是合法 JSON：" + err.Error()}
	}
	raw, ok := root["agent-trace"]
	if !ok {
		return Check{Area: "Gemini", Status: StatusFail, Summary: "hooks.json 中没有 agent-trace 配置", Fix: "在 ~/.gemini/config/hooks.json 增加名为 agent-trace 的 Hook"}
	}
	var spec map[string]json.RawMessage
	_ = json.Unmarshal(raw, &spec)
	var events []string
	for k := range spec {
		if k != "enabled" && strings.Contains(string(spec[k]), hookMarker) {
			events = append(events, k)
		}
	}
	sort.Strings(events)
	if strings.Contains(string(spec["enabled"]), "false") {
		return Check{Area: "Gemini", Status: StatusFail, Summary: "agent-trace Hook 被设置为 enabled=false", Fix: "删除 enabled=false 或改为 true"}
	}
	return withActivity(cfg, "gemini", Check{Area: "Gemini", Summary: fmt.Sprintf("已安装 %d 个事件：%s", len(events), strings.Join(events, ", "))})
}

func checkClaude(cfg store.Config, p Paths) Check {
	data, err := os.ReadFile(p.ClaudeSettings)
	if err != nil {
		return Check{Area: "Claude", Status: StatusFail, Summary: "读取失败：" + p.ClaudeSettings}
	}
	var f groupedHooksFile
	if err := json.Unmarshal(data, &f); err != nil {
		return Check{Area: "Claude", Status: StatusFail, Summary: "settings.json 不是合法 JSON：" + err.Error()}
	}
	entries := findHookEntries(f.Hooks)
	if len(entries) == 0 {
		return Check{Area: "Claude", Status: StatusFail, Summary: "settings.json 中没有 agent-trace Hook", Fix: "在 ~/.claude/settings.json 的 hooks 下追加 agent-trace hook --agent claude"}
	}
	return withActivity(cfg, "claude", Check{Area: "Claude", Summary: fmt.Sprintf("已安装 %d 个事件：%s", len(entries), joinEvents(entries))})
}

func checkCodex(cfg store.Config, p Paths) Check {
	data, err := os.ReadFile(p.CodexHooks)
	if os.IsNotExist(err) {
		return codexTranscriptOnlyCheck(cfg)
	}
	if err != nil {
		return Check{Area: "Codex", Status: StatusFail, Summary: "读取失败：" + p.CodexHooks}
	}
	var f groupedHooksFile
	if err := json.Unmarshal(data, &f); err != nil {
		return Check{Area: "Codex", Status: StatusFail, Summary: "hooks.json 不是合法 JSON：" + err.Error()}
	}
	entries := findHookEntries(f.Hooks)
	if len(entries) == 0 {
		return codexTranscriptOnlyCheck(cfg)
	}

	configText := ""
	if b, err := os.ReadFile(p.CodexConfig); err == nil {
		configText = string(b)
	}
	absHooks, _ := filepath.Abs(p.CodexHooks)
	var untrusted, disabled []string
	for _, e := range entries {
		key := fmt.Sprintf("%s:%s:%d:%d", absHooks, toSnake(e.event), e.groupIdx, e.handlerIdx)
		state, found := CodexHookState(configText, key)
		switch {
		case !found || !strings.Contains(state, "trusted_hash"):
			untrusted = append(untrusted, e.event)
		case regexp.MustCompile(`(?m)^\s*enabled\s*=\s*false`).MatchString(state):
			disabled = append(disabled, e.event)
		}
	}

	c := Check{Area: "Codex", Summary: fmt.Sprintf("已安装 %d 个事件：%s", len(entries), joinEvents(entries))}
	if len(untrusted) > 0 {
		c.Status = StatusFail
		c.Details = append(c.Details, fmt.Sprintf("%d/%d 个 Hook 尚未信任（Codex 会直接跳过不执行）：%s", len(untrusted), len(entries), strings.Join(untrusted, ", ")))
		c.Fix = "打开 Codex CLI，输入 /hooks，在 Hook 列表中逐个审核并信任 agent-trace 相关条目（信任结果会写入 config.toml 的 [hooks.state]）。agent-trace 不会替你写信任哈希。"
	}
	if len(disabled) > 0 {
		c.Status = StatusFail
		c.Details = append(c.Details, "以下 Hook 在 config.toml 中被禁用："+strings.Join(disabled, ", "))
		if c.Fix == "" {
			c.Fix = "在 Codex 中执行 /hooks 重新启用，或把对应 [hooks.state] 中的 enabled 改为 true"
		}
	}
	if c.Status == StatusFail {
		c.Details = append(c.Details, activityLine(cfg, "codex"))
		return c
	}
	c.Details = append(c.Details, fmt.Sprintf("信任状态：%d/%d 已信任", len(entries), len(entries)))
	return withActivity(cfg, "codex", c)
}

func codexTranscriptOnlyCheck(cfg store.Config) Check {
	sessionsDir := cfg.CodexSessionsDir
	if _, err := os.Stat(sessionsDir); err != nil {
		return Check{
			Area:    "Codex",
			Status:  StatusOK,
			Summary: "未检测到 Codex 会话目录（跳过）",
		}
	}
	return Check{
		Area:    "Codex",
		Status:  StatusOK,
		Summary: "仅读取原生日志（未装 Hook，免信任步骤）",
		Details: []string{
			"已覆盖耗时拆解、Skill 审计、重复读文件与慢因诊断（不含审批等待）",
			"如需统计审批等待，执行：agent-trace install --codex-approval",
		},
	}
}

// CodexHookState 返回 config.toml 中某个 [hooks.state."<key>"] 表的正文（到下一个表头为止）。
func CodexHookState(configText, key string) (string, bool) {
	header := `[hooks.state."` + key + `"]`
	idx := strings.Index(configText, header)
	if idx < 0 {
		return "", false
	}
	body := configText[idx+len(header):]
	if next := strings.Index(body, "\n["); next >= 0 {
		body = body[:next]
	}
	return body, true
}

func checkData(cfg store.Config) Check {
	c := Check{Area: "Data", Status: StatusOK}
	var details []string
	var stale []string
	var total int64
	if entries, err := os.ReadDir(cfg.DataDir); err == nil {
		current := filepath.Base(cfg.CacheFilePath())
		for _, e := range entries {
			if e.IsDir() || !strings.HasPrefix(e.Name(), "cache-v") {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			total += info.Size()
			if e.Name() == current {
				details = append(details, fmt.Sprintf("当前缓存 %s：%s", e.Name(), humanSize(info.Size())))
			} else {
				stale = append(stale, fmt.Sprintf("%s (%s)", e.Name(), humanSize(info.Size())))
			}
		}
	}
	if len(stale) > 0 {
		c.Status = StatusWarn
		details = append(details, "旧版缓存待清理："+strings.Join(stale, ", "))
		c.Fix = "执行一次 agent-trace summary 或打开 agent-trace web，会自动清理旧缓存"
	}
	days := store.RetentionDays()
	if days > 0 {
		details = append(details, fmt.Sprintf("Hook 事件保留 %d 天（可通过 AGENT_TRACE_RETENTION_DAYS 调整）", days))
	} else {
		details = append(details, "Hook 事件不自动清理（AGENT_TRACE_RETENTION_DAYS=0）")
	}
	c.Summary = fmt.Sprintf("数据目录 %s，缓存合计 %s", cfg.DataDir, humanSize(total))
	c.Details = details
	return c
}

// withActivity 根据最近采集情况给出最终状态：已安装但 3 天内没有任何事件视为 WARN。
func withActivity(cfg store.Config, agent string, c Check) Check {
	files, latest := eventActivity(cfg, agent)
	c.Details = append(c.Details, activityLine(cfg, agent))
	switch {
	case files == 0:
		c.Status = StatusWarn
		c.Fix = "Hook 已配置但还没有采集到任何事件：在该端新开一次对话后再执行 agent-trace doctor 确认"
	case time.Since(latest) > 72*time.Hour:
		c.Status = StatusWarn
		c.Fix = "最近 3 天没有采集到事件：确认该端近期是否使用过，或 Hook 是否被客户端升级覆盖"
	default:
		if c.Status == "" {
			c.Status = StatusOK
		}
	}
	return c
}

func activityLine(cfg store.Config, agent string) string {
	files, latest := eventActivity(cfg, agent)
	if files == 0 {
		return "采集情况：尚无事件文件"
	}
	return fmt.Sprintf("采集情况：%d 个会话，最近一次事件 %s", files, latest.Local().Format("01-02 15:04"))
}

func eventActivity(cfg store.Config, agent string) (int, time.Time) {
	entries, err := os.ReadDir(cfg.EventsDir(agent))
	if err != nil {
		return 0, time.Time{}
	}
	n := 0
	var latest time.Time
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		n++
		if info, err := e.Info(); err == nil && info.ModTime().After(latest) {
			latest = info.ModTime()
		}
	}
	return n, latest
}

func joinEvents(entries []hookEntry) string {
	seen := make(map[string]bool)
	var names []string
	for _, e := range entries {
		if !seen[e.event] {
			seen[e.event] = true
			names = append(names, e.event)
		}
	}
	return strings.Join(names, ", ")
}

// toSnake 把 PascalCase 事件名转换为 Codex [hooks.state] 键中使用的 snake_case（PostToolUse -> post_tool_use）。
func toSnake(s string) string {
	var b strings.Builder
	for i, r := range s {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1fMB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fKB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%dB", n)
	}
}

// Print 以终端友好格式输出诊断结果，返回是否存在 FAIL。
func Print(w io.Writer, checks []Check) bool {
	hasFail := false
	for _, c := range checks {
		mark := "✓"
		switch c.Status {
		case StatusWarn:
			mark = "!"
		case StatusFail:
			mark = "✗"
			hasFail = true
		}
		fmt.Fprintf(w, "[%s] %-6s %s\n", mark, c.Area, c.Summary)
		for _, d := range c.Details {
			fmt.Fprintf(w, "           - %s\n", d)
		}
		if c.Fix != "" {
			fmt.Fprintf(w, "           修复：%s\n", c.Fix)
		}
	}
	return hasFail
}
