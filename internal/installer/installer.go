// Package installer 负责把 agent-trace 的 Hook 幂等地合并进三端全局配置（以及干净移除），
// 修改前自动备份，且不会改动用户已有的其他 Hook（如 Orca、飞书审批、code-review-graph）。
//
// 安装策略：
//   - Gemini：安装完整事件集（原生 transcript 缺少最终回复结束时间，需 Hook 补毫秒级时间线）。
//   - Claude：只装 PermissionRequest + Stop（原生日志已有毫秒级时间戳，Hook 只用于拆分审批等待）。
//   - Codex：默认不装（原生 rollout 日志已足够）；--codex-approval 时只装 PermissionRequest + Stop，
//     需要用户在 Codex 中执行 /hooks 亲自信任（agent-trace 不会替用户写信任哈希）。
package installer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"agent-trace/internal/doctor"
	"agent-trace/internal/model"
)

// HookMarker 用于识别 agent-trace 自己写入的 Hook 命令。
const HookMarker = "agent-trace hook"

// geminiHookKey 是 Antigravity hooks.json 中 agent-trace 使用的顶级 Hook 名。
const geminiHookKey = "agent-trace"

// Options 控制安装/卸载行为。
type Options struct {
	// Home 用户主目录。
	Home string
	// BinPath Hook 命令中使用的 agent-trace 可执行文件绝对路径。
	BinPath string
	// Agents 指定要处理的端；为空时自动检测本机已安装的端。
	Agents []model.AgentType
	// CodexApproval 为 true 时给 Codex 安装审批等待 Hook（需用户在 Codex /hooks 中信任）。
	CodexApproval bool
	// DryRun 只输出计划变更，不落盘。
	DryRun bool
	// Now 用于生成备份文件名（便于测试）。
	Now time.Time
}

// Change 描述对某个配置文件的一次处理结果。
type Change struct {
	// Agent 所属端。
	Agent model.AgentType `json:"agent"`
	// File 被处理的配置文件。
	File string `json:"file"`
	// Action 处理结果：installed / updated / removed / unchanged / skipped。
	Action string `json:"action"`
	// Events 安装后的 agent-trace Hook 事件列表。
	Events []string `json:"events,omitempty"`
	// Backup 修改前的备份文件路径。
	Backup string `json:"backup,omitempty"`
	// Note 补充说明。
	Note string `json:"note,omitempty"`
}

var (
	claudeEvents      = []string{"PermissionRequest", "Stop"}
	codexEvents       = []string{"PermissionRequest", "Stop"}
	geminiFlatEvents  = []string{"SessionStart", "PreInvocation", "PostInvocation", "Stop"}
	geminiGroupEvents = []string{"PreToolUse", "PostToolUse"}
	// toolScopedEvents 是 Claude 中需要 matcher 的工具级事件。
	toolScopedEvents = map[string]bool{"PreToolUse": true, "PostToolUse": true, "PostToolUseFailure": true, "PermissionRequest": true}
)

// Install 把 agent-trace Hook 合并进选定各端的全局配置。
func Install(opts Options) ([]Change, error) {
	return run(opts, true)
}

// Uninstall 从三端全局配置中移除 agent-trace Hook，其他配置原样保留。
func Uninstall(opts Options) ([]Change, error) {
	return run(opts, false)
}

func run(opts Options, install bool) ([]Change, error) {
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	if install && opts.BinPath == "" {
		return nil, fmt.Errorf("缺少 agent-trace 可执行文件路径")
	}
	paths := doctor.DefaultPaths(opts.Home)
	agents := opts.Agents
	if len(agents) == 0 {
		agents = []model.AgentType{model.AgentGemini, model.AgentClaude, model.AgentCodex}
	}

	var changes []Change
	for _, ag := range agents {
		var (
			c   Change
			err error
		)
		switch ag {
		case model.AgentGemini:
			c, err = applyGemini(paths.GeminiHooks, filepath.Join(opts.Home, ".gemini"), opts, install)
		case model.AgentClaude:
			var events []string
			if install {
				events = claudeEvents
			}
			c, err = applyGrouped(model.AgentClaude, paths.ClaudeSettings, filepath.Join(opts.Home, ".claude"), events, opts, false)
		case model.AgentCodex:
			var events []string
			if install && opts.CodexApproval {
				events = codexEvents
			}
			c, err = applyGrouped(model.AgentCodex, paths.CodexHooks, filepath.Join(opts.Home, ".codex"), events, opts, true)
			if err == nil && install {
				if opts.CodexApproval {
					c.Note = "需要在 Codex CLI 中执行 /hooks，审核并信任 agent-trace 的 2 条 Hook 后才会生效"
				} else {
					c.Note = "默认不装 Hook，直接读取 Codex 原生日志（不统计审批等待；需要时加 --codex-approval）"
				}
			}
		default:
			return changes, fmt.Errorf("不支持的端：%s", ag)
		}
		if err != nil {
			return changes, err
		}
		changes = append(changes, c)
	}
	return changes, nil
}

// applyGemini 处理 Antigravity 的 hooks.json：顶级 key 为 Hook 名，agent-trace 独占一个 key。
func applyGemini(path, agentDir string, opts Options, install bool) (Change, error) {
	c := Change{Agent: model.AgentGemini, File: path}
	if !dirExists(agentDir) {
		c.Action, c.Note = "skipped", "未检测到 Antigravity（~/.gemini 不存在）"
		return c, nil
	}
	root, original, err := readJSONObject(path)
	if err != nil {
		return c, err
	}
	_, had := root[geminiHookKey]
	if install {
		spec := map[string]any{}
		for _, ev := range geminiFlatEvents {
			spec[ev] = []any{handler(opts.BinPath, model.AgentGemini, ev, "")}
		}
		for _, ev := range geminiGroupEvents {
			spec[ev] = []any{map[string]any{"matcher": "*", "hooks": []any{handler(opts.BinPath, model.AgentGemini, ev, "")}}}
		}
		raw, err := marshalNoEscape(spec)
		if err != nil {
			return c, err
		}
		root[geminiHookKey] = raw
		c.Events = append(append([]string{}, geminiFlatEvents...), geminiGroupEvents...)
		sort.Strings(c.Events)
	} else {
		delete(root, geminiHookKey)
	}
	return finish(c, path, root, original, had, install, opts)
}

// applyGrouped 处理 Claude settings.json / Codex hooks.json 这类 {"hooks": {Event: [group...]}} 结构。
// 先移除所有已有的 agent-trace handler，再按 events 追加新的分组，保证幂等。
func applyGrouped(agent model.AgentType, path, agentDir string, events []string, opts Options, codexStyle bool) (Change, error) {
	c := Change{Agent: agent, File: path}
	if !dirExists(agentDir) {
		c.Action, c.Note = "skipped", fmt.Sprintf("未检测到 %s（%s 不存在）", agent, agentDir)
		return c, nil
	}
	root, original, err := readJSONObject(path)
	if err != nil {
		return c, err
	}

	hooks := map[string][]json.RawMessage{}
	if raw, ok := root["hooks"]; ok && len(raw) > 0 {
		var byEvent map[string]json.RawMessage
		if err := json.Unmarshal(raw, &byEvent); err != nil {
			return c, fmt.Errorf("%s 的 hooks 字段格式异常：%w", path, err)
		}
		for ev, arr := range byEvent {
			var groups []json.RawMessage
			if err := json.Unmarshal(arr, &groups); err != nil {
				return c, fmt.Errorf("%s 的 hooks.%s 格式异常：%w", path, ev, err)
			}
			hooks[ev] = groups
		}
	}

	removed := 0
	for ev, groups := range hooks {
		kept, n, err := stripAgentTrace(groups)
		if err != nil {
			return c, err
		}
		removed += n
		hooks[ev] = kept
	}

	for _, ev := range events {
		group := map[string]any{"hooks": []any{handler(opts.BinPath, agent, ev, statusMessage(codexStyle))}}
		if !codexStyle && toolScopedEvents[ev] {
			group["matcher"] = "*"
		}
		raw, err := marshalNoEscape(group)
		if err != nil {
			return c, err
		}
		hooks[ev] = append(hooks[ev], raw)
	}

	byEvent := map[string]json.RawMessage{}
	for ev, groups := range hooks {
		if len(groups) == 0 {
			continue
		}
		raw, err := marshalNoEscape(groups)
		if err != nil {
			return c, err
		}
		byEvent[ev] = raw
	}
	if len(byEvent) == 0 {
		delete(root, "hooks")
	} else {
		raw, err := marshalNoEscape(byEvent)
		if err != nil {
			return c, err
		}
		root["hooks"] = raw
	}

	c.Events = append([]string{}, events...)
	return finish(c, path, root, original, removed > 0, len(events) > 0, opts)
}

// stripAgentTrace 从分组列表中移除 agent-trace handler；分组内只剩 agent-trace 时整组删除。
func stripAgentTrace(groups []json.RawMessage) ([]json.RawMessage, int, error) {
	var kept []json.RawMessage
	removed := 0
	for _, g := range groups {
		if !bytes.Contains(g, []byte(HookMarker)) {
			kept = append(kept, g)
			continue
		}
		var group map[string]json.RawMessage
		if err := json.Unmarshal(g, &group); err != nil {
			kept = append(kept, g)
			continue
		}
		var handlers []json.RawMessage
		if err := json.Unmarshal(group["hooks"], &handlers); err != nil {
			kept = append(kept, g)
			continue
		}
		var rest []json.RawMessage
		for _, h := range handlers {
			var hv struct {
				Command string `json:"command"`
			}
			if json.Unmarshal(h, &hv) == nil && strings.Contains(hv.Command, HookMarker) {
				removed++
				continue
			}
			rest = append(rest, h)
		}
		if len(rest) == 0 {
			continue
		}
		raw, err := marshalNoEscape(rest)
		if err != nil {
			return nil, removed, err
		}
		group["hooks"] = raw
		ng, err := marshalNoEscape(group)
		if err != nil {
			return nil, removed, err
		}
		kept = append(kept, ng)
	}
	return kept, removed, nil
}

// finish 对比前后内容决定动作；有变化时先备份再原子写回。
func finish(c Change, path string, root map[string]json.RawMessage, original []byte, had, nowInstalled bool, opts Options) (Change, error) {
	out, err := encodeIndented(root)
	if err != nil {
		return c, err
	}
	if original != nil && bytes.Equal(bytes.TrimSpace(out), bytes.TrimSpace(original)) {
		c.Action = "unchanged"
		return c, nil
	}
	switch {
	case nowInstalled && had:
		c.Action = "updated"
	case nowInstalled:
		c.Action = "installed"
	case had:
		c.Action = "removed"
	default:
		// 内容只是被重新格式化，没有 agent-trace 相关变化，不必写盘
		c.Action = "unchanged"
		return c, nil
	}
	if opts.DryRun {
		c.Note = strings.TrimSpace("[dry-run] " + c.Note)
		return c, nil
	}
	if original != nil {
		backup := fmt.Sprintf("%s.agent-trace.bak-%s", path, opts.Now.Format("20060102-150405"))
		if err := os.WriteFile(backup, original, 0o600); err != nil {
			return c, fmt.Errorf("备份 %s 失败：%w", path, err)
		}
		c.Backup = backup
	}
	if err := writeAtomic(path, out); err != nil {
		return c, err
	}
	return c, nil
}

func handler(bin string, agent model.AgentType, event, status string) map[string]any {
	h := map[string]any{
		"type":    "command",
		"command": fmt.Sprintf("%s hook --agent %s --event %s", shellQuote(bin), agent, event),
		"timeout": 5,
	}
	if status != "" {
		h["statusMessage"] = status
	}
	return h
}

func statusMessage(codexStyle bool) string {
	if codexStyle {
		return "Recording trace timing"
	}
	return ""
}

// shellQuote 路径含空格等特殊字符时用单引号包裹。
func shellQuote(s string) string {
	if strings.ContainsAny(s, " \t'\"$`\\") {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return s
}

func readJSONObject(path string) (map[string]json.RawMessage, []byte, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return map[string]json.RawMessage{}, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("读取 %s 失败：%w", path, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]json.RawMessage{}, data, nil
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, nil, fmt.Errorf("%s 不是合法 JSON，已停止修改：%w", path, err)
	}
	return root, data, nil
}

// marshalNoEscape 序列化时不转义 & < >，避免把 Orca 等 Hook 命令里的 && 改写成 \u0026。
func marshalNoEscape(v any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return json.RawMessage(bytes.TrimSpace(buf.Bytes())), nil
}

func encodeIndented(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeAtomic(path string, data []byte) error {
	mode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".agent-trace-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Chmod(name, mode); err != nil {
		_ = os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// ParseAgents 解析 --agents 参数（逗号分隔）。
func ParseAgents(raw string) ([]model.AgentType, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "all" {
		return nil, nil
	}
	var out []model.AgentType
	for _, p := range strings.Split(raw, ",") {
		ag := model.NormalizeAgent(strings.TrimSpace(strings.ToLower(p)))
		switch ag {
		case model.AgentGemini, model.AgentClaude, model.AgentCodex:
			out = append(out, ag)
		default:
			return nil, fmt.Errorf("未知的端：%q（可选 gemini, claude, codex）", p)
		}
	}
	return out, nil
}
