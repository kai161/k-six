package parser

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"

	"agent-trace/internal/model"
	"agent-trace/internal/recorder"
)

type codexLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type codexSessionMeta struct {
	ID  string `json:"id"`
	Cwd string `json:"cwd"`
}

type codexTurnContext struct {
	TurnID string `json:"turn_id"`
	Cwd    string `json:"cwd"`
	Model  string `json:"model"`
}

type codexEventMsg struct {
	Type   string `json:"type"`
	TurnID string `json:"turn_id"`
	Reason string `json:"reason"`
	Item   *struct {
		Type    string `json:"type"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"item"`
}

type codexResponseItem struct {
	Type      string          `json:"type"`
	Role      string          `json:"role"`
	CallID    string          `json:"call_id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Input     json.RawMessage `json:"input"`
	Output    json.RawMessage `json:"output"`
	Content   []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

type codexTokenUsageRecord struct {
	TurnID string `json:"turn_id"`
	Model  string `json:"model"`
	Usage  *struct {
		InputTokens           int64 `json:"input_tokens"`
		CachedInputTokens     int64 `json:"cached_input_tokens"`
		CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
		OutputTokens          int64 `json:"output_tokens"`
		ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
	} `json:"usage"`
}

// ParseCodexTranscript 解析 Codex CLI 的 sessions/YYYY/MM/DD/rollout-*.jsonl。
func ParseCodexTranscript(sessionID, path string) (*ParsedTranscript, error) {
	pt := &ParsedTranscript{
		Agent:     model.AgentCodex,
		SessionID: sessionID,
		Path:      path,
	}

	var currentTurn *model.TurnMetrics
	var currentInv *model.InvocationMetrics
	var phaseStartMs int64 // 当前 LLM 思考阶段开始时间（turn 开始或上一批工具结束）

	type openToolRef struct {
		invIdx  int
		toolIdx int
	}
	openTools := make(map[string]openToolRef)
	openToolCount := 0

	ensureTurn := func(tsMs int64) {
		if currentTurn == nil {
			currentTurn = &model.TurnMetrics{
				Index:   len(pt.Turns) + 1,
				StartMs: tsMs,
				EndMs:   tsMs,
			}
			phaseStartMs = tsMs
		}
	}

	flushTurn := func(reason string, endMs int64) {
		if currentTurn == nil {
			return
		}
		// 如果末尾还有一段未以工具收尾的 LLM 推理（最终回复阶段），补足一个 Invocation
		if endMs > 0 && phaseStartMs > 0 && endMs > phaseStartMs && openToolCount == 0 {
			if currentInv == nil || len(currentInv.Tools) > 0 {
				inv := model.InvocationMetrics{
					Index:         len(currentTurn.Invocations),
					Model:         pt.Model,
					StartMs:       phaseStartMs,
					LLMEndMs:      endMs,
					EndMs:         endMs,
					LLMDurationMs: endMs - phaseStartMs,
				}
				currentTurn.Invocations = append(currentTurn.Invocations, inv)
			}
		}
		if reason != "" {
			currentTurn.TerminationReason = reason
		}
		if endMs > currentTurn.EndMs {
			currentTurn.EndMs = endMs
		}
		FinalizeTurn(currentTurn)
		pt.Turns = append(pt.Turns, *currentTurn)
		currentTurn = nil
		currentInv = nil
		phaseStartMs = 0
		openTools = make(map[string]openToolRef)
		openToolCount = 0
	}

	err := ForEachJSONLine(path, func(line []byte) error {
		var entry codexLine
		if json.Unmarshal(line, &entry) != nil {
			return nil
		}
		tsMs := ParseTimeMs(entry.Timestamp)
		if tsMs > 0 {
			t := time.UnixMilli(tsMs)
			if pt.StartedAt.IsZero() || t.Before(pt.StartedAt) {
				pt.StartedAt = t
			}
			if t.After(pt.LastActiveAt) {
				pt.LastActiveAt = t
			}
		}

		switch entry.Type {
		case "session_meta":
			var meta codexSessionMeta
			if json.Unmarshal(entry.Payload, &meta) == nil {
				if meta.Cwd != "" && pt.Cwd == "" {
					pt.Cwd = meta.Cwd
				}
				if meta.ID != "" && pt.SessionID == "" {
					pt.SessionID = meta.ID
				}
			}

		case "turn_context":
			var tc codexTurnContext
			if json.Unmarshal(entry.Payload, &tc) == nil {
				if tc.Cwd != "" && pt.Cwd == "" {
					pt.Cwd = tc.Cwd
				}
				if tc.Model != "" {
					pt.Model = tc.Model
				}
			}

		case "event_msg":
			var ev codexEventMsg
			if json.Unmarshal(entry.Payload, &ev) != nil {
				return nil
			}
			switch ev.Type {
			case "task_started":
				if currentTurn != nil {
					flushTurn("", tsMs)
				}
				currentTurn = &model.TurnMetrics{
					Index:   len(pt.Turns) + 1,
					StartMs: tsMs,
					EndMs:   tsMs,
				}
				phaseStartMs = tsMs

			case "item_completed":
				if ev.Item != nil && ev.Item.Type == "UserMessage" && currentTurn != nil && currentTurn.PromptPreview == "" {
					for _, c := range ev.Item.Content {
						txt := strings.TrimSpace(c.Text)
						if txt != "" && !isCodexSystemPrompt(txt) {
							currentTurn.PromptPreview = recorder.TruncateText(txt, 120)
							break
						}
					}
				}

			case "task_complete", "turn_aborted":
				reason := ev.Type
				if ev.Reason != "" {
					reason = ev.Reason
				}
				flushTurn(reason, tsMs)
			}

		case "response_item":
			var item codexResponseItem
			if json.Unmarshal(entry.Payload, &item) != nil {
				return nil
			}
			switch item.Type {
			case "function_call", "custom_tool_call":
				ensureTurn(tsMs)
				// 若当前没有活跃的 invocation，或上一批工具已全部结束，开启新的模型调用批次
				if currentInv == nil || (openToolCount == 0 && len(currentInv.Tools) > 0) {
					startMs := phaseStartMs
					if startMs == 0 || startMs > tsMs {
						startMs = tsMs
					}
					inv := model.InvocationMetrics{
						Index:         len(currentTurn.Invocations),
						Model:         pt.Model,
						StartMs:       startMs,
						LLMEndMs:      tsMs,
						EndMs:         tsMs,
						LLMDurationMs: tsMs - startMs,
					}
					currentTurn.Invocations = append(currentTurn.Invocations, inv)
					currentInv = &currentTurn.Invocations[len(currentTurn.Invocations)-1]
				}
				rawArg := item.Arguments
				if len(rawArg) == 0 {
					rawArg = item.Input
				}
				fullArgStr := decodeRawJSONString(rawArg)
				pt.AddRepoHint(ExtractPrimaryArg(fullArgStr))
				intent, skill, ck, target := ClassifyToolIntent(item.Name, fullArgStr)
				span := model.ToolSpan{
					ToolID:     item.CallID,
					Name:       item.Name,
					Intent:     intent,
					SkillName:  skill,
					CheckKind:  ck,
					TargetKey:  target,
					IsBatched:  IsBatchedCommand(item.Name, fullArgStr),
					ArgSummary: summarizeCodexArg(rawArg),
					StartMs:    tsMs,
					EndMs:      tsMs,
				}
				currentInv.Tools = append(currentInv.Tools, span)
				if item.CallID != "" {
					openTools[item.CallID] = openToolRef{
						invIdx:  len(currentTurn.Invocations) - 1,
						toolIdx: len(currentInv.Tools) - 1,
					}
					openToolCount++
				}

			case "function_call_output", "custom_tool_call_output":
				if currentTurn == nil || item.CallID == "" {
					return nil
				}
				if ref, ok := openTools[item.CallID]; ok && ref.invIdx < len(currentTurn.Invocations) {
					inv := &currentTurn.Invocations[ref.invIdx]
					if ref.toolIdx < len(inv.Tools) && tsMs >= inv.Tools[ref.toolIdx].StartMs {
						inv.Tools[ref.toolIdx].EndMs = tsMs
						inv.Tools[ref.toolIdx].DurationMs = tsMs - inv.Tools[ref.toolIdx].StartMs
						if repMs := extractCodexWallTimeMs(item.Output); repMs > 0 {
							inv.Tools[ref.toolIdx].ReportedExecMs = repMs
						}
						if hasCodexToolError(item.Output) {
							inv.Tools[ref.toolIdx].Error = "tool_error"
						}
						if tsMs > inv.EndMs {
							inv.EndMs = tsMs
						}
						inv.ToolWallMs = ComputeWallMs(inv.Tools)
					}
					delete(openTools, item.CallID)
					if openToolCount > 0 {
						openToolCount--
					}
					if openToolCount == 0 {
						phaseStartMs = tsMs
					}
				}

			case "message":
				if item.Role == "user" && currentTurn != nil && currentTurn.PromptPreview == "" {
					for _, c := range item.Content {
						txt := strings.TrimSpace(c.Text)
						if txt != "" && !isCodexSystemPrompt(txt) {
							currentTurn.PromptPreview = recorder.TruncateText(txt, 120)
							break
						}
					}
				}
			}

		case "token_usage_record":
			var rec codexTokenUsageRecord
			if json.Unmarshal(entry.Payload, &rec) != nil || rec.Usage == nil {
				return nil
			}
			if rec.Model != "" && pt.Model == "" {
				pt.Model = rec.Model
			}
			ensureTurn(tsMs)
			// 挂载到最近一次 invocation，若尚未创建则创建一个纯文本 invocation
			if len(currentTurn.Invocations) == 0 || (openToolCount == 0 && len(currentTurn.Invocations[len(currentTurn.Invocations)-1].Tools) > 0 && currentTurn.Invocations[len(currentTurn.Invocations)-1].OutputTokens > 0) {
				startMs := phaseStartMs
				if startMs == 0 || startMs > tsMs {
					startMs = tsMs
				}
				inv := model.InvocationMetrics{
					Index:         len(currentTurn.Invocations),
					Model:         rec.Model,
					StartMs:       startMs,
					LLMEndMs:      tsMs,
					EndMs:         tsMs,
					LLMDurationMs: tsMs - startMs,
				}
				currentTurn.Invocations = append(currentTurn.Invocations, inv)
				currentInv = &currentTurn.Invocations[len(currentTurn.Invocations)-1]
			}
			inv := &currentTurn.Invocations[len(currentTurn.Invocations)-1]
			if inv.Model == "" {
				inv.Model = rec.Model
			}
			// Codex input_tokens 包含 cached_input_tokens，拆分为非缓存 input 与 cache_read 以统一口径
			nonCached := rec.Usage.InputTokens - rec.Usage.CachedInputTokens
			if nonCached < 0 {
				nonCached = 0
			}
			inv.InputTokens += nonCached
			inv.CacheReadTokens += rec.Usage.CachedInputTokens
			inv.CacheWriteTokens += rec.Usage.CacheWriteInputTokens
			inv.OutputTokens += rec.Usage.OutputTokens
			inv.ReasoningTokens += rec.Usage.ReasoningOutputTokens
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if currentTurn != nil {
		flushTurn("", pt.LastActiveAt.UnixMilli())
	}
	FillRepoIfMissing(pt)
	return pt, nil
}

func decodeRawJSONString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

func summarizeCodexArg(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	// Codex function_call.arguments 通常是序列化后的 JSON 字符串
	var s string
	if json.Unmarshal(raw, &s) == nil {
		trimmed := strings.TrimSpace(s)
		if strings.HasPrefix(trimmed, "{") {
			return recorder.SummarizeArgs(json.RawMessage(trimmed))
		}
		return recorder.TruncateText(trimmed, 100)
	}
	return recorder.SummarizeArgs(raw)
}

var codexWallTimeRe = regexp.MustCompile(`Wall time\s+(\d+(?:\.\d+)?)\s+seconds`)

// extractCodexWallTimeMs 从 Codex 工具输出中提取自报的真实执行耗时（毫秒），用于扣减审批等待。
func extractCodexWallTimeMs(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	m := codexWallTimeRe.FindSubmatch(raw)
	if len(m) != 2 {
		return 0
	}
	sec, err := strconv.ParseFloat(string(m[1]), 64)
	if err != nil || sec < 0 {
		return 0
	}
	return int64(sec * 1000)
}

func isCodexSystemPrompt(txt string) bool {
	return strings.HasPrefix(txt, "<") ||
		strings.HasPrefix(txt, "# AGENTS.md instructions") ||
		strings.HasPrefix(txt, "AGENTS.md instructions")
}

func hasCodexToolError(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	text := string(raw)
	return strings.Contains(text, "Exit code: 1") ||
		strings.Contains(text, "Exit code: 2") ||
		strings.Contains(text, "Process exited with code 1") ||
		strings.Contains(text, "\"is_error\":true")
}
