package analyzer

import (
	"fmt"
	"sort"
	"strings"

	"agent-trace/internal/model"
)

// ClassifySessionKind 根据模型、首条 Prompt 与目录特征识别会话来源（人工交互 vs 自动任务）。
func ClassifySessionKind(r *model.SessionReport) model.SessionKind {
	modelLower := strings.ToLower(r.Model)
	prompt := r.FirstPrompt
	promptLower := strings.ToLower(prompt)
	cwdLower := strings.ToLower(r.Cwd)

	if strings.Contains(modelLower, "auto-review") ||
		strings.Contains(promptLower, "the following is the codex agent") {
		return model.KindAutoReview
	}

	if strings.Contains(prompt, "[WORKBENCH_EXECUTION") ||
		strings.Contains(prompt, "工作台执行轮次") ||
		strings.Contains(cwdLower, "requirement-workbench") && strings.Contains(strings.ToLower(r.Repo), "req-") {
		return model.KindWorkbench
	}

	if strings.HasPrefix(prompt, "Look around: find what is waiting") ||
		strings.HasPrefix(prompt, "[Orca:") ||
		(strings.EqualFold(r.Repo, "review") && len(r.Turns) <= 2) {
		return model.KindCron
	}

	return model.KindInteractive
}

// GenerateSessionInsights 对单次会话进行自动慢因诊断，产出可行动的量化洞察。
func GenerateSessionInsights(r *model.SessionReport) []model.Insight {
	if r == nil || r.TotalDurationMs <= 0 || len(r.Turns) == 0 {
		return nil
	}

	var insights []model.Insight

	// 1. 首轮冷启动 / 规则与知识库加载成本
	if len(r.Turns) > 0 {
		t1 := r.Turns[0]
		var coldMs int64
		var coldReads int
		for i, inv := range t1.Invocations {
			if i > 2 {
				break
			}
			isKBStep := false
			for _, span := range inv.Tools {
				if isContextBootstrapArg(span.Name, span.ArgSummary) {
					isKBStep = true
					coldReads++
				}
			}
			if isKBStep {
				coldMs += inv.LLMDurationMs + inv.ToolWallMs
			}
		}
		if coldReads > 0 && coldMs >= 3000 {
			ratio := float64(coldMs) * 100.0 / float64(maxInt64(t1.TotalDurationMs, 1))
			level := "info"
			if ratio >= 35 {
				level = "tip"
			}
			insights = append(insights, model.Insight{
				Level:    level,
				Code:     "cold_start",
				Title:    "首轮规则/知识库加载耗时",
				Detail:   fmt.Sprintf("Turn 1 读取规则/KB/Skill (%d 次) 连带推理共耗 %s，占首轮 %.0f%%", coldReads, fmtDur(coldMs), ratio),
				ImpactMs: coldMs,
			})
		}
	}

	// 2. 缓存失效告警（排除会话第 1 次冷启动调用）
	var missCount int
	var missLLMMs int64
	invSeen := 0
	for _, t := range r.Turns {
		for _, inv := range t.Invocations {
			invSeen++
			if invSeen == 1 {
				continue
			}
			denom := inv.InputTokens + inv.CacheReadTokens + inv.CacheWriteTokens
			if denom >= 8000 {
				hit := float64(inv.CacheReadTokens) * 100.0 / float64(denom)
				if hit < 50.0 {
					missCount++
					missLLMMs += inv.LLMDurationMs
				}
			}
		}
	}
	if missCount > 0 && missLLMMs >= 3000 {
		insights = append(insights, model.Insight{
			Level:    "warn",
			Code:     "cache_miss",
			Title:    "发生 Prompt 缓存失效",
			Detail:   fmt.Sprintf("有 %d 次非首轮调用缓存命中率 <50%%，对应 LLM 推理耗时 %s（常见于间隔 >5m 过期、上下文压缩或切换模型）", missCount, fmtDur(missLLMMs)),
			ImpactMs: missLLMMs,
		})
	}

	// 3. 阻塞等待占比过高（sleep / wait_agent / AskUserQuestion 等）
	if r.WaitMs >= 5000 {
		ratio := float64(r.WaitMs) * 100.0 / float64(r.TotalDurationMs)
		if ratio >= 12 {
			var waitNames []string
			for _, ts := range r.ToolStats {
				if ts.Category == model.ToolCatWait {
					waitNames = append(waitNames, fmt.Sprintf("%s(%s)", ts.Name, fmtDur(ts.TotalMs)))
				}
			}
			insights = append(insights, model.Insight{
				Level:    "warn",
				Code:     "wait_heavy",
				Title:    "阻塞等待占比偏高",
				Detail:   fmt.Sprintf("阻塞等待共 %s (%.1f%%)：%s，并非工具执行慢", fmtDur(r.WaitMs), ratio, strings.Join(waitNames, ", ")),
				ImpactMs: r.WaitMs,
			})
		}
	}

	// 4. 审批等待偏高
	if r.ApprovalMs >= 3000 {
		ratio := float64(r.ApprovalMs) * 100.0 / float64(r.TotalDurationMs)
		if ratio >= 8 {
			insights = append(insights, model.Insight{
				Level:    "warn",
				Code:     "approval_wait",
				Title:    "人工/飞书审批等待较长",
				Detail:   fmt.Sprintf("权限审批等待累计 %s (%.1f%%)，可评估高频安全命令加入白名单", fmtDur(r.ApprovalMs), ratio),
				ImpactMs: r.ApprovalMs,
			})
		}
	}

	// 5. 工具报错返工浪费
	var errCount int
	var errToolMs int64
	var retryLLMMs int64
	for _, t := range r.Turns {
		for i, inv := range t.Invocations {
			hadErr := false
			for _, span := range inv.Tools {
				if span.Error != "" {
					errCount++
					errToolMs += span.DurationMs
					hadErr = true
				}
			}
			if hadErr && i+1 < len(t.Invocations) {
				retryLLMMs += t.Invocations[i+1].LLMDurationMs
			}
		}
	}
	if errCount > 0 && errToolMs+retryLLMMs >= 3000 {
		impact := errToolMs + retryLLMMs
		insights = append(insights, model.Insight{
			Level:    "info",
			Code:     "tool_error",
			Title:    "工具报错引发返工耗时",
			Detail:   fmt.Sprintf("共 %d 次工具失败（失败工具 %s + 紧随纠偏推理约 %s）", errCount, fmtDur(errToolMs), fmtDur(retryLLMMs)),
			ImpactMs: impact,
		})
	}

	// 6. 框架 / Hook 调度开销异常
	if r.OverheadMs >= 5000 {
		ratio := float64(r.OverheadMs) * 100.0 / float64(r.TotalDurationMs)
		if ratio >= 10 {
			insights = append(insights, model.Insight{
				Level:    "warn",
				Code:     "hook_overhead",
				Title:    "框架/Hook 间隙开销偏高",
				Detail:   fmt.Sprintf("非 LLM/非工具间隙累计 %s (%.1f%%)，建议检查同步 PostToolUse Hook（如 code-review-graph）或客户端调度延迟", fmtDur(r.OverheadMs), ratio),
				ImpactMs: r.OverheadMs,
			})
		}
	}

	sort.Slice(insights, func(i, j int) bool {
		return insights[i].ImpactMs > insights[j].ImpactMs
	})
	return insights
}

// GenerateGlobalInsights 跨多个会话生成全局 Top 慢因诊断与优化建议。
func GenerateGlobalInsights(reports []*model.SessionReport, summary model.GlobalSummary) []model.Insight {
	if summary.SessionCount == 0 || summary.TotalDurationMs <= 0 {
		return nil
	}

	var insights []model.Insight

	// 1. 自动任务占比提示（如果当前包含自动任务）
	autoCount := summary.KindCounts[model.KindAutoReview] + summary.KindCounts[model.KindWorkbench] + summary.KindCounts[model.KindCron]
	if autoCount > 0 && summary.KindFilter == "" {
		insights = append(insights, model.Insight{
			Level:    "info",
			Code:     "auto_sessions",
			Title:    "包含后台自动任务会话",
			Detail:   fmt.Sprintf("窗口内有 %d 条自动会话（auto-review:%d / workbench:%d / cron:%d），建议切到“仅人工对话”查看真实体感 P50/P95", autoCount, summary.KindCounts[model.KindAutoReview], summary.KindCounts[model.KindWorkbench], summary.KindCounts[model.KindCron]),
			ImpactMs: 1,
		})
	}

	// 2. 全局阻塞等待损耗
	if summary.WaitMs >= 10000 {
		ratio := float64(summary.WaitMs) * 100.0 / float64(summary.TotalDurationMs)
		insights = append(insights, model.Insight{
			Level:    "warn",
			Code:     "wait_heavy",
			Title:    "阻塞等待消耗大量时间",
			Detail:   fmt.Sprintf("sleep / wait_agent / 提问等待累计 %s，占总耗时 %.1f%%（已从真实工具耗时中剥离）", fmtDur(summary.WaitMs), ratio),
			ImpactMs: summary.WaitMs,
		})
	}

	// 3. 全局审批等待
	if summary.ApprovalMs >= 10000 {
		ratio := float64(summary.ApprovalMs) * 100.0 / float64(summary.TotalDurationMs)
		insights = append(insights, model.Insight{
			Level:    "warn",
			Code:     "approval_wait",
			Title:    "审批等待可进一步压降",
			Detail:   fmt.Sprintf("人工/飞书审批等待累计 %s (%.1f%%)，可检查高频只读命令审批规则", fmtDur(summary.ApprovalMs), ratio),
			ImpactMs: summary.ApprovalMs,
		})
	}

	// 4. 聚合冷启动、缓存失效、报错返工、Hook 开销
	var coldTotal, cacheMissTotal, errTotal int64
	var coldSessions, cacheMissSessions, errSessions int
	for _, r := range reports {
		for _, ins := range r.Insights {
			switch ins.Code {
			case "cold_start":
				coldTotal += ins.ImpactMs
				coldSessions++
			case "cache_miss":
				cacheMissTotal += ins.ImpactMs
				cacheMissSessions++
			case "tool_error":
				errTotal += ins.ImpactMs
				errSessions++
			}
		}
	}
	if cacheMissSessions > 0 && cacheMissTotal >= 15000 {
		insights = append(insights, model.Insight{
			Level:    "warn",
			Code:     "cache_miss",
			Title:    "多会话出现缓存失效",
			Detail:   fmt.Sprintf("%d 个会话发生非首轮缓存命中 <50%%，对应 LLM 推理累计 %s", cacheMissSessions, fmtDur(cacheMissTotal)),
			ImpactMs: cacheMissTotal,
		})
	}
	if coldSessions > 0 && coldTotal >= 15000 {
		avgCold := coldTotal / int64(coldSessions)
		insights = append(insights, model.Insight{
			Level:    "tip",
			Code:     "cold_start",
			Title:    "新会话规则/知识库加载成本",
			Detail:   fmt.Sprintf("%d 个会话触发知识库/Skill 冷启动，累计 %s（均次 %s）", coldSessions, fmtDur(coldTotal), fmtDur(avgCold)),
			ImpactMs: coldTotal,
		})
	}
	if errSessions > 0 && errTotal >= 15000 {
		insights = append(insights, model.Insight{
			Level:    "info",
			Code:     "tool_error",
			Title:    "工具失败与纠偏损耗",
			Detail:   fmt.Sprintf("%d 个会话发生工具失败，失败执行+紧随纠偏推理约耗 %s", errSessions, fmtDur(errTotal)),
			ImpactMs: errTotal,
		})
	}

	// 5. 全局框架/Hook 间隙开销
	if summary.OverheadMs >= 60000 {
		ratio := float64(summary.OverheadMs) * 100.0 / float64(summary.TotalDurationMs)
		if ratio >= 3.0 {
			insights = append(insights, model.Insight{
				Level:    "info",
				Code:     "hook_overhead",
				Title:    "框架与 Hook 调度间隙开销",
				Detail:   fmt.Sprintf("总计 %s (%.1f%%)，如频繁编辑代码后延迟明显，可排查同步 PostToolUse Hook", fmtDur(summary.OverheadMs), ratio),
				ImpactMs: summary.OverheadMs,
			})
		}
	}

	sort.Slice(insights, func(i, j int) bool {
		return insights[i].ImpactMs > insights[j].ImpactMs
	})
	if len(insights) > 6 {
		insights = insights[:6]
	}
	return insights
}

func isContextBootstrapArg(toolName, arg string) bool {
	if !strings.Contains(strings.ToLower(toolName), "read") && !strings.Contains(strings.ToLower(toolName), "view") {
		return false
	}
	lower := strings.ToLower(arg)
	return strings.Contains(lower, "memory.md") ||
		strings.Contains(lower, "work-agent-kb/") ||
		strings.Contains(lower, "skill.md") ||
		strings.Contains(lower, "agents.md") ||
		strings.Contains(lower, "gemini.md")
}

func fmtDur(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	if ms < 60_000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000.0)
	}
	s := ms / 1000
	m := s / 60
	if m < 60 {
		return fmt.Sprintf("%dm%02ds", m, s%60)
	}
	return fmt.Sprintf("%dh%02dm", m/60, m%60)
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
