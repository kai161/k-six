package parser

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"agent-trace/internal/model"
	"agent-trace/internal/recorder"
)

type geminiEntry struct {
	StepIndex       int    `json:"step_index"`
	Source          string `json:"source"`
	Type            string `json:"type"`
	Status          string `json:"status"`
	CreatedAt       string `json:"created_at"`
	Model           string `json:"model"`
	InputTokens     int64  `json:"input_tokens"`
	CacheReadTokens int64  `json:"cache_read_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	ExitCode        *int   `json:"exit_code"`
	Content         string `json:"content"`
	ToolCalls       []struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"tool_calls"`
}

var (
	geminiUserReqRe   = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)
	geminiCreatedAtRe = regexp.MustCompile(`(?m)^Created At:\s*(\S+)`)
	geminiDoneAtRe    = regexp.MustCompile(`(?m)^Completed At:\s*(\S+)`)
)

// ParseGeminiTranscript 解析 Antigravity 原生 transcript.jsonl。
func ParseGeminiTranscript(sessionID, path string) (*ParsedTranscript, error) {
	pt := &ParsedTranscript{
		Agent:     model.AgentGemini,
		SessionID: sessionID,
		Path:      path,
	}

	var currentTurn *model.TurnMetrics
	var currentInv *model.InvocationMetrics
	var pendingCalls []struct {
		name      string
		arg       string
		intent    model.ToolIntent
		skillName string
		checkKind string
		targetKey string
		isBatched bool
	}
	pendingIdx := 0

	flushTurn := func() {
		if currentTurn == nil {
			return
		}
		if currentInv != nil {
			finalizeGeminiInvocation(currentInv)
			currentTurn.Invocations = append(currentTurn.Invocations, *currentInv)
			currentInv = nil
		}
		FinalizeTurn(currentTurn)
		pt.Turns = append(pt.Turns, *currentTurn)
		currentTurn = nil
	}

	err := ForEachJSONLine(path, func(line []byte) error {
		var e geminiEntry
		if json.Unmarshal(line, &e) != nil {
			return nil
		}
		tsMs := ParseTimeMs(e.CreatedAt)
		if tsMs > 0 {
			t := time.UnixMilli(tsMs)
			if pt.StartedAt.IsZero() || t.Before(pt.StartedAt) {
				pt.StartedAt = t
			}
			if t.After(pt.LastActiveAt) {
				pt.LastActiveAt = t
			}
		}

		switch e.Type {
		case "USER_INPUT":
			flushTurn()
			prompt := extractGeminiPrompt(e.Content)
			if pt.Cwd == "" {
				if inferred := InferCwdFromText(e.Content); inferred != "" {
					pt.Cwd = inferred
				}
			}
			currentTurn = &model.TurnMetrics{
				Index:         len(pt.Turns) + 1,
				PromptPreview: recorder.TruncateText(prompt, 120),
				StartMs:       tsMs,
				EndMs:         tsMs,
			}
			pendingCalls = nil
			pendingIdx = 0

		case "PLANNER_RESPONSE":
			if currentTurn == nil {
				currentTurn = &model.TurnMetrics{
					Index:   len(pt.Turns) + 1,
					StartMs: tsMs,
					EndMs:   tsMs,
				}
			}
			if currentInv != nil {
				finalizeGeminiInvocation(currentInv)
				currentTurn.Invocations = append(currentTurn.Invocations, *currentInv)
			}
			if e.Model != "" && pt.Model == "" {
				pt.Model = e.Model
			}
			inv := &model.InvocationMetrics{
				Index:           len(currentTurn.Invocations),
				Model:           e.Model,
				StartMs:         tsMs,
				LLMEndMs:        tsMs,
				EndMs:           tsMs,
				InputTokens:     e.InputTokens,
				CacheReadTokens: e.CacheReadTokens,
				OutputTokens:    e.OutputTokens,
			}
			currentInv = inv

			pendingCalls = pendingCalls[:0]
			pendingIdx = 0
			for _, tc := range e.ToolCalls {
				rawJoined := joinGeminiArgsRaw(tc.Args)
				argSum := cleanGeminiArgMap(tc.Args)
				if pt.Cwd == "" {
					if inferred := InferCwdFromText(rawJoined); inferred != "" {
						pt.Cwd = inferred
					}
				}
				rawJSON := marshalCleanGeminiArgs(tc.Args)
				pt.AddRepoHint(ExtractPrimaryArg(rawJSON))
				intent, skill, ck, target := ClassifyToolIntent(tc.Name, rawJSON)
				pendingCalls = append(pendingCalls, struct {
					name      string
					arg       string
					intent    model.ToolIntent
					skillName string
					checkKind string
					targetKey string
					isBatched bool
				}{name: tc.Name, arg: argSum, intent: intent, skillName: skill, checkKind: ck, targetKey: target, isBatched: IsBatchedCommand(tc.Name, ExtractPrimaryArg(rawJSON))})
			}

		default:
			// 工具执行步（GENERIC 或其他非用户/非模型步骤）
			if currentInv == nil {
				return nil
			}
			toolStart := tsMs
			toolEnd := tsMs
			if m := geminiCreatedAtRe.FindStringSubmatch(e.Content); len(m) == 2 {
				if parsed := ParseTimeMs(m[1]); parsed > 0 {
					toolStart = parsed
				}
			}
			if m := geminiDoneAtRe.FindStringSubmatch(e.Content); len(m) == 2 {
				if parsed := ParseTimeMs(m[1]); parsed > 0 {
					toolEnd = parsed
				}
			}
			if toolEnd < toolStart {
				toolEnd = toolStart
			}

			name := e.Type
			arg := ""
			var intent model.ToolIntent
			var skillName, checkKind, targetKey string
			var isBatched bool
			if pendingIdx < len(pendingCalls) {
				pc := pendingCalls[pendingIdx]
				name = pc.name
				arg = pc.arg
				intent = pc.intent
				skillName = pc.skillName
				checkKind = pc.checkKind
				targetKey = pc.targetKey
				isBatched = pc.isBatched
				pendingIdx++
			}
			var errStr string
			if e.ExitCode != nil && *e.ExitCode != 0 {
				errStr = "exit_code!=0"
			}
			span := model.ToolSpan{
				Name:       name,
				Intent:     intent,
				SkillName:  skillName,
				CheckKind:  checkKind,
				TargetKey:  targetKey,
				IsBatched:  isBatched,
				ArgSummary: arg,
				StartMs:    toolStart,
				EndMs:      toolEnd,
				DurationMs: toolEnd - toolStart,
				Error:      errStr,
			}
			currentInv.Tools = append(currentInv.Tools, span)
			if toolEnd > pt.LastActiveAt.UnixMilli() {
				pt.LastActiveAt = time.UnixMilli(toolEnd)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	flushTurn()
	FillRepoIfMissing(pt)
	return pt, nil
}

func finalizeGeminiInvocation(inv *model.InvocationMetrics) {
	if len(inv.Tools) == 0 {
		// 纯文本最终回复在 transcript.jsonl 中缺少独立完成时间戳
		inv.LLMEndMs = inv.StartMs
		inv.EndMs = inv.StartMs
		return
	}
	firstToolStart := inv.Tools[0].StartMs
	lastToolEnd := inv.Tools[0].EndMs
	for _, t := range inv.Tools[1:] {
		if t.StartMs > 0 && t.StartMs < firstToolStart {
			firstToolStart = t.StartMs
		}
		if t.EndMs > lastToolEnd {
			lastToolEnd = t.EndMs
		}
	}
	if firstToolStart >= inv.StartMs {
		inv.LLMEndMs = firstToolStart
		inv.LLMDurationMs = firstToolStart - inv.StartMs
	}
	inv.EndMs = lastToolEnd
	inv.ToolWallMs = ComputeWallMs(inv.Tools)
}

func extractGeminiPrompt(content string) string {
	if m := geminiUserReqRe.FindStringSubmatch(content); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	return content
}

func joinGeminiArgsRaw(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	var b strings.Builder
	for _, v := range args {
		if s, ok := v.(string); ok {
			s = strings.TrimPrefix(s, "\"")
			s = strings.TrimSuffix(s, "\"")
			b.WriteString(s)
			b.WriteByte(' ')
		}
	}
	return b.String()
}

// marshalCleanGeminiArgs 清理引号后序列化为 JSON，供意图识别只取命令/路径等主字段。
func marshalCleanGeminiArgs(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	cleaned := make(map[string]any, len(args))
	for k, v := range args {
		if s, ok := v.(string); ok {
			cleaned[k] = strings.TrimSuffix(strings.TrimPrefix(s, "\""), "\"")
		} else {
			cleaned[k] = v
		}
	}
	b, err := json.Marshal(cleaned)
	if err != nil {
		return ""
	}
	return string(b)
}

// cleanGeminiArgMap 清理 Gemini transcript 中字符串值带额外引号的格式。
func cleanGeminiArgMap(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	cleaned := make(map[string]any, len(args))
	for k, v := range args {
		if s, ok := v.(string); ok {
			s = strings.TrimPrefix(s, "\"")
			s = strings.TrimSuffix(s, "\"")
			cleaned[k] = s
		} else {
			cleaned[k] = v
		}
	}
	return SummarizeMapArgs(cleaned)
}
