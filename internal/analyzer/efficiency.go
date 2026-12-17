package analyzer

import (
	"fmt"
	"sort"
	"strings"

	"agent-trace/internal/model"
	"agent-trace/internal/parser"
)

// ComputeSessionEfficiency 为单个会话计算业务意图拆解、往返串行率、Skill 命中、重复浪费与一句话慢因结论。
func ComputeSessionEfficiency(r *model.SessionReport) {
	if r == nil || len(r.Turns) == 0 {
		return
	}

	stageMap := make(map[model.ToolIntent]*model.StageMetric)
	skillMap := make(map[string]*model.SkillUsage)
	readMap := make(map[string]*repeatAcc)
	checkMap := make(map[string]*repeatAcc)

	var totalInv, maxInTurn, longTurns, toolInvCount, singleToolInv int
	var stageTotalMs int64

	for _, t := range r.Turns {
		nInv := len(t.Invocations)
		totalInv += nInv
		if nInv > maxInTurn {
			maxInTurn = nInv
		}
		if nInv > 20 {
			longTurns++
		}

		for _, inv := range t.Invocations {
			intent := inv.PrimaryIntent
			if intent == "" {
				intent = parser.PrimaryInvocationIntent(inv.Tools)
			}
			invToolMs := inv.ToolWallMs + inv.WaitMs + inv.ApprovalMs
			invCombined := inv.LLMDurationMs + invToolMs

			sm, ok := stageMap[intent]
			if !ok {
				sm = &model.StageMetric{
					Intent: intent,
					Label:  parser.IntentLabel(intent),
				}
				stageMap[intent] = sm
			}
			sm.Invocations++
			sm.ToolCalls += len(inv.Tools)
			sm.LLMMs += inv.LLMDurationMs
			sm.ToolMs += invToolMs
			sm.TotalMs += invCombined
			stageTotalMs += invCombined

			if len(inv.Tools) > 0 {
				toolInvCount++
				if len(inv.Tools) == 1 && !inv.Tools[0].IsBatched {
					singleToolInv++
				}
			}

			// 均摊该次 LLM 推理耗时到本批次工具，用于估算单次 Skill / 重复读 / 重复检查的真实总代价
			shareLLM := inv.LLMDurationMs
			if len(inv.Tools) > 1 {
				shareLLM = inv.LLMDurationMs / int64(len(inv.Tools))
			}

			for _, span := range inv.Tools {
				costMs := shareLLM + span.DurationMs

				if span.SkillName != "" {
					// 一次脚本可能同时读了多个 Skill（逗号分隔），连带耗时按 Skill 数均摊
					names := strings.Split(span.SkillName, ",")
					perSkillMs := costMs / int64(len(names))
					for _, sn := range names {
						sn = strings.TrimSpace(sn)
						if sn == "" {
							continue
						}
						su, ok := skillMap[sn]
						if !ok {
							su = &model.SkillUsage{Name: sn}
							skillMap[sn] = su
						}
						su.Count++
						su.TotalMs += perSkillMs
					}
				}

				if span.Intent == model.IntentExploreRead && span.TargetKey != "" {
					ra, ok := readMap[span.TargetKey]
					if !ok {
						ra = &repeatAcc{target: span.TargetKey}
						readMap[span.TargetKey] = ra
					}
					ra.count++
					if ra.count > 1 {
						ra.extraMs += costMs
					}
				}

				if span.CheckKind != "" {
					ca, ok := checkMap[span.CheckKind]
					if !ok {
						ca = &repeatAcc{target: span.CheckKind}
						checkMap[span.CheckKind] = ca
					}
					ca.count++
					if ca.count > 1 {
						ca.extraMs += costMs
					}
				}
			}
		}
	}

	// 输出 StageBreakdown
	stages := make([]model.StageMetric, 0, len(stageMap))
	for _, sm := range stageMap {
		if stageTotalMs > 0 {
			sm.SharePct = float64(sm.TotalMs) * 100.0 / float64(stageTotalMs)
		}
		stages = append(stages, *sm)
	}
	sort.Slice(stages, func(i, j int) bool { return stages[i].TotalMs > stages[j].TotalMs })
	r.StageBreakdown = stages

	// 输出 RoundTripStats
	rt := model.RoundTripStats{
		TotalInvocations: totalInv,
		MaxInTurn:        maxInTurn,
		LongTurns20Plus:  longTurns,
	}
	if len(r.Turns) > 0 {
		rt.AvgPerTurn = float64(totalInv) / float64(len(r.Turns))
	}
	if toolInvCount > 0 {
		rt.SingleToolRate = float64(singleToolInv) * 100.0 / float64(toolInvCount)
	}
	r.RoundTrips = rt

	// 输出 SkillHits
	skills := make([]model.SkillUsage, 0, len(skillMap))
	for _, su := range skillMap {
		skills = append(skills, *su)
	}
	sort.Slice(skills, func(i, j int) bool { return skills[i].TotalMs > skills[j].TotalMs })
	r.SkillHits = skills

	// 输出 RepeatedReads / RepeatedChecks
	r.RepeatedReads = collectRepeats(readMap, r.SessionID, r.Agent, 10)
	r.RepeatedChecks = collectRepeats(checkMap, r.SessionID, r.Agent, 10)

	// 生成一句话慢因结论
	r.Verdict = buildSessionVerdict(r)
}

type repeatAcc struct {
	target  string
	count   int
	extraMs int64
}

func collectRepeats(m map[string]*repeatAcc, sid string, ag model.AgentType, limit int) []model.RepeatItem {
	var out []model.RepeatItem
	for _, ra := range m {
		if ra.count < 2 {
			continue
		}
		out = append(out, model.RepeatItem{
			Target:        ra.target,
			Count:         ra.count,
			ExtraCount:    ra.count - 1,
			ExtraMs:       ra.extraMs,
			SampleSession: sid,
			SampleAgent:   ag,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ExtraMs != out[j].ExtraMs {
			return out[i].ExtraMs > out[j].ExtraMs
		}
		return out[i].Count > out[j].Count
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func buildSessionVerdict(r *model.SessionReport) string {
	if r.TotalDurationMs <= 0 || len(r.Turns) == 0 {
		return ""
	}
	var parts []string
	avgTurn := r.TotalDurationMs / int64(len(r.Turns))
	parts = append(parts, fmt.Sprintf("总计 %s（%d 轮，均轮 %s）", fmtDur(r.TotalDurationMs), len(r.Turns), fmtDur(avgTurn)))

	// 主因 1：往返串行或等待
	if r.WaitMs > 0 && float64(r.WaitMs)*100/float64(r.TotalDurationMs) >= 25 {
		parts = append(parts, fmt.Sprintf("阻塞等待占 %.0f%% (%s)", float64(r.WaitMs)*100/float64(r.TotalDurationMs), fmtDur(r.WaitMs)))
	} else if r.RoundTrips.MaxInTurn >= 15 {
		parts = append(parts, fmt.Sprintf("存在长链串行往返（最高单轮 %d 次，串行率 %.0f%%）", r.RoundTrips.MaxInTurn, r.RoundTrips.SingleToolRate))
	} else if r.RoundTrips.TotalInvocations > 0 {
		parts = append(parts, fmt.Sprintf("共 %d 次 LLM 往返（串行率 %.0f%%）", r.RoundTrips.TotalInvocations, r.RoundTrips.SingleToolRate))
	}

	// 主因 2：前 2 个业务意图阶段
	var topStages []string
	for i := 0; i < len(r.StageBreakdown) && i < 2; i++ {
		st := r.StageBreakdown[i]
		if st.SharePct >= 10 {
			topStages = append(topStages, fmt.Sprintf("%s %.0f%%(%s)", st.Label, st.SharePct, fmtDur(st.TotalMs)))
		}
	}
	if len(topStages) > 0 {
		parts = append(parts, "主要花在 "+strings.Join(topStages, " + "))
	}

	// 主因 3：重复检查或 Skill 提示
	if len(r.RepeatedChecks) > 0 && r.RepeatedChecks[0].ExtraCount >= 2 {
		rc := r.RepeatedChecks[0]
		parts = append(parts, fmt.Sprintf("重复 %s %d 次", parser.CheckKindLabel(rc.Target), rc.Count))
	} else if len(r.SkillHits) > 0 {
		names := make([]string, 0, len(r.SkillHits))
		for i := 0; i < len(r.SkillHits) && i < 2; i++ {
			names = append(names, r.SkillHits[i].Name)
		}
		parts = append(parts, "触发 Skill: "+strings.Join(names, ", "))
	}

	return strings.Join(parts, "；") + "。"
}

// BuildEfficiencyReport 跨会话汇总业务意图拆解、Skill 审计、重复浪费、长链轮次、体感等待与可执行建议。
func BuildEfficiencyReport(reports []*model.SessionReport) model.EfficiencyReport {
	var er model.EfficiencyReport
	if len(reports) == 0 {
		return er
	}

	stageMap := make(map[model.ToolIntent]*model.StageMetric)
	type skillAcc struct {
		item     model.SkillAuditItem
		agentSet map[model.AgentType]struct{}
	}
	skillMap := make(map[string]*skillAcc)
	checkMap := make(map[string]*model.CheckAuditItem)
	fileRepeatMap := make(map[string]*model.RepeatItem)

	type feelAcc struct {
		agent          model.AgentType
		model          string
		shortDurs      []int64
		shortSum       int64
		shortInvs      int
		longTurns      int
		totalInv       int
		totalLLMMs     int64
		totalOutputTok int64
	}
	feelMap := make(map[string]*feelAcc)

	var totalTurns, totalInv, maxInTurn, longTurns20, toolInvCount, singleToolInv int
	var stageTotalMs int64
	var longTurnList []model.LongTurnItem
	var totalWaitMs, totalDurationMs int64

	for _, r := range reports {
		if r == nil || len(r.Turns) == 0 {
			continue
		}
		totalDurationMs += r.TotalDurationMs
		totalWaitMs += r.WaitMs
		totalTurns += len(r.Turns)
		totalInv += r.RoundTrips.TotalInvocations
		if r.RoundTrips.MaxInTurn > maxInTurn {
			maxInTurn = r.RoundTrips.MaxInTurn
		}
		longTurns20 += r.RoundTrips.LongTurns20Plus

		// 汇总业务阶段
		for _, st := range r.StageBreakdown {
			dst, ok := stageMap[st.Intent]
			if !ok {
				dst = &model.StageMetric{Intent: st.Intent, Label: st.Label}
				stageMap[st.Intent] = dst
			}
			dst.Invocations += st.Invocations
			dst.ToolCalls += st.ToolCalls
			dst.LLMMs += st.LLMMs
			dst.ToolMs += st.ToolMs
			dst.TotalMs += st.TotalMs
			stageTotalMs += st.TotalMs
		}

		// 汇总 Skill 审计
		for _, sh := range r.SkillHits {
			sa, ok := skillMap[sh.Name]
			if !ok {
				sa = &skillAcc{
					item: model.SkillAuditItem{
						Name:          sh.Name,
						SampleSession: r.SessionID,
						SampleAgent:   r.Agent,
					},
					agentSet: make(map[model.AgentType]struct{}),
				}
				skillMap[sh.Name] = sa
			}
			sa.agentSet[r.Agent] = struct{}{}
			sa.item.Calls += sh.Count
			sa.item.Sessions++
			sa.item.TotalMs += sh.TotalMs
		}

		// 汇总重复读文件
		for _, rr := range r.RepeatedReads {
			er.TotalExtraReads += rr.ExtraCount
			er.ExtraReadMs += rr.ExtraMs
			dst, ok := fileRepeatMap[rr.Target]
			if !ok {
				cp := rr
				fileRepeatMap[rr.Target] = &cp
			} else {
				dst.Count += rr.Count
				dst.ExtraCount += rr.ExtraCount
				dst.ExtraMs += rr.ExtraMs
			}
		}

		// 按轮次汇总：检查审计、串行率、长链轮次、体感等待
		sessionCheckSeen := make(map[string]int)
		for _, t := range r.Turns {
			turnModel := r.Model
			turnToolInvs := 0
			turnSingleInvs := 0
			turnStageMs := make(map[model.ToolIntent]int64)

			for _, inv := range t.Invocations {
				if inv.Model != "" && inv.Model != "auto" && inv.Model != "<synthetic>" {
					turnModel = inv.Model
				}
				if len(inv.Tools) > 0 {
					toolInvCount++
					turnToolInvs++
					if len(inv.Tools) == 1 && !inv.Tools[0].IsBatched {
						singleToolInv++
						turnSingleInvs++
					}
				}

				intent := inv.PrimaryIntent
				if intent == "" {
					intent = parser.PrimaryInvocationIntent(inv.Tools)
				}
				turnStageMs[intent] += inv.LLMDurationMs + inv.ToolWallMs + inv.WaitMs

				shareLLM := inv.LLMDurationMs
				if len(inv.Tools) > 1 {
					shareLLM = inv.LLMDurationMs / int64(len(inv.Tools))
				}
				for _, span := range inv.Tools {
					if span.CheckKind != "" {
						sessionCheckSeen[span.CheckKind]++
						ca, ok := checkMap[span.CheckKind]
						if !ok {
							ca = &model.CheckAuditItem{
								Kind:  span.CheckKind,
								Label: parser.CheckKindLabel(span.CheckKind),
							}
							checkMap[span.CheckKind] = ca
						}
						ca.Calls++
						if sessionCheckSeen[span.CheckKind] > 1 {
							ca.ExtraCalls++
						}
						ca.TotalMs += shareLLM + span.DurationMs
						ca.ToolMs += span.DurationMs
					}
				}
			}

			// 体感等待聚合（按 Agent × Model）
			if turnModel != "" && turnModel != "<synthetic>" && t.TotalDurationMs > 0 {
				fk := string(r.Agent) + ":" + turnModel
				fa, ok := feelMap[fk]
				if !ok {
					fa = &feelAcc{agent: r.Agent, model: turnModel}
					feelMap[fk] = fa
				}
				if t.TotalDurationMs <= 180_000 {
					fa.shortDurs = append(fa.shortDurs, t.TotalDurationMs)
					fa.shortSum += t.TotalDurationMs
					fa.shortInvs += len(t.Invocations)
				} else {
					fa.longTurns++
				}
				for _, inv := range t.Invocations {
					fa.totalInv++
					fa.totalLLMMs += inv.LLMDurationMs
					fa.totalOutputTok += inv.OutputTokens
				}
			}

			// 记录慢轮次 / 长链轮次
			if t.TotalDurationMs >= 120_000 || len(t.Invocations) >= 15 {
				var topIntent model.ToolIntent
				var topMs int64
				for k, v := range turnStageMs {
					if v > topMs {
						topMs = v
						topIntent = k
					}
				}
				singleRate := 0.0
				if turnToolInvs > 0 {
					singleRate = float64(turnSingleInvs) * 100.0 / float64(turnToolInvs)
				}
				longTurnList = append(longTurnList, model.LongTurnItem{
					SessionID:      r.SessionID,
					Agent:          r.Agent,
					Repo:           r.Repo,
					TurnIndex:      t.Index,
					Invocations:    len(t.Invocations),
					SingleToolRate: singleRate,
					TotalMs:        t.TotalDurationMs,
					LLMMs:          t.LLMDurationMs,
					ToolMs:         t.ToolWallMs,
					WaitMs:         t.WaitMs,
					TopStage:       parser.IntentLabel(topIntent),
					PromptPreview:  t.PromptPreview,
				})
			}
		}
	}

	// 1. StageBreakdown
	for _, sm := range stageMap {
		if stageTotalMs > 0 {
			sm.SharePct = float64(sm.TotalMs) * 100.0 / float64(stageTotalMs)
		}
		er.StageBreakdown = append(er.StageBreakdown, *sm)
	}
	sort.Slice(er.StageBreakdown, func(i, j int) bool { return er.StageBreakdown[i].TotalMs > er.StageBreakdown[j].TotalMs })

	// 2. RoundTrips
	er.RoundTrips = model.RoundTripStats{
		TotalInvocations: totalInv,
		MaxInTurn:        maxInTurn,
		LongTurns20Plus:  longTurns20,
	}
	if totalTurns > 0 {
		er.RoundTrips.AvgPerTurn = float64(totalInv) / float64(totalTurns)
	}
	if toolInvCount > 0 {
		er.RoundTrips.SingleToolRate = float64(singleToolInv) * 100.0 / float64(toolInvCount)
	}

	// 3. SkillAudit
	for _, sa := range skillMap {
		if sa.item.Calls > 0 {
			sa.item.AvgMs = sa.item.TotalMs / int64(sa.item.Calls)
		}
		var ags []string
		for ag := range sa.agentSet {
			ags = append(ags, string(ag))
		}
		sort.Strings(ags)
		sa.item.Agents = strings.Join(ags, ",")
		er.SkillAudit = append(er.SkillAudit, sa.item)
	}
	sort.Slice(er.SkillAudit, func(i, j int) bool { return er.SkillAudit[i].TotalMs > er.SkillAudit[j].TotalMs })

	// 4. CheckAudit
	for _, ca := range checkMap {
		er.CheckAudit = append(er.CheckAudit, *ca)
	}
	sort.Slice(er.CheckAudit, func(i, j int) bool { return er.CheckAudit[i].TotalMs > er.CheckAudit[j].TotalMs })

	// 5. TopRepeatedFiles
	for _, rf := range fileRepeatMap {
		er.TopRepeatedFiles = append(er.TopRepeatedFiles, *rf)
	}
	sort.Slice(er.TopRepeatedFiles, func(i, j int) bool { return er.TopRepeatedFiles[i].ExtraMs > er.TopRepeatedFiles[j].ExtraMs })
	if len(er.TopRepeatedFiles) > 10 {
		er.TopRepeatedFiles = er.TopRepeatedFiles[:10]
	}

	// 6. LongTurns Top 12
	sort.Slice(longTurnList, func(i, j int) bool { return longTurnList[i].TotalMs > longTurnList[j].TotalMs })
	if len(longTurnList) > 12 {
		longTurnList = longTurnList[:12]
	}
	er.LongTurns = longTurnList

	// 7. FeelWait
	for _, fa := range feelMap {
		if len(fa.shortDurs)+fa.longTurns == 0 {
			continue
		}
		m := model.FeelWaitMetric{
			Agent:      fa.agent,
			Model:      fa.model,
			ShortTurns: len(fa.shortDurs),
			LongTurns:  fa.longTurns,
		}
		if len(fa.shortDurs) > 0 {
			m.ShortP50Ms = percentile(fa.shortDurs, 50)
			m.ShortAvgMs = fa.shortSum / int64(len(fa.shortDurs))
			m.AvgRoundTrips = float64(fa.shortInvs) / float64(len(fa.shortDurs))
		}
		if fa.totalInv > 0 {
			m.AvgInvMs = fa.totalLLMMs / int64(fa.totalInv)
		}
		if fa.totalLLMMs > 0 {
			m.TokensPerSec = float64(fa.totalOutputTok) / (float64(fa.totalLLMMs) / 1000.0)
		}
		er.FeelWait = append(er.FeelWait, m)
	}
	sort.Slice(er.FeelWait, func(i, j int) bool {
		return (er.FeelWait[i].ShortTurns + er.FeelWait[i].LongTurns) > (er.FeelWait[j].ShortTurns + er.FeelWait[j].LongTurns)
	})

	// 8. 动态生成可落地提效建议 ActionTips
	er.ActionTips = buildActionTips(er, totalTurns, totalDurationMs, totalWaitMs)
	return er
}

func buildActionTips(er model.EfficiencyReport, totalTurns int, totalMs, waitMs int64) []model.ActionTip {
	var tips []model.ActionTip

	// 建议 1：串行往返过多 + 并行度低
	if er.RoundTrips.AvgPerTurn >= 8 && er.RoundTrips.SingleToolRate >= 80 {
		tips = append(tips, model.ActionTip{
			Priority:    "P0",
			Title:       "压降单轮串行往返次数（最大提速杠杆）",
			Evidence:    fmt.Sprintf("当前均轮 %.1f 次 LLM 往返，单工具串行率 %.1f%%，超过 20 次往返的长链轮次有 %d 轮", er.RoundTrips.AvgPerTurn, er.RoundTrips.SingleToolRate, er.RoundTrips.LongTurns20Plus),
			Action:      "在项目/全局规则中要求“探索代码阶段单次并行读取多个文件”；大任务拆成“先出方案→再编码→再测试”短轮次，避免单轮 60+ 往返",
			EstSaveText: "预计单轮提速 30%~45%",
		})
	}

	// 建议 2：模型速度差异明显（快慢模型混搭）
	if len(er.FeelWait) >= 2 {
		var fastest, slowest *model.FeelWaitMetric
		for i := range er.FeelWait {
			m := &er.FeelWait[i]
			if m.ShortTurns < 3 || m.AvgInvMs <= 0 {
				continue
			}
			if fastest == nil || m.AvgInvMs < fastest.AvgInvMs {
				fastest = m
			}
			if slowest == nil || m.AvgInvMs > slowest.AvgInvMs {
				slowest = m
			}
		}
		if fastest != nil && slowest != nil && slowest.AvgInvMs > fastest.AvgInvMs*13/10 {
			tips = append(tips, model.ActionTip{
				Priority:    "P0",
				Title:       "日常查询/小改动切低思考档位或更快模型",
				Evidence:    fmt.Sprintf("%s (%s) 均次推理 %s (%.0f tok/s)，而 %s (%s) 仅需 %s (%.0f tok/s)", slowest.Model, slowest.Agent, fmtDur(slowest.AvgInvMs), slowest.TokensPerSec, fastest.Model, fastest.Agent, fmtDur(fastest.AvgInvMs), fastest.TokensPerSec),
				Action:      "常规代码查询、小修小补、单测补充用 medium 思考档位或更快模型；仅在复杂架构/疑难排查时切 high",
				EstSaveText: fmt.Sprintf("单次响应快 %.1fx", float64(slowest.AvgInvMs)/float64(maxInt64(fastest.AvgInvMs, 1))),
			})
		}
	}

	// 建议 3：主会话 sleep/wait 锁死等待
	if waitMs >= 10*60*1000 && totalMs > 0 {
		tips = append(tips, model.ActionTip{
			Priority:    "P1",
			Title:       "把部署/长等待从主会话剥离，不再干等 sleep",
			Evidence:    fmt.Sprintf("阻塞等待 (sleep / wait_agent / 提问) 累计占 %s (%.1f%%)", fmtDur(waitMs), float64(waitMs)*100/float64(totalMs)),
			Action:      "合并提测后“等 20 分钟再 curl 验证”这类操作改为定时任务或新开轻量会话，避免主会话带着大上下文原地 sleep",
			EstSaveText: fmt.Sprintf("直接释放 %s 干等时间", fmtDur(waitMs)),
		})
	}

	// 建议 4：重复探索读文件 / 重复检查
	if er.TotalExtraReads >= 10 && er.ExtraReadMs >= 3*60*1000 {
		topName := ""
		if len(er.TopRepeatedFiles) > 0 {
			topName = er.TopRepeatedFiles[0].Target
		}
		tips = append(tips, model.ActionTip{
			Priority:    "P1",
			Title:       "减少同一会话内重复读文件与重复巡检",
			Evidence:    fmt.Sprintf("同会话重复读同一文件 %d 次（约耗 %s，最高频如 %s）", er.TotalExtraReads, fmtDur(er.ExtraReadMs), topName),
			Action:      "将高频被反复查询的入口路径、接口契约和常用测试命令沉淀进项目 AGENTS.md，并在任务开头直接贴核心文件路径",
			EstSaveText: fmt.Sprintf("可省约 %s 重复探索", fmtDur(er.ExtraReadMs)),
		})
	}

	// 建议 5：如果确实存在高频 Skill 加载
	if len(er.SkillAudit) > 0 && er.SkillAudit[0].TotalMs >= 60*1000 {
		top := er.SkillAudit[0]
		tips = append(tips, model.ActionTip{
			Priority:    "P2",
			Title:       "核查高频触发的 Skill 是否存在误触发",
			Evidence:    fmt.Sprintf("最高频 Skill %q 触发 %d 次（涉及 %d 个会话，连带耗时 %s）", top.Name, top.Calls, top.Sessions, fmtDur(top.TotalMs)),
			Action:      "在下方 Skill 审计表点击示例会话核对是否必要，精简不常用 Skill 的触发词或设为按需显式调用",
			EstSaveText: fmt.Sprintf("可避免冗余加载 (%s)", fmtDur(top.TotalMs)),
		})
	}

	return tips
}
