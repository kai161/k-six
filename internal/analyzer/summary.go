package analyzer

import (
	"sort"
	"strings"

	"agent-trace/internal/model"
	"agent-trace/internal/parser"
)

// ToListItem 将完整会话报告裁剪为列表页轻量结构。
func ToListItem(r *model.SessionReport) model.SessionListItem {
	return model.SessionListItem{
		SessionID:        r.SessionID,
		Agent:            r.Agent,
		Kind:             r.Kind,
		DataSource:       r.DataSource,
		Repo:             r.Repo,
		Cwd:              r.Cwd,
		Model:            r.Model,
		StartedAt:        r.StartedAt,
		LastActiveAt:     r.LastActiveAt,
		TurnCount:        len(r.Turns),
		TotalInvocations: r.RoundTrips.TotalInvocations,
		TotalDurationMs:  r.TotalDurationMs,
		LLMDurationMs:    r.LLMDurationMs,
		ToolWallMs:       r.ToolWallMs,
		WaitMs:           r.WaitMs,
		ApprovalMs:       r.ApprovalMs,
		CacheHitRate:     r.CacheHitRate,
		FirstPrompt:      r.FirstPrompt,
		Verdict:          r.Verdict,
	}
}

// MatchKindFilter 判断会话类型是否命中过滤条件（空/"all" 匹配全部，"auto" 匹配所有非人工任务）。
func MatchKindFilter(kind model.SessionKind, filter string) bool {
	f := strings.TrimSpace(strings.ToLower(filter))
	if f == "" || f == "all" {
		return true
	}
	if f == "auto" {
		return kind != model.KindInteractive
	}
	return strings.EqualFold(string(kind), f)
}

// BuildSummary 将一批会话报告按 全局 / Agent / Repo(项目目录) / Tool / Model 多维度聚合。
func BuildSummary(reports []*model.SessionReport, days int, agentFilter, repoFilter, kindFilter string) model.GlobalSummary {
	summary := model.GlobalSummary{
		Days:        days,
		AgentFilter: agentFilter,
		RepoFilter:  repoFilter,
		KindFilter:  kindFilter,
		KindCounts:  make(map[model.SessionKind]int),
	}

	type agentAcc struct {
		sum        model.AgentSummary
		turnDurs   []int64
		inTok      int64
		cacheRead  int64
		cacheWrite int64
	}
	type repoAcc struct {
		sum        model.RepoSummary
		agentSet   map[model.AgentType]struct{}
		turnDurs   []int64
		inTok      int64
		cacheRead  int64
		cacheWrite int64
	}
	type toolAcc struct {
		agg      model.ToolAggregate
		agentSet map[model.AgentType]struct{}
	}
	type modelAcc struct {
		sum        model.ModelSummary
		inTok      int64
		cacheRead  int64
		cacheWrite int64
	}

	agentMap := make(map[model.AgentType]*agentAcc)
	repoMap := make(map[string]*repoAcc)
	toolMap := make(map[string]*toolAcc)
	modelMap := make(map[string]*modelAcc)

	var included []*model.SessionReport
	var allTurnDurs []int64
	var globalIn, globalCacheRead, globalCacheWrite int64

	for _, r := range reports {
		if r == nil || len(r.Turns) == 0 {
			continue
		}
		if repoFilter != "" && !strings.EqualFold(r.Repo, repoFilter) {
			continue
		}
		kind := r.Kind
		if kind == "" {
			kind = model.KindInteractive
		}
		summary.KindCounts[kind]++

		if !MatchKindFilter(kind, kindFilter) {
			continue
		}

		included = append(included, r)
		summary.SessionCount++
		summary.TurnCount += len(r.Turns)
		summary.TotalDurationMs += r.TotalDurationMs
		summary.LLMDurationMs += r.LLMDurationMs
		summary.ToolWallMs += r.ToolWallMs
		summary.WaitMs += r.WaitMs
		summary.ApprovalMs += r.ApprovalMs
		summary.OverheadMs += r.OverheadMs
		globalIn += r.TotalInputTokens
		globalCacheRead += r.TotalCacheReadTokens
		globalCacheWrite += r.TotalCacheWriteTokens

		// Agent 聚合
		aa, ok := agentMap[r.Agent]
		if !ok {
			aa = &agentAcc{sum: model.AgentSummary{Agent: r.Agent}}
			agentMap[r.Agent] = aa
		}
		aa.sum.SessionCount++
		aa.sum.TurnCount += len(r.Turns)
		aa.sum.TotalDurationMs += r.TotalDurationMs
		aa.sum.LLMDurationMs += r.LLMDurationMs
		aa.sum.ToolWallMs += r.ToolWallMs
		aa.sum.WaitMs += r.WaitMs
		aa.sum.ApprovalMs += r.ApprovalMs
		aa.sum.OverheadMs += r.OverheadMs
		aa.inTok += r.TotalInputTokens
		aa.cacheRead += r.TotalCacheReadTokens
		aa.cacheWrite += r.TotalCacheWriteTokens

		// Repo 项目目录聚合
		repoName := r.Repo
		if repoName == "" {
			repoName = "(no-workspace)"
		}
		ra, ok := repoMap[repoName]
		if !ok {
			ra = &repoAcc{
				sum:      model.RepoSummary{Repo: repoName},
				agentSet: make(map[model.AgentType]struct{}),
			}
			repoMap[repoName] = ra
		}
		ra.agentSet[r.Agent] = struct{}{}
		ra.sum.SessionCount++
		ra.sum.TurnCount += len(r.Turns)
		ra.sum.TotalDurationMs += r.TotalDurationMs
		ra.sum.LLMDurationMs += r.LLMDurationMs
		ra.sum.ToolWallMs += r.ToolWallMs
		ra.sum.WaitMs += r.WaitMs
		ra.sum.ApprovalMs += r.ApprovalMs
		ra.sum.OverheadMs += r.OverheadMs
		ra.sum.TotalInputTokens += r.TotalInputTokens
		ra.sum.TotalCacheReadTokens += r.TotalCacheReadTokens
		ra.sum.TotalOutputTokens += r.TotalOutputTokens
		ra.inTok += r.TotalInputTokens
		ra.cacheRead += r.TotalCacheReadTokens
		ra.cacheWrite += r.TotalCacheWriteTokens

		for _, t := range r.Turns {
			if t.TotalDurationMs > 0 {
				allTurnDurs = append(allTurnDurs, t.TotalDurationMs)
				aa.turnDurs = append(aa.turnDurs, t.TotalDurationMs)
				ra.turnDurs = append(ra.turnDurs, t.TotalDurationMs)
				if t.TotalDurationMs > summary.TurnMaxMs {
					summary.TurnMaxMs = t.TotalDurationMs
				}
			}

			for _, inv := range t.Invocations {
				mName := inv.Model
				if mName == "" || mName == "auto" {
					mName = r.Model
				}
				if mName != "" && mName != "<synthetic>" {
					mKey := string(r.Agent) + ":" + mName
					ma, ok := modelMap[mKey]
					if !ok {
						ma = &modelAcc{sum: model.ModelSummary{Model: mName, Agent: r.Agent}}
						modelMap[mKey] = ma
					}
					ma.sum.Invocations++
					ma.sum.TotalLLMMs += inv.LLMDurationMs
					ma.sum.TotalOutputTokens += inv.OutputTokens
					ma.inTok += inv.InputTokens
					ma.cacheRead += inv.CacheReadTokens
					ma.cacheWrite += inv.CacheWriteTokens
				}

				for _, span := range inv.Tools {
					cat := span.Category
					if cat == "" {
						cat = parser.ClassifyToolCategory(span.Name)
					}
					ta, ok := toolMap[span.Name]
					if !ok {
						ta = &toolAcc{
							agg:      model.ToolAggregate{Name: span.Name, Category: cat},
							agentSet: make(map[model.AgentType]struct{}),
						}
						toolMap[span.Name] = ta
					}
					ta.agentSet[r.Agent] = struct{}{}
					ta.agg.Count++
					ta.agg.TotalMs += span.DurationMs
					if span.Error != "" {
						ta.agg.ErrorCount++
					}
					if span.DurationMs >= ta.agg.MaxMs {
						ta.agg.MaxMs = span.DurationMs
						ta.agg.SlowestArg = span.ArgSummary
					}
				}
			}
		}
	}

	summary.TurnP50Ms = percentile(allTurnDurs, 50)
	summary.TurnP95Ms = percentile(allTurnDurs, 95)
	summary.CacheHitRate = calcCacheHitRate(globalIn, globalCacheRead, globalCacheWrite)

	for _, aa := range agentMap {
		aa.sum.TurnP50Ms = percentile(aa.turnDurs, 50)
		aa.sum.TurnP95Ms = percentile(aa.turnDurs, 95)
		aa.sum.CacheHitRate = calcCacheHitRate(aa.inTok, aa.cacheRead, aa.cacheWrite)
		summary.Agents = append(summary.Agents, aa.sum)
	}
	sort.Slice(summary.Agents, func(i, j int) bool {
		return summary.Agents[i].TotalDurationMs > summary.Agents[j].TotalDurationMs
	})

	for _, ra := range repoMap {
		for ag := range ra.agentSet {
			ra.sum.Agents = append(ra.sum.Agents, ag)
		}
		sort.Slice(ra.sum.Agents, func(i, j int) bool {
			return ra.sum.Agents[i] < ra.sum.Agents[j]
		})
		if ra.sum.TurnCount > 0 {
			ra.sum.AvgTurnMs = ra.sum.TotalDurationMs / int64(ra.sum.TurnCount)
		}
		ra.sum.TurnP50Ms = percentile(ra.turnDurs, 50)
		ra.sum.TurnP95Ms = percentile(ra.turnDurs, 95)
		ra.sum.CacheHitRate = calcCacheHitRate(ra.inTok, ra.cacheRead, ra.cacheWrite)
		summary.Repos = append(summary.Repos, ra.sum)
	}
	sort.Slice(summary.Repos, func(i, j int) bool {
		return summary.Repos[i].TotalDurationMs > summary.Repos[j].TotalDurationMs
	})

	for _, ta := range toolMap {
		if ta.agg.Count > 0 {
			ta.agg.AvgMs = ta.agg.TotalMs / int64(ta.agg.Count)
		}
		var ags []string
		for ag := range ta.agentSet {
			ags = append(ags, string(ag))
		}
		sort.Strings(ags)
		ta.agg.Agents = strings.Join(ags, ",")
		summary.TopTools = append(summary.TopTools, ta.agg)
	}
	sort.Slice(summary.TopTools, func(i, j int) bool {
		return summary.TopTools[i].TotalMs > summary.TopTools[j].TotalMs
	})
	if len(summary.TopTools) > 20 {
		summary.TopTools = summary.TopTools[:20]
	}

	for _, ma := range modelMap {
		if ma.sum.Invocations > 0 {
			ma.sum.AvgLLMMs = ma.sum.TotalLLMMs / int64(ma.sum.Invocations)
		}
		if ma.sum.TotalLLMMs > 0 {
			ma.sum.AvgTokensPerSec = float64(ma.sum.TotalOutputTokens) / (float64(ma.sum.TotalLLMMs) / 1000.0)
		}
		ma.sum.CacheHitRate = calcCacheHitRate(ma.inTok, ma.cacheRead, ma.cacheWrite)
		summary.Models = append(summary.Models, ma.sum)
	}
	sort.Slice(summary.Models, func(i, j int) bool {
		return summary.Models[i].TotalLLMMs > summary.Models[j].TotalLLMMs
	})

	summary.Efficiency = BuildEfficiencyReport(included)
	summary.Insights = GenerateGlobalInsights(included, summary)
	return summary
}

func percentile(vals []int64, p int) int64 {
	if len(vals) == 0 {
		return 0
	}
	cp := make([]int64, len(vals))
	copy(cp, vals)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	idx := (len(cp) - 1) * p / 100
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}
