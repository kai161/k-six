package formatter

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"agent-trace/internal/model"
)

// FormatDurationMs 将毫秒格式化为简洁可读时长。
func FormatDurationMs(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	if ms < 60_000 {
		return fmt.Sprintf("%.2fs", float64(ms)/1000.0)
	}
	totalSec := ms / 1000
	min := totalSec / 60
	sec := totalSec % 60
	if min < 60 {
		return fmt.Sprintf("%dm%02ds", min, sec)
	}
	hr := min / 60
	min = min % 60
	return fmt.Sprintf("%dh%02dm", hr, min)
}

// FormatTokens 将 token 数格式化为紧凑形式（如 20.4k / 1.2M）。
func FormatTokens(n int64) string {
	if n <= 0 {
		return "0"
	}
	if n < 1000 {
		return fmt.Sprintf("%d", n)
	}
	if n < 1_000_000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000.0)
	}
	return fmt.Sprintf("%.2fM", float64(n)/1_000_000.0)
}

func pct(part, total int64) float64 {
	if total <= 0 {
		return 0
	}
	return float64(part) * 100.0 / float64(total)
}

func shortID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8]
}

func asciiBar(part, total int64, width int) string {
	if width <= 0 {
		width = 18
	}
	filled := 0
	if total > 0 && part > 0 {
		filled = int(part * int64(width) / total)
		if filled == 0 {
			filled = 1
		}
		if filled > width {
			filled = width
		}
	}
	return "[" + strings.Repeat("█", filled) + strings.Repeat("░", width-filled) + "]"
}

func printInsights(w io.Writer, insights []model.Insight) {
	if len(insights) == 0 {
		return
	}
	fmt.Fprintln(w, "\n[自动慢因诊断]")
	for _, ins := range insights {
		tag := strings.ToUpper(ins.Level)
		if tag == "" {
			tag = "INFO"
		}
		fmt.Fprintf(w, "  [%s] %s — %s\n", tag, ins.Title, ins.Detail)
	}
}

// PrintSessionList 输出统一跨端会话列表。
func PrintSessionList(w io.Writer, items []model.SessionListItem) {
	if len(items) == 0 {
		fmt.Fprintln(w, "未找到符合条件的对话记录。")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "AGENT\tKIND\tSESSION\tREPO\tSTARTED\tTURNS\tTOTAL\tLLM\tTOOLS\tWAIT\tAPPR\tCACHE\tPROMPT")
	for _, it := range items {
		started := "-"
		if !it.StartedAt.IsZero() {
			started = it.StartedAt.Local().Format("01-02 15:04")
		}
		cacheStr := "-"
		if it.CacheHitRate > 0 {
			cacheStr = fmt.Sprintf("%.0f%%", it.CacheHitRate)
		}
		prompt := trimRunes(it.FirstPrompt, 30)
		if prompt == "" {
			prompt = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			it.Agent,
			shortKind(it.Kind),
			shortID(it.SessionID),
			trimRunes(it.Repo, 22),
			started,
			it.TurnCount,
			FormatDurationMs(it.TotalDurationMs),
			FormatDurationMs(it.LLMDurationMs),
			FormatDurationMs(it.ToolWallMs),
			FormatDurationMs(it.WaitMs),
			FormatDurationMs(it.ApprovalMs),
			cacheStr,
			prompt,
		)
	}
	_ = tw.Flush()
}

// PrintSessionReport 输出单个会话的完整耗时拆解与 ASCII 瀑布图。
func PrintSessionReport(w io.Writer, r *model.SessionReport) {
	line := strings.Repeat("=", 90)
	fmt.Fprintln(w, line)
	fmt.Fprintf(w, "Session: %s  |  Agent: %s (%s)  |  Repo: %s  |  Model: %s\n",
		r.SessionID, r.Agent, fallbackStr(string(r.Kind), "interactive"), r.Repo, fallbackStr(r.Model, "-"))
	fmt.Fprintf(w, "Source:  %s  |  Started: %s  |  Turns: %d\n",
		r.DataSource, r.StartedAt.Local().Format("2006-01-02 15:04:05"), len(r.Turns))
	fmt.Fprintf(w, "Total:   %s  =  LLM %s (%.1f%%) + Tools %s (%.1f%%) + Wait %s (%.1f%%) + Appr %s (%.1f%%) + Other %s (%.1f%%)\n",
		FormatDurationMs(r.TotalDurationMs),
		FormatDurationMs(r.LLMDurationMs), pct(r.LLMDurationMs, r.TotalDurationMs),
		FormatDurationMs(r.ToolWallMs), pct(r.ToolWallMs, r.TotalDurationMs),
		FormatDurationMs(r.WaitMs), pct(r.WaitMs, r.TotalDurationMs),
		FormatDurationMs(r.ApprovalMs), pct(r.ApprovalMs, r.TotalDurationMs),
		FormatDurationMs(r.OverheadMs), pct(r.OverheadMs, r.TotalDurationMs),
	)
	fmt.Fprintf(w, "Tokens:  in=%s  cache_read=%s (%.1f%% hit)  cache_write=%s  out=%s\n",
		FormatTokens(r.TotalInputTokens),
		FormatTokens(r.TotalCacheReadTokens),
		r.CacheHitRate,
		FormatTokens(r.TotalCacheWriteTokens),
		FormatTokens(r.TotalOutputTokens),
	)
	if r.Verdict != "" {
		fmt.Fprintf(w, "结论:    %s\n", r.Verdict)
	}
	fmt.Fprintln(w, line)

	if len(r.StageBreakdown) > 0 {
		fmt.Fprintln(w, "\n[业务意图拆解]")
		for _, st := range r.StageBreakdown {
			fmt.Fprintf(w, "  %-14s %-8s %s  %5.1f%%  (%d次往返)\n",
				st.Label, FormatDurationMs(st.TotalMs), asciiBar(st.TotalMs, r.TotalDurationMs, 16), st.SharePct, st.Invocations)
		}
	}

	printInsights(w, r.Insights)

	for _, t := range r.Turns {
		startStr := "-"
		endStr := "-"
		if t.StartMs > 0 {
			startStr = formatClockMs(t.StartMs)
		}
		if t.EndMs > 0 {
			endStr = formatClockMs(t.EndMs)
		}
		statusTag := ""
		if t.Unfinished {
			statusTag = " [进行中/未闭合]"
		}
		fmt.Fprintf(w, "\n[Turn %d] %s -> %s (%s)%s  %q\n",
			t.Index, startStr, endStr, FormatDurationMs(t.TotalDurationMs), statusTag, trimRunes(t.PromptPreview, 60))
		fmt.Fprintf(w, "  汇总: LLM %s (%.0f%%) | Tools %s (%.0f%%) | Wait %s | Appr %s | Other %s\n",
			FormatDurationMs(t.LLMDurationMs), pct(t.LLMDurationMs, t.TotalDurationMs),
			FormatDurationMs(t.ToolWallMs), pct(t.ToolWallMs, t.TotalDurationMs),
			FormatDurationMs(t.WaitMs),
			FormatDurationMs(t.ApprovalMs),
			FormatDurationMs(t.OverheadMs),
		)

		for _, inv := range t.Invocations {
			bar := asciiBar(inv.LLMDurationMs, t.TotalDurationMs, 16)
			hitRate := 0.0
			if denom := inv.InputTokens + inv.CacheReadTokens + inv.CacheWriteTokens; denom > 0 {
				hitRate = float64(inv.CacheReadTokens) * 100.0 / float64(denom)
			}
			tpsStr := ""
			if inv.LLMDurationMs > 0 && inv.OutputTokens > 0 {
				tps := float64(inv.OutputTokens) / (float64(inv.LLMDurationMs) / 1000.0)
				tpsStr = fmt.Sprintf("  %.0f tok/s", tps)
			}
			tokInfo := ""
			if inv.InputTokens+inv.CacheReadTokens+inv.OutputTokens > 0 {
				tokInfo = fmt.Sprintf("  in=%s cache=%s(%.0f%%) out=%s%s",
					FormatTokens(inv.InputTokens),
					FormatTokens(inv.CacheReadTokens),
					hitRate,
					FormatTokens(inv.OutputTokens),
					tpsStr,
				)
			}
			fmt.Fprintf(w, "  #%d LLM   %-7s %s%s\n", inv.Index+1, FormatDurationMs(inv.LLMDurationMs), bar, tokInfo)

			if len(inv.Tools) > 0 {
				if len(inv.Tools) > 1 {
					fmt.Fprintf(w, "     └─ 工具批次 x%d (真实墙钟 %s / 等待 %s / 累计 %s)\n",
						len(inv.Tools), FormatDurationMs(inv.ToolWallMs), FormatDurationMs(inv.WaitMs), FormatDurationMs(inv.ToolSumMs))
				}
				for idx, span := range inv.Tools {
					prefix := "     ├─"
					if idx == len(inv.Tools)-1 {
						prefix = "     └─"
					}
					if len(inv.Tools) > 1 {
						prefix = "        ├─"
						if idx == len(inv.Tools)-1 {
							prefix = "        └─"
						}
					}
					flags := ""
					if span.Category == model.ToolCatWait {
						flags += " [WAIT]"
					}
					if span.Error != "" {
						flags += " [ERR]"
					}
					if span.HadApproval {
						flags += fmt.Sprintf(" [审批:%s]", FormatDurationMs(span.ApprovalMs))
					}
					arg := ""
					if span.ArgSummary != "" {
						arg = "  " + trimRunes(span.ArgSummary, 52)
					}
					fmt.Fprintf(w, "%s %-18s %-7s %s%s%s\n",
						prefix,
						trimRunes(span.Name, 18),
						FormatDurationMs(span.DurationMs),
						asciiBar(span.DurationMs, t.TotalDurationMs, 12),
						flags,
						arg,
					)
				}
			}
		}
	}

	if len(r.ToolStats) > 0 {
		fmt.Fprintln(w, "\n[Tool Breakdown - Top 慢工具]")
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "TOOL\tCAT\tCALLS\tERR\tTOTAL\tAVG\tMAX\tSLOWEST ARG")
		limit := len(r.ToolStats)
		if limit > 12 {
			limit = 12
		}
		for _, ts := range r.ToolStats[:limit] {
			fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\t%s\t%s\t%s\n",
				ts.Name, fallbackStr(string(ts.Category), "exec"), ts.Count, ts.ErrorCount,
				FormatDurationMs(ts.TotalMs),
				FormatDurationMs(ts.AvgMs),
				FormatDurationMs(ts.MaxMs),
				trimRunes(ts.SlowestArg, 46),
			)
		}
		_ = tw.Flush()
	}
}

// PrintGlobalSummary 输出跨端、跨项目目录、跨工具与模型的汇总报告及自动诊断。
func PrintGlobalSummary(w io.Writer, s model.GlobalSummary, cs model.CacheStats) {
	scope := fmt.Sprintf("最近 %d 天", s.Days)
	if s.Days <= 0 {
		scope = "全部历史"
	}
	if s.AgentFilter != "" {
		scope += " | Agent=" + s.AgentFilter
	}
	if s.RepoFilter != "" {
		scope += " | Repo=" + s.RepoFilter
	}
	if s.KindFilter != "" {
		scope += " | Kind=" + s.KindFilter
	}
	fmt.Fprintf(w, "=== Agent Trace Summary (%s) ===\n", scope)
	fmt.Fprintf(w, "Sessions: %d (人工:%d / 自动审核:%d / 工作台:%d / 定时:%d)  |  Cache: %d/%d (%dms)\n",
		s.SessionCount,
		s.KindCounts[model.KindInteractive],
		s.KindCounts[model.KindAutoReview],
		s.KindCounts[model.KindWorkbench],
		s.KindCounts[model.KindCron],
		cs.Hits, cs.Hits+cs.Misses, cs.LoadMs,
	)
	fmt.Fprintf(w, "Turns: %d  |  Total: %s  |  Turn P50: %s  |  P95: %s  |  Max: %s  |  Cache Hit: %.1f%%\n",
		s.TurnCount, FormatDurationMs(s.TotalDurationMs),
		FormatDurationMs(s.TurnP50Ms), FormatDurationMs(s.TurnP95Ms), FormatDurationMs(s.TurnMaxMs), s.CacheHitRate)
	fmt.Fprintf(w, "Breakdown: LLM %s (%.1f%%) | Tools %s (%.1f%%) | Wait %s (%.1f%%) | Appr %s (%.1f%%) | Other %s (%.1f%%)\n",
		FormatDurationMs(s.LLMDurationMs), pct(s.LLMDurationMs, s.TotalDurationMs),
		FormatDurationMs(s.ToolWallMs), pct(s.ToolWallMs, s.TotalDurationMs),
		FormatDurationMs(s.WaitMs), pct(s.WaitMs, s.TotalDurationMs),
		FormatDurationMs(s.ApprovalMs), pct(s.ApprovalMs, s.TotalDurationMs),
		FormatDurationMs(s.OverheadMs), pct(s.OverheadMs, s.TotalDurationMs),
	)

	printInsights(w, s.Insights)

	ef := s.Efficiency
	if len(ef.ActionTips) > 0 {
		fmt.Fprintln(w, "\n[提效行动建议]")
		for _, tip := range ef.ActionTips {
			fmt.Fprintf(w, "  [%s] %s (%s)\n      依据: %s\n      建议: %s\n",
				tip.Priority, tip.Title, tip.EstSaveText, tip.Evidence, tip.Action)
		}
	}

	if len(ef.StageBreakdown) > 0 {
		fmt.Fprintf(w, "\n[业务意图耗时拆解] (均轮 %.1f 次往返 | 单工具串行率 %.1f%% | >20次长链 %d 轮)\n",
			ef.RoundTrips.AvgPerTurn, ef.RoundTrips.SingleToolRate, ef.RoundTrips.LongTurns20Plus)
		for _, st := range ef.StageBreakdown {
			fmt.Fprintf(w, "  %-14s %-8s %s  %5.1f%%  (LLM %s / Tool %s)\n",
				st.Label, FormatDurationMs(st.TotalMs), asciiBar(st.TotalMs, s.TotalDurationMs, 16),
				st.SharePct, FormatDurationMs(st.LLMMs), FormatDurationMs(st.ToolMs))
		}
	}

	if len(ef.SkillAudit) > 0 {
		fmt.Fprintln(w, "\n[Skill 触发审计 Top 10]")
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "SKILL\tAGENTS\tCALLS\tSESSIONS\tTOTAL\tAVG")
		limit := len(ef.SkillAudit)
		if limit > 10 {
			limit = 10
		}
		for _, sk := range ef.SkillAudit[:limit] {
			fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\t%s\n",
				trimRunes(sk.Name, 34), sk.Agents, sk.Calls, sk.Sessions,
				FormatDurationMs(sk.TotalMs), FormatDurationMs(sk.AvgMs))
		}
		_ = tw.Flush()
	}

	if len(ef.CheckAudit) > 0 {
		fmt.Fprintln(w, "\n[测试/构建/合规/Git 检查审计]")
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "CHECK\tCALLS\tREPEAT\tTOTAL(含推理)\tPURE TOOL")
		for _, ck := range ef.CheckAudit {
			fmt.Fprintf(tw, "%s\t%d\t%d\t%s\t%s\n",
				ck.Label, ck.Calls, ck.ExtraCalls, FormatDurationMs(ck.TotalMs), FormatDurationMs(ck.ToolMs))
		}
		_ = tw.Flush()
	}

	if len(ef.FeelWait) > 0 {
		fmt.Fprintln(w, "\n[体感等待：敲回车平均等多久 (短交互 <=3m)]")
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "AGENT\tMODEL\tSHORT/LONG\tP50等待\t均等时长\t单次思考\t均往返\t吞吐")
		for _, fw := range ef.FeelWait {
			fmt.Fprintf(tw, "%s\t%s\t%d/%d\t%s\t%s\t%s\t%.1f\t%.0f tok/s\n",
				fw.Agent, trimRunes(fw.Model, 24), fw.ShortTurns, fw.LongTurns,
				FormatDurationMs(fw.ShortP50Ms), FormatDurationMs(fw.ShortAvgMs),
				FormatDurationMs(fw.AvgInvMs), fw.AvgRoundTrips, fw.TokensPerSec)
		}
		_ = tw.Flush()
	}

	if len(s.Agents) > 0 {
		fmt.Fprintln(w, "\n[按 Agent 对比]")
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "AGENT\tSESSIONS\tTURNS\tTOTAL\tTURN P50\tTURN P95\tLLM%\tTOOLS%\tWAIT%\tAPPR%\tCACHE HIT")
		for _, a := range s.Agents {
			fmt.Fprintf(tw, "%s\t%d\t%d\t%s\t%s\t%s\t%.1f%%\t%.1f%%\t%.1f%%\t%.1f%%\t%.1f%%\n",
				a.Agent, a.SessionCount, a.TurnCount,
				FormatDurationMs(a.TotalDurationMs),
				FormatDurationMs(a.TurnP50Ms),
				FormatDurationMs(a.TurnP95Ms),
				pct(a.LLMDurationMs, a.TotalDurationMs),
				pct(a.ToolWallMs, a.TotalDurationMs),
				pct(a.WaitMs, a.TotalDurationMs),
				pct(a.ApprovalMs, a.TotalDurationMs),
				a.CacheHitRate,
			)
		}
		_ = tw.Flush()
	}

	if len(s.Repos) > 0 {
		fmt.Fprintln(w, "\n[按项目目录 (Repo) 对比]")
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "REPO\tAGENTS\tSESSIONS\tTURNS\tTOTAL\tAVG/TURN\tP50\tP95\tLLM%\tTOOLS%\tWAIT%\tCACHE HIT")
		limit := len(s.Repos)
		if limit > 15 {
			limit = 15
		}
		for _, r := range s.Repos[:limit] {
			ags := make([]string, 0, len(r.Agents))
			for _, ag := range r.Agents {
				ags = append(ags, string(ag))
			}
			fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\t%s\t%s\t%s\t%.1f%%\t%.1f%%\t%.1f%%\t%.1f%%\n",
				trimRunes(r.Repo, 28),
				strings.Join(ags, ","),
				r.SessionCount, r.TurnCount,
				FormatDurationMs(r.TotalDurationMs),
				FormatDurationMs(r.AvgTurnMs),
				FormatDurationMs(r.TurnP50Ms),
				FormatDurationMs(r.TurnP95Ms),
				pct(r.LLMDurationMs, r.TotalDurationMs),
				pct(r.ToolWallMs, r.TotalDurationMs),
				pct(r.WaitMs, r.TotalDurationMs),
				r.CacheHitRate,
			)
		}
		_ = tw.Flush()
	}

	if len(s.Models) > 0 {
		fmt.Fprintln(w, "\n[按模型性能对比]")
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "AGENT\tMODEL\tCALLS\tTOTAL LLM\tAVG LLM\tOUTPUT TOK\tTHROUGHPUT\tCACHE HIT")
		for _, m := range s.Models {
			fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\t%.1f tok/s\t%.1f%%\n",
				m.Agent, trimRunes(m.Model, 26), m.Invocations,
				FormatDurationMs(m.TotalLLMMs),
				FormatDurationMs(m.AvgLLMMs),
				FormatTokens(m.TotalOutputTokens),
				m.AvgTokensPerSec,
				m.CacheHitRate,
			)
		}
		_ = tw.Flush()
	}

	if len(s.TopTools) > 0 {
		fmt.Fprintln(w, "\n[全局 Top 慢工具]")
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "TOOL\tCAT\tAGENTS\tCALLS\tERR\tTOTAL\tAVG\tMAX\tSLOWEST ARG")
		limit := len(s.TopTools)
		if limit > 12 {
			limit = 12
		}
		for _, ts := range s.TopTools[:limit] {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%s\t%s\t%s\t%s\n",
				trimRunes(ts.Name, 20), fallbackStr(string(ts.Category), "exec"), ts.Agents, ts.Count, ts.ErrorCount,
				FormatDurationMs(ts.TotalMs),
				FormatDurationMs(ts.AvgMs),
				FormatDurationMs(ts.MaxMs),
				trimRunes(ts.SlowestArg, 42),
			)
		}
		_ = tw.Flush()
	}
}

func shortKind(k model.SessionKind) string {
	switch k {
	case model.KindInteractive:
		return "human"
	case model.KindAutoReview:
		return "review"
	case model.KindWorkbench:
		return "wb"
	case model.KindCron:
		return "cron"
	default:
		return string(k)
	}
}

func formatClockMs(ms int64) string {
	sec := ms / 1000
	nsec := (ms % 1000) * 1_000_000
	t := unixTime(sec, nsec)
	return t.Format("15:04:05")
}

func trimRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 3 {
		return string(r[:max])
	}
	return string(r[:max-3]) + "..."
}

func fallbackStr(s, fb string) string {
	if strings.TrimSpace(s) == "" {
		return fb
	}
	return s
}
