package parser

import (
	"encoding/json"
	"strings"
	"time"

	"agent-trace/internal/model"
	"agent-trace/internal/recorder"
)

type claudeEntry struct {
	Type        string `json:"type"`
	Subtype     string `json:"subtype"`
	Timestamp   string `json:"timestamp"`
	SessionID   string `json:"sessionId"`
	Cwd         string `json:"cwd"`
	IsSidechain bool   `json:"isSidechain"`
	TurnOrigin  string `json:"turnOrigin"`
	ID          string `json:"id"`
	RequestRef  string `json:"requestRef"`
	RequestID   string `json:"requestId"`
	QuerySource string `json:"querySource"`
	Message     *struct {
		ID      string          `json:"id"`
		Model   string          `json:"model"`
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
		Usage   *struct {
			InputTokens              int64 `json:"input_tokens"`
			CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
			OutputTokens             int64 `json:"output_tokens"`
			OutputTokensDetails      *struct {
				ThinkingTokens int64 `json:"thinking_tokens"`
			} `json:"output_tokens_details"`
		} `json:"usage"`
	} `json:"message"`
}

type claudeContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
}

// ParseClaudeTranscript 解析 Claude Code 的 projects/*/<sessionId>.jsonl。
// 利用 api-request 与 assistant(requestRef) 精确配对毫秒级 LLM 耗时，
// 利用 tool_use 与 tool_result(tool_use_id) 精确配对毫秒级工具耗时。
func ParseClaudeTranscript(sessionID, path string) (*ParsedTranscript, error) {
	pt := &ParsedTranscript{
		Agent:     model.AgentClaude,
		SessionID: sessionID,
		Path:      path,
	}

	reqStartMs := make(map[string]int64)
	type pendingToolRef struct {
		turnIdx int
		invIdx  int
		toolIdx int
	}
	openTools := make(map[string]pendingToolRef)

	var currentTurn *model.TurnMetrics
	invByReqKey := make(map[string]int) // requestRef/messageID -> currentTurn.Invocations 下标

	flushTurn := func() {
		if currentTurn == nil {
			return
		}
		FinalizeTurn(currentTurn)
		pt.Turns = append(pt.Turns, *currentTurn)
		currentTurn = nil
		invByReqKey = make(map[string]int)
	}

	err := ForEachJSONLine(path, func(line []byte) error {
		var e claudeEntry
		if json.Unmarshal(line, &e) != nil {
			return nil
		}
		if e.IsSidechain {
			return nil
		}
		if e.Cwd != "" && pt.Cwd == "" {
			pt.Cwd = e.Cwd
		}
		tsMs := ParseTimeMs(e.Timestamp)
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
		case "api-request":
			if e.ID != "" && tsMs > 0 {
				reqStartMs[e.ID] = tsMs
			}

		case "user":
			if e.Message == nil {
				return nil
			}
			blocks, plainText := parseClaudeContent(e.Message.Content)
			hasToolResult := false
			for _, blk := range blocks {
				if blk.Type == "tool_result" && blk.ToolUseID != "" {
					hasToolResult = true
					if ref, ok := openTools[blk.ToolUseID]; ok {
						if currentTurn != nil && ref.turnIdx == currentTurn.Index && ref.invIdx < len(currentTurn.Invocations) {
							inv := &currentTurn.Invocations[ref.invIdx]
							if ref.toolIdx < len(inv.Tools) && tsMs >= inv.Tools[ref.toolIdx].StartMs {
								inv.Tools[ref.toolIdx].EndMs = tsMs
								inv.Tools[ref.toolIdx].DurationMs = tsMs - inv.Tools[ref.toolIdx].StartMs
								if blk.IsError {
									inv.Tools[ref.toolIdx].Error = "tool_error"
								}
								if tsMs > inv.EndMs {
									inv.EndMs = tsMs
								}
								inv.ToolWallMs = ComputeWallMs(inv.Tools)
							}
						}
						delete(openTools, blk.ToolUseID)
					}
				}
			}
			if hasToolResult {
				return nil
			}
			// 人类发起的新 Turn
			prompt := plainText
			if prompt == "" {
				for _, blk := range blocks {
					if blk.Type == "text" && strings.TrimSpace(blk.Text) != "" {
						prompt = blk.Text
						break
					}
				}
			}
			if strings.TrimSpace(prompt) == "" && e.TurnOrigin != "human" {
				return nil
			}
			flushTurn()
			currentTurn = &model.TurnMetrics{
				Index:         len(pt.Turns) + 1,
				PromptPreview: recorder.TruncateText(prompt, 120),
				StartMs:       tsMs,
				EndMs:         tsMs,
			}

		case "assistant":
			if e.Message == nil {
				return nil
			}
			if currentTurn == nil {
				currentTurn = &model.TurnMetrics{
					Index:   len(pt.Turns) + 1,
					StartMs: tsMs,
					EndMs:   tsMs,
				}
			}
			if e.Message.Model != "" && pt.Model == "" {
				pt.Model = e.Message.Model
			}
			reqKey := e.RequestRef
			if reqKey == "" {
				reqKey = e.Message.ID
			}
			if reqKey == "" {
				reqKey = e.RequestID
			}
			if reqKey == "" {
				reqKey = e.Timestamp
			}

			invIdx, exists := invByReqKey[reqKey]
			if !exists {
				startMs := reqStartMs[e.RequestRef]
				if startMs == 0 {
					// 回退：使用上一轮工具结束时间或本轮开始时间
					if n := len(currentTurn.Invocations); n > 0 && currentTurn.Invocations[n-1].EndMs > 0 {
						startMs = currentTurn.Invocations[n-1].EndMs
					} else {
						startMs = currentTurn.StartMs
					}
				}
				if startMs == 0 || startMs > tsMs {
					startMs = tsMs
				}
				inv := model.InvocationMetrics{
					Index:         len(currentTurn.Invocations),
					Model:         e.Message.Model,
					StartMs:       startMs,
					LLMEndMs:      tsMs,
					EndMs:         tsMs,
					LLMDurationMs: tsMs - startMs,
				}
				currentTurn.Invocations = append(currentTurn.Invocations, inv)
				invIdx = len(currentTurn.Invocations) - 1
				invByReqKey[reqKey] = invIdx
			}

			inv := &currentTurn.Invocations[invIdx]
			if tsMs > inv.LLMEndMs {
				inv.LLMEndMs = tsMs
				if inv.StartMs > 0 && tsMs >= inv.StartMs {
					inv.LLMDurationMs = tsMs - inv.StartMs
				}
			}
			if tsMs > inv.EndMs {
				inv.EndMs = tsMs
			}
			if e.Message.Usage != nil {
				u := e.Message.Usage
				// 同一个 message 可能拆成多条 assistant 记录，取最大值/最终值避免累加重复
				if u.InputTokens > inv.InputTokens {
					inv.InputTokens = u.InputTokens
				}
				if u.CacheReadInputTokens > inv.CacheReadTokens {
					inv.CacheReadTokens = u.CacheReadInputTokens
				}
				if u.CacheCreationInputTokens > inv.CacheWriteTokens {
					inv.CacheWriteTokens = u.CacheCreationInputTokens
				}
				if u.OutputTokens > inv.OutputTokens {
					inv.OutputTokens = u.OutputTokens
				}
				if u.OutputTokensDetails != nil && u.OutputTokensDetails.ThinkingTokens > inv.ReasoningTokens {
					inv.ReasoningTokens = u.OutputTokensDetails.ThinkingTokens
				}
			}

			blocks, _ := parseClaudeContent(e.Message.Content)
			for _, blk := range blocks {
				if blk.Type == "tool_use" && blk.ID != "" {
					rawStr := string(blk.Input)
					pt.AddRepoHint(ExtractPrimaryArg(rawStr))
					intent, skill, ck, target := ClassifyToolIntent(blk.Name, rawStr)
					span := model.ToolSpan{
						ToolID:     blk.ID,
						Name:       blk.Name,
						Intent:     intent,
						SkillName:  skill,
						CheckKind:  ck,
						TargetKey:  target,
						IsBatched:  IsBatchedCommand(blk.Name, ExtractPrimaryArg(rawStr)),
						ArgSummary: recorder.SummarizeArgs(blk.Input),
						StartMs:    tsMs,
						EndMs:      tsMs,
					}
					inv.Tools = append(inv.Tools, span)
					openTools[blk.ID] = pendingToolRef{
						turnIdx: currentTurn.Index,
						invIdx:  invIdx,
						toolIdx: len(inv.Tools) - 1,
					}
				}
			}

		case "system":
			if currentTurn != nil && tsMs > currentTurn.EndMs && (e.Subtype == "stop_hook_summary" || e.Subtype == "turn_duration") {
				currentTurn.EndMs = tsMs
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

func parseClaudeContent(raw json.RawMessage) ([]claudeContentBlock, string) {
	if len(raw) == 0 {
		return nil, ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return nil, s
	}
	var blocks []claudeContentBlock
	if json.Unmarshal(raw, &blocks) == nil {
		return blocks, ""
	}
	return nil, ""
}
