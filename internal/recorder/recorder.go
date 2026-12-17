package recorder

import (
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"time"

	"agent-trace/internal/model"
	"agent-trace/internal/store"
)

// rawHookPayload 兼容 Gemini (camelCase) 与 Claude/Codex (snake_case) 的 Hook stdin 结构。
type rawHookPayload struct {
	// 通用会话与路径字段
	ConversationID string   `json:"conversationId"`
	SessionIDSnake string   `json:"session_id"`
	SessionIDCamel string   `json:"sessionId"`
	WorkspacePaths []string `json:"workspacePaths"`
	TranscriptPath string   `json:"transcriptPath"`
	TranscriptSnk  string   `json:"transcript_path"`
	Cwd            string   `json:"cwd"`
	ModelName      string   `json:"modelName"`
	Model          string   `json:"model"`

	// 事件名称字段
	HookEventName string `json:"hookEventName"`
	HookEventSnk  string `json:"hook_event_name"`

	// 用户输入字段
	LastUserInput string `json:"lastUserInput"`
	Prompt        string `json:"prompt"`
	UserPrompt    string `json:"user_prompt"`

	// Gemini 调用序号与 step
	InvocationNum *int `json:"invocationNum"`
	StepIdx       *int `json:"stepIdx"`

	// Gemini 工具调用结构
	ToolCall *struct {
		ID   string          `json:"id"`
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	} `json:"toolCall"`

	// Claude / Codex 工具调用字段
	ToolUseID    string          `json:"tool_use_id"`
	ToolCallID   string          `json:"call_id"`
	ToolName     string          `json:"tool_name"`
	ToolInput    json.RawMessage `json:"tool_input"`
	Error        string          `json:"error"`
	ErrorMessage string          `json:"error_message"`

	// Stop 字段
	TerminationReason string `json:"terminationReason"`
	StopReason        string `json:"stop_reason"`
}

// HandleHook 处理单次生命周期 Hook 调用：解析 stdin、追加毫秒打点并输出合法的放行 JSON。
// 始终保证 fail-open：即使解析或写盘失败也会向 stdout 输出合规放行结果，不阻断 Agent。
func HandleHook(cfg store.Config, agent model.AgentType, fallbackEvent string, r io.Reader, w io.Writer) {
	nowMs := time.Now().UnixMilli()
	rawBytes, _ := io.ReadAll(io.LimitReader(r, 2*1024*1024))

	var payload rawHookPayload
	_ = json.Unmarshal(rawBytes, &payload)

	rawEvent := firstNonEmpty(payload.HookEventName, payload.HookEventSnk, fallbackEvent)
	normEvent := normalizeHookEvent(rawEvent)
	sid := firstNonEmpty(payload.ConversationID, payload.SessionIDSnake, payload.SessionIDCamel)

	// 即使缺少 sid 也不阻塞，直接放行
	if sid != "" && normEvent != "" {
		cwd := payload.Cwd
		if cwd == "" && len(payload.WorkspacePaths) > 0 {
			cwd = payload.WorkspacePaths[0]
		}
		ev := model.TraceEvent{
			TimestampMs:       nowMs,
			Agent:             agent,
			Event:             normEvent,
			RawEvent:          rawEvent,
			SessionID:         sid,
			Model:             firstNonEmpty(payload.ModelName, payload.Model),
			Cwd:               cwd,
			Repo:              store.ResolveRepo(cwd),
			TranscriptPath:    firstNonEmpty(payload.TranscriptPath, payload.TranscriptSnk),
			InvocationNum:     payload.InvocationNum,
			StepIdx:           payload.StepIdx,
			Error:             TruncateText(firstNonEmpty(payload.Error, payload.ErrorMessage), 160),
			TerminationReason: firstNonEmpty(payload.TerminationReason, payload.StopReason),
		}

		if payload.ToolCall != nil {
			ev.ToolID = payload.ToolCall.ID
			ev.ToolName = payload.ToolCall.Name
			ev.ArgSummary = SummarizeArgs(payload.ToolCall.Args)
		} else {
			ev.ToolID = firstNonEmpty(payload.ToolUseID, payload.ToolCallID)
			ev.ToolName = payload.ToolName
			ev.ArgSummary = SummarizeArgs(payload.ToolInput)
		}

		// 仅在轮次起点记录用户输入预览，减少重复落盘体积
		if normEvent == "TurnStart" || (normEvent == "PreInvocation" && (payload.InvocationNum == nil || *payload.InvocationNum == 0)) {
			ev.PromptPreview = TruncateText(firstNonEmpty(payload.LastUserInput, payload.Prompt, payload.UserPrompt), 120)
		}

		_ = cfg.AppendEvent(ev)
	}

	writeAllowOutput(agent, rawEvent, w)
}

// normalizeHookEvent 将三端不同的 Hook 事件名归一化为统一内部事件名。
func normalizeHookEvent(raw string) string {
	switch raw {
	case "SessionStart", "session_start":
		return "SessionStart"
	case "UserPromptSubmit", "user_prompt_submit":
		return "TurnStart"
	case "PreInvocation":
		return "PreInvocation"
	case "PostInvocation":
		return "PostInvocation"
	case "PreToolUse", "pre_tool_use":
		return "PreToolUse"
	case "PostToolUse", "post_tool_use", "PostToolUseFailure":
		return "PostToolUse"
	case "PermissionRequest", "permission_request":
		return "PermissionRequest"
	case "Stop", "stop", "StopFailure", "Interrupt", "interrupt":
		return "Stop"
	default:
		return raw
	}
}

// writeAllowOutput 严格按各端 Hook 协议向 stdout 输出放行响应。
func writeAllowOutput(agent model.AgentType, rawEvent string, w io.Writer) {
	if agent == model.AgentGemini {
		switch rawEvent {
		case "PreToolUse":
			_, _ = io.WriteString(w, "{\"decision\":\"allow\"}\n")
			return
		case "Stop":
			_, _ = io.WriteString(w, "{\"decision\":\"\"}\n")
			return
		}
	}
	_, _ = io.WriteString(w, "{}\n")
}

// SummarizeArgs 从工具参数 JSON 中提取简短可读摘要（优先命令/路径/查询词）。
func SummarizeArgs(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		// 可能是字符串形式的入参（如 Codex custom_tool_call）
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return TruncateText(s, 100)
		}
		return ""
	}
	priorityKeys := []string{
		"CommandLine", "command", "cmd",
		"Path", "file_path", "path", "TargetFile", "AbsolutePath",
		"query", "Query", "pattern", "Pattern", "url", "Url",
		"Role", "Description", "focus", "input",
	}
	for _, k := range priorityKeys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return TruncateText(s, 100)
			}
		}
	}
	// 兜底取第一个字符串字段
	for _, v := range m {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return TruncateText(s, 80)
		}
	}
	return ""
}

// TruncateText 清理换行并按 rune 长度截断文本。
func TruncateText(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	// 压缩多余空白
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	// 先粗截断（留余量避免密钥被截一半后漏掉），再脱敏，最后精截断
	if len(runes) > maxRunes+64 {
		runes = runes[:maxRunes+64]
	}
	runes = []rune(Redact(string(runes)))
	if len(runes) <= maxRunes {
		return string(runes)
	}
	return string(runes[:maxRunes]) + "..."
}

var redactPatterns = []struct {
	re   *regexp.Regexp
	repl string
}{
	// Authorization: Bearer xxx / Bearer xxx
	{regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=\-]{6,}`), "${1}***"},
	// 各类 key=value / key: value 形式的密钥字段（含 PGPASSWORD=、ANTHROPIC_AUTH_TOKEN=、"api_key": "..."）
	{regexp.MustCompile(`(?i)([A-Za-z0-9_\-]*(?:token|secret|password|passwd|api[_-]?key|access[_-]?key|private[_-]?key)[A-Za-z0-9_\-]*["']?\s*[:=]\s*["']?)([^\s"'&,;}]{4,})`), "${1}***"},
	// 数据库连接串中的密码 scheme://user:pass@host
	{regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.\-]*://[^:/\s@]+:)([^@\s]+)(@)`), "${1}***${3}"},
	// 常见厂商密钥前缀
	{regexp.MustCompile(`\b(sk-[A-Za-z0-9_\-]{6})[A-Za-z0-9_\-]{10,}`), "${1}***"},
	{regexp.MustCompile(`\b(gh[pousr]_)[A-Za-z0-9]{16,}`), "${1}***"},
	{regexp.MustCompile(`\b(AKIA)[A-Z0-9]{12,}`), "${1}***"},
}

// Redact 对文本中的常见密钥、令牌与连接串密码打码，避免写入缓存或展示在看板上。
func Redact(s string) string {
	if s == "" {
		return s
	}
	for _, p := range redactPatterns {
		s = p.re.ReplaceAllString(s, p.repl)
	}
	return s
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
