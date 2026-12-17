package analyzer

import (
	"os"
	"sort"
	"time"

	"agent-trace/internal/model"
	"agent-trace/internal/parser"
	"agent-trace/internal/recorder"
	"agent-trace/internal/store"
)

// AnalyzeSession 根据会话的 Hook 文件与原生 Transcript 文件生成完整耗时分析报告。
// Gemini 优先以 Hook 毫秒级事件为主线并由 Transcript 补全 Token；
// Claude / Codex 在 Transcript 存在时利用其毫秒级 API/Tool 日志，并叠加 Hook 的审批等待（PermissionRequest）与元数据。
func AnalyzeSession(src store.SessionSource) (*model.SessionReport, error) {
	var hookEvents []model.TraceEvent
	if src.HookPath != "" {
		if evs, err := store.ReadEvents(src.HookPath); err == nil && len(evs) > 0 {
			hookEvents = evs
			// 若发现阶段未匹配到 transcript，尝试从 hook 事件里补全路径
			if src.TranscriptPath == "" {
				for _, ev := range hookEvents {
					if ev.TranscriptPath != "" {
						if _, statErr := os.Stat(ev.TranscriptPath); statErr == nil {
							src.TranscriptPath = ev.TranscriptPath
							break
						}
					}
				}
			}
		}
	}

	var pt *parser.ParsedTranscript
	if src.TranscriptPath != "" {
		if parsed, err := parser.ParseByAgent(src.Agent, src.SessionID, src.TranscriptPath); err == nil {
			pt = parsed
		}
	}

	var report *model.SessionReport
	switch {
	case len(hookEvents) > 0 && pt != nil:
		if src.Agent == model.AgentGemini {
			report = buildFromHooks(src, hookEvents)
			enrichReportFromTranscript(report, pt)
			report.DataSource = "hook+transcript"
		} else {
			report = buildFromTranscript(src, pt)
			overlayHookSignals(report, hookEvents)
			report.DataSource = "hook+transcript"
		}
	case len(hookEvents) > 0:
		report = buildFromHooks(src, hookEvents)
		report.DataSource = "hook-only"
	case pt != nil:
		report = buildFromTranscript(src, pt)
		report.DataSource = "transcript-only"
	default:
		report = &model.SessionReport{
			SessionID:    src.SessionID,
			Agent:        src.Agent,
			DataSource:   "empty",
			Repo:         "(no-workspace)",
			StartedAt:    src.ModTime,
			LastActiveAt: src.ModTime,
		}
	}

	finalizeReport(report)
	return report, nil
}

// buildFromTranscript 直接从原生 Transcript 构造会话报告。
func buildFromTranscript(src store.SessionSource, pt *parser.ParsedTranscript) *model.SessionReport {
	started := pt.StartedAt
	lastActive := pt.LastActiveAt
	if started.IsZero() {
		started = src.ModTime
	}
	if lastActive.IsZero() {
		lastActive = src.ModTime
	}
	return &model.SessionReport{
		SessionID:      src.SessionID,
		Agent:          src.Agent,
		Repo:           pt.Repo,
		Cwd:            pt.Cwd,
		TranscriptPath: src.TranscriptPath,
		HookFilePath:   src.HookPath,
		Model:          pt.Model,
		StartedAt:      started,
		LastActiveAt:   lastActive,
		Turns:          pt.Turns,
	}
}

// buildFromHooks 从毫秒级 Hook 事件流重建 Turn -> Invocation -> ToolSpan 时间线。
func buildFromHooks(src store.SessionSource, events []model.TraceEvent) *model.SessionReport {
	sort.SliceStable(events, func(i, j int) bool {
		return events[i].TimestampMs < events[j].TimestampMs
	})

	report := &model.SessionReport{
		SessionID:      src.SessionID,
		Agent:          src.Agent,
		TranscriptPath: src.TranscriptPath,
		HookFilePath:   src.HookPath,
		StartedAt:      time.UnixMilli(events[0].TimestampMs),
		LastActiveAt:   time.UnixMilli(events[len(events)-1].TimestampMs),
	}

	hookHints := make(map[string]int)
	for i := range events {
		// 历史 Hook 事件可能在脱敏上线前写入，读取时统一再打码一次
		events[i].ArgSummary = recorder.Redact(events[i].ArgSummary)
		events[i].PromptPreview = recorder.Redact(events[i].PromptPreview)
		ev := events[i]
		for _, p := range parser.FindRepoPaths(ev.ArgSummary) {
			hookHints[p]++
		}
		if report.Cwd == "" && ev.Cwd != "" {
			report.Cwd = ev.Cwd
		}
		if store.IsNoisyRepo(report.Repo, report.Cwd) && ev.Repo != "" && !store.IsNoisyRepo(ev.Repo, ev.Cwd) {
			report.Repo = ev.Repo
		}
		if report.Model == "" && ev.Model != "" && ev.Model != "auto" {
			report.Model = ev.Model
		}
	}
	if report.Repo == "" {
		report.Repo = store.ResolveRepo(report.Cwd)
	}
	report.Repo = parser.RefineRepo(report.Repo, report.Cwd, hookHints)

	var curTurn *model.TurnMetrics
	var curInv *model.InvocationMetrics
	type openTool struct {
		invIdx     int
		toolIdx    int
		permReqMs  int64
		hasPermReq bool
	}
	openByID := make(map[string]*openTool)
	pendingPermMs := int64(0)
	pendingPermTool := ""
	openCount := 0
	var lastPhaseMs int64

	startTurn := func(tsMs int64, prompt string) {
		if curTurn != nil {
			parser.FinalizeTurn(curTurn)
			report.Turns = append(report.Turns, *curTurn)
		}
		curTurn = &model.TurnMetrics{
			Index:         len(report.Turns) + 1,
			PromptPreview: prompt,
			StartMs:       tsMs,
			EndMs:         tsMs,
		}
		curInv = nil
		openByID = make(map[string]*openTool)
		openCount = 0
		pendingPermMs = 0
		pendingPermTool = ""
		lastPhaseMs = tsMs
	}

	startInvocation := func(tsMs int64, modelName string) {
		if curTurn == nil {
			startTurn(tsMs, "")
		}
		inv := model.InvocationMetrics{
			Index:    len(curTurn.Invocations),
			Model:    modelName,
			StartMs:  tsMs,
			LLMEndMs: tsMs,
			EndMs:    tsMs,
		}
		curTurn.Invocations = append(curTurn.Invocations, inv)
		curInv = &curTurn.Invocations[len(curTurn.Invocations)-1]
	}

	for _, ev := range events {
		switch ev.Event {
		case "TurnStart":
			startTurn(ev.TimestampMs, ev.PromptPreview)
			startInvocation(ev.TimestampMs, ev.Model)

		case "PreInvocation":
			isFirst := ev.InvocationNum != nil && *ev.InvocationNum == 0
			if isFirst || curTurn == nil {
				startTurn(ev.TimestampMs, ev.PromptPreview)
			} else if curTurn.PromptPreview == "" && ev.PromptPreview != "" {
				curTurn.PromptPreview = ev.PromptPreview
			}
			startInvocation(ev.TimestampMs, ev.Model)

		case "PermissionRequest":
			if curTurn == nil {
				startTurn(ev.TimestampMs, "")
			}
			// 若对应工具已 PreToolUse，挂到已有工具；否则暂存等待紧随的 PreToolUse
			if ev.ToolID != "" {
				if ot, ok := openByID[ev.ToolID]; ok {
					ot.permReqMs = ev.TimestampMs
					ot.hasPermReq = true
					continue
				}
			}
			pendingPermMs = ev.TimestampMs
			pendingPermTool = ev.ToolName

		case "PreToolUse":
			if curTurn == nil {
				startTurn(ev.TimestampMs, ev.PromptPreview)
			}
			// 若没有活跃 invocation（Claude/Codex 多轮工具批次），补建新 invocation
			if curInv == nil || (openCount == 0 && len(curInv.Tools) > 0) {
				startMs := lastPhaseMs
				if startMs == 0 || startMs > ev.TimestampMs {
					startMs = ev.TimestampMs
				}
				startInvocation(startMs, ev.Model)
			}
			// 首个工具开始即代表本次 LLM 推理结束
			if len(curInv.Tools) == 0 && ev.TimestampMs >= curInv.StartMs {
				curInv.LLMEndMs = ev.TimestampMs
				curInv.LLMDurationMs = ev.TimestampMs - curInv.StartMs
			}
			span := model.ToolSpan{
				ToolID:     ev.ToolID,
				Name:       ev.ToolName,
				ArgSummary: ev.ArgSummary,
				StartMs:    ev.TimestampMs,
				EndMs:      ev.TimestampMs,
			}
			// 如果 PermissionRequest 在 PreToolUse 之前触发，中间差值即为纯审批等待时间
			if pendingPermMs > 0 && ev.TimestampMs >= pendingPermMs && (pendingPermTool == "" || pendingPermTool == ev.ToolName) {
				span.HadApproval = true
				span.ApprovalMs = ev.TimestampMs - pendingPermMs
				span.StartMs = pendingPermMs
				pendingPermMs = 0
				pendingPermTool = ""
			}
			curInv.Tools = append(curInv.Tools, span)
			toolIdx := len(curInv.Tools) - 1
			key := ev.ToolID
			if key == "" {
				key = ev.ToolName
			}
			openByID[key] = &openTool{
				invIdx:  len(curTurn.Invocations) - 1,
				toolIdx: toolIdx,
			}
			openCount++

		case "PostToolUse":
			if curTurn == nil {
				continue
			}
			key := ev.ToolID
			if key == "" {
				key = ev.ToolName
			}
			if ot, ok := openByID[key]; ok && ot.invIdx < len(curTurn.Invocations) {
				inv := &curTurn.Invocations[ot.invIdx]
				if ot.toolIdx < len(inv.Tools) {
					t := &inv.Tools[ot.toolIdx]
					if ev.TimestampMs >= t.StartMs {
						t.EndMs = ev.TimestampMs
						t.DurationMs = ev.TimestampMs - t.StartMs
					}
					if ot.hasPermReq && ev.TimestampMs >= ot.permReqMs {
						t.HadApproval = true
						// PermissionRequest 发生在 PreToolUse 之后时，等待+执行均在 [permReqMs, postMs]
						t.ApprovalMs = ev.TimestampMs - ot.permReqMs
					}
					if ev.Error != "" {
						t.Error = ev.Error
					}
					if ev.TimestampMs > inv.EndMs {
						inv.EndMs = ev.TimestampMs
					}
					inv.ToolWallMs = parser.ComputeWallMs(inv.Tools)
				}
				delete(openByID, key)
				if openCount > 0 {
					openCount--
				}
				if openCount == 0 {
					lastPhaseMs = ev.TimestampMs
				}
			}

		case "PostInvocation":
			if curInv != nil {
				if len(curInv.Tools) == 0 && ev.TimestampMs >= curInv.StartMs {
					curInv.LLMEndMs = ev.TimestampMs
					curInv.LLMDurationMs = ev.TimestampMs - curInv.StartMs
				}
				if ev.TimestampMs > curInv.EndMs {
					curInv.EndMs = ev.TimestampMs
				}
				lastPhaseMs = ev.TimestampMs
			}

		case "Stop":
			if curTurn == nil {
				continue
			}
			// 闭合末尾纯文本回复阶段的 LLM 耗时
			if curInv != nil && len(curInv.Tools) == 0 && ev.TimestampMs >= curInv.StartMs {
				if curInv.LLMDurationMs == 0 {
					curInv.LLMEndMs = ev.TimestampMs
					curInv.LLMDurationMs = ev.TimestampMs - curInv.StartMs
				}
				if ev.TimestampMs > curInv.EndMs {
					curInv.EndMs = ev.TimestampMs
				}
			} else if curInv != nil && len(curInv.Tools) > 0 && openCount == 0 && lastPhaseMs > 0 && ev.TimestampMs > lastPhaseMs {
				// Claude/Codex 在最后一批工具完成后还有一段最终文本生成
				startInvocation(lastPhaseMs, report.Model)
				curInv.LLMEndMs = ev.TimestampMs
				curInv.EndMs = ev.TimestampMs
				curInv.LLMDurationMs = ev.TimestampMs - lastPhaseMs
			}
			curTurn.EndMs = ev.TimestampMs
			curTurn.TerminationReason = ev.TerminationReason
			parser.FinalizeTurn(curTurn)
			report.Turns = append(report.Turns, *curTurn)
			curTurn = nil
			curInv = nil
			openByID = make(map[string]*openTool)
			openCount = 0
		}
	}

	if curTurn != nil {
		curTurn.Unfinished = true
		parser.FinalizeTurn(curTurn)
		report.Turns = append(report.Turns, *curTurn)
	}
	return report
}

// enrichReportFromTranscript 用 Transcript 中的模型名、Token、缓存指标补全 Hook 主线报告（主要用于 Gemini）。
func enrichReportFromTranscript(report *model.SessionReport, pt *parser.ParsedTranscript) {
	if report.Model == "" && pt.Model != "" {
		report.Model = pt.Model
	}
	if store.IsNoisyRepo(report.Repo, report.Cwd) && pt.Repo != "" && !store.IsNoisyRepo(pt.Repo, pt.Cwd) {
		report.Repo = pt.Repo
		if report.Cwd == "" {
			report.Cwd = pt.Cwd
		}
	}
	for ti := 0; ti < len(report.Turns) && ti < len(pt.Turns); ti++ {
		dstT := &report.Turns[ti]
		srcT := pt.Turns[ti]
		if dstT.PromptPreview == "" {
			dstT.PromptPreview = srcT.PromptPreview
		}
		for ii := 0; ii < len(dstT.Invocations) && ii < len(srcT.Invocations); ii++ {
			dstI := &dstT.Invocations[ii]
			srcI := srcT.Invocations[ii]
			if dstI.Model == "" || dstI.Model == "auto" {
				dstI.Model = srcI.Model
			}
			dstI.InputTokens = srcI.InputTokens
			dstI.CacheReadTokens = srcI.CacheReadTokens
			dstI.CacheWriteTokens = srcI.CacheWriteTokens
			dstI.OutputTokens = srcI.OutputTokens
			dstI.ReasoningTokens = srcI.ReasoningTokens
			// 回填 Transcript 从完整参数识别出的业务意图与 Skill 名称
			for ki := 0; ki < len(dstI.Tools) && ki < len(srcI.Tools); ki++ {
				if srcI.Tools[ki].Intent != "" {
					dstI.Tools[ki].Intent = srcI.Tools[ki].Intent
				}
				if dstI.Tools[ki].SkillName == "" {
					dstI.Tools[ki].SkillName = srcI.Tools[ki].SkillName
				}
				if dstI.Tools[ki].CheckKind == "" {
					dstI.Tools[ki].CheckKind = srcI.Tools[ki].CheckKind
				}
				if dstI.Tools[ki].TargetKey == "" {
					dstI.Tools[ki].TargetKey = srcI.Tools[ki].TargetKey
				}
			}
		}
		parser.FinalizeTurn(dstT)
	}
}

// overlayHookSignals 将 Hook 捕获的 PermissionRequest 审批事件与精确 Repo 叠加到 Claude/Codex 的 Transcript 报告上。
func overlayHookSignals(report *model.SessionReport, events []model.TraceEvent) {
	var permEvents []model.TraceEvent
	for _, ev := range events {
		if store.IsNoisyRepo(report.Repo, report.Cwd) && ev.Repo != "" && !store.IsNoisyRepo(ev.Repo, ev.Cwd) {
			report.Repo = ev.Repo
			if report.Cwd == "" {
				report.Cwd = ev.Cwd
			}
		}
		if ev.Event == "PermissionRequest" {
			permEvents = append(permEvents, ev)
		}
	}
	if len(permEvents) == 0 {
		return
	}

	for ti := range report.Turns {
		turn := &report.Turns[ti]
		touched := false
		for ii := range turn.Invocations {
			inv := &turn.Invocations[ii]
			for ki := range inv.Tools {
				tool := &inv.Tools[ki]
				for _, pe := range permEvents {
					// 按 toolId 精确匹配或按时间窗匹配
					matched := (pe.ToolID != "" && pe.ToolID == tool.ToolID) ||
						(pe.TimestampMs >= tool.StartMs-2000 && pe.TimestampMs <= tool.EndMs && (pe.ToolName == "" || pe.ToolName == tool.Name))
					if matched {
						tool.HadApproval = true
						// 若工具输出自报了真实执行时间（如 Codex Wall time），精准扣除后才是纯审批等待
						if tool.ReportedExecMs > 0 && tool.DurationMs > tool.ReportedExecMs {
							tool.ApprovalMs = tool.DurationMs - tool.ReportedExecMs
						} else if tool.EndMs > pe.TimestampMs {
							appr := tool.EndMs - pe.TimestampMs
							if tool.DurationMs > 0 && appr > tool.DurationMs {
								appr = tool.DurationMs
							}
							tool.ApprovalMs = appr
						}
						touched = true
						break
					}
				}
			}
		}
		if touched {
			parser.FinalizeTurn(turn)
		}
	}
}

// finalizeReport 汇总整个会话的总耗时、Token、缓存命中率、来源分类、首条提问、工具排行与自动慢因诊断。
func finalizeReport(report *model.SessionReport) {
	toolMap := make(map[string]*model.ToolAggregate)
	var totalMs, llmMs, toolWallMs, waitMs, approvalMs, overheadMs int64
	var inTok, cacheReadTok, cacheWriteTok, outTok int64

	for _, t := range report.Turns {
		if report.FirstPrompt == "" && t.PromptPreview != "" {
			report.FirstPrompt = t.PromptPreview
		}
		totalMs += t.TotalDurationMs
		llmMs += t.LLMDurationMs
		toolWallMs += t.ToolWallMs
		waitMs += t.WaitMs
		approvalMs += t.ApprovalMs
		overheadMs += t.OverheadMs
		inTok += t.TotalInputTokens
		cacheReadTok += t.TotalCacheReadTokens
		cacheWriteTok += t.TotalCacheWriteTokens
		outTok += t.TotalOutputTokens

		for _, inv := range t.Invocations {
			if report.Model == "" && inv.Model != "" && inv.Model != "auto" {
				report.Model = inv.Model
			}
			for _, span := range inv.Tools {
				cat := span.Category
				if cat == "" {
					cat = parser.ClassifyToolCategory(span.Name)
				}
				agg, ok := toolMap[span.Name]
				if !ok {
					agg = &model.ToolAggregate{
						Name:     span.Name,
						Category: cat,
						Agents:   string(report.Agent),
					}
					toolMap[span.Name] = agg
				}
				agg.Count++
				agg.TotalMs += span.DurationMs
				if span.Error != "" {
					agg.ErrorCount++
				}
				if span.DurationMs >= agg.MaxMs {
					agg.MaxMs = span.DurationMs
					agg.SlowestArg = span.ArgSummary
				}
			}
		}
	}

	report.TotalDurationMs = totalMs
	report.LLMDurationMs = llmMs
	report.ToolWallMs = toolWallMs
	report.WaitMs = waitMs
	report.ApprovalMs = approvalMs
	report.OverheadMs = overheadMs
	report.TotalInputTokens = inTok
	report.TotalCacheReadTokens = cacheReadTok
	report.TotalCacheWriteTokens = cacheWriteTok
	report.TotalOutputTokens = outTok
	report.CacheHitRate = calcCacheHitRate(inTok, cacheReadTok, cacheWriteTok)
	report.Kind = ClassifySessionKind(report)

	stats := make([]model.ToolAggregate, 0, len(toolMap))
	for _, agg := range toolMap {
		if agg.Count > 0 {
			agg.AvgMs = agg.TotalMs / int64(agg.Count)
		}
		stats = append(stats, *agg)
	}
	sort.Slice(stats, func(i, j int) bool {
		return stats[i].TotalMs > stats[j].TotalMs
	})
	report.ToolStats = stats
	ComputeSessionEfficiency(report)
	report.Insights = GenerateSessionInsights(report)
}

func calcCacheHitRate(inputTok, cacheReadTok, cacheWriteTok int64) float64 {
	denom := inputTok + cacheReadTok + cacheWriteTok
	if denom <= 0 {
		return 0
	}
	return float64(cacheReadTok) * 100.0 / float64(denom)
}
