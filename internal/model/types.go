package model

import "time"

// AgentType 表示被监控的 AI Agent 类型。
type AgentType string

const (
	// AgentGemini 表示 Google Antigravity (App / CLI / IDE)。
	AgentGemini AgentType = "gemini"
	// AgentClaude 表示 Claude Code。
	AgentClaude AgentType = "claude"
	// AgentCodex 表示 OpenAI Codex CLI / App。
	AgentCodex AgentType = "codex"
)

// SessionKind 表示会话来源类型，用于区分人工交互对话与自动化任务。
type SessionKind string

const (
	// KindInteractive 表示用户亲自发起的交互式对话。
	KindInteractive SessionKind = "interactive"
	// KindAutoReview 表示自动审批/自动 review 子会话（如 codex-auto-review）。
	KindAutoReview SessionKind = "auto-review"
	// KindWorkbench 表示工作台托管的自动执行轮次。
	KindWorkbench SessionKind = "workbench"
	// KindCron 表示定时巡检或自动化后台任务。
	KindCron SessionKind = "cron"
)

// ToolCategory 表示工具耗时的语义分类。
type ToolCategory string

const (
	// ToolCatExec 表示真实工具执行（命令、文件读写、搜索、MCP 等）。
	ToolCatExec ToolCategory = "exec"
	// ToolCatWait 表示阻塞等待类工具（sleep、wait、wait_agent、AskUserQuestion 等）。
	ToolCatWait ToolCategory = "wait"
)

// ToolIntent 表示单次工具调用背后的业务意图阶段，用于把 exec/Bash 黑盒翻译成可读动作。
type ToolIntent string

const (
	// IntentSkillLoad 触发并加载 Skill 说明文档。
	IntentSkillLoad ToolIntent = "skill_load"
	// IntentKBRules 读取知识库、全局规则、MEMORY.md / AGENTS.md。
	IntentKBRules ToolIntent = "kb_rules"
	// IntentExploreRead 读代码、目录浏览、grep/rg/find 搜索代码。
	IntentExploreRead ToolIntent = "explore_read"
	// IntentCodeEdit 编写、编辑或 patch 代码文件。
	IntentCodeEdit ToolIntent = "code_edit"
	// IntentTestCheck 单元测试、构建、lint 或 framework-v2 合规检查。
	IntentTestCheck ToolIntent = "test_check"
	// IntentGitOps Git 状态/差异检查、提交、合并或推送。
	IntentGitOps ToolIntent = "git_ops"
	// IntentQueryEnv 查询数据库、日志、Nacos、HTTP 接口或联网检索。
	IntentQueryEnv ToolIntent = "query_env"
	// IntentWait 阻塞等待（sleep / wait_agent / 提问等待）。
	IntentWait ToolIntent = "wait"
	// IntentDelegate 委派子 Agent / 工作流执行。
	IntentDelegate ToolIntent = "delegate"
	// IntentMeta 更新计划、进度、状态等元操作。
	IntentMeta ToolIntent = "meta"
	// IntentFinalAnswer 纯文本最终总结回复（无工具调用）。
	IntentFinalAnswer ToolIntent = "final_answer"
	// IntentOther 其他未归类的工具执行。
	IntentOther ToolIntent = "other"
)

// NormalizeAgent 将用户输入的 agent 名称归一化为标准 AgentType。
func NormalizeAgent(raw string) AgentType {
	switch raw {
	case "gemini", "agy", "antigravity":
		return AgentGemini
	case "claude", "claude-code":
		return AgentClaude
	case "codex", "codex-cli":
		return AgentCodex
	default:
		return AgentType(raw)
	}
}

// TraceEvent 表示 Hook 写入本地 JSONL 的统一毫秒级打点事件。
type TraceEvent struct {
	// TimestampMs 事件发生时的 Unix 毫秒时间戳。
	TimestampMs int64 `json:"tsMs"`
	// Agent 来源 Agent（gemini / claude / codex）。
	Agent AgentType `json:"agent"`
	// Event 标准化后的生命周期事件名。
	Event string `json:"event"`
	// RawEvent 原始 Hook 事件名，便于排错。
	RawEvent string `json:"rawEvent,omitempty"`
	// SessionID 会话唯一 ID。
	SessionID string `json:"sid"`
	// Model 使用的模型名。
	Model string `json:"model,omitempty"`
	// Cwd 当前工作目录。
	Cwd string `json:"cwd,omitempty"`
	// Repo 归一化后的项目/仓库名。
	Repo string `json:"repo,omitempty"`
	// TranscriptPath 关联的原生会话日志路径。
	TranscriptPath string `json:"transcript,omitempty"`
	// InvocationNum Gemini 轮内模型调用序号（从 0 开始）。
	InvocationNum *int `json:"inv,omitempty"`
	// StepIdx 工具对应的步骤序号。
	StepIdx *int `json:"stepIdx,omitempty"`
	// ToolID 单次工具调用 ID，用于配对 PreToolUse 与 PostToolUse。
	ToolID string `json:"toolId,omitempty"`
	// ToolName 工具名称。
	ToolName string `json:"tool,omitempty"`
	// ArgSummary 工具入参简短摘要。
	ArgSummary string `json:"arg,omitempty"`
	// Intent 触发工具的业务意图（由完整入参识别后落盘）。
	Intent ToolIntent `json:"intent,omitempty"`
	// SkillName 若触发了 Skill 则记录其名称。
	SkillName string `json:"skill,omitempty"`
	// CheckKind 若为检查/测试类则记录细分类（unit_test / build_lint / compliance / git_inspect）。
	CheckKind string `json:"checkKind,omitempty"`
	// TargetKey 读取或操作的目标文件/包标识，用于检测重复读或重复检查。
	TargetKey string `json:"targetKey,omitempty"`
	// Error 错误信息摘要。
	Error string `json:"err,omitempty"`
	// TerminationReason Stop 终止原因。
	TerminationReason string `json:"reason,omitempty"`
	// PromptPreview 用户输入简短预览。
	PromptPreview string `json:"prompt,omitempty"`
}

// ToolSpan 表示单次工具调用的时间区间、业务意图与状态。
type ToolSpan struct {
	// ToolID 工具调用唯一 ID。
	ToolID string `json:"toolId,omitempty"`
	// Name 工具名称。
	Name string `json:"name"`
	// Category 工具语义分类（exec 或 wait）。
	Category ToolCategory `json:"category,omitempty"`
	// Intent 业务意图分类（skill_load / kb_rules / explore_read / code_edit / test_check / git_ops / query_env / wait / other）。
	Intent ToolIntent `json:"intent,omitempty"`
	// SkillName 识别到的 Skill 名称。
	SkillName string `json:"skillName,omitempty"`
	// CheckKind 识别到的检查子类型（unit_test / build_lint / compliance / git_inspect）。
	CheckKind string `json:"checkKind,omitempty"`
	// TargetKey 读取或检查的目标标识（用于检测同一会话内重复操作）。
	TargetKey string `json:"targetKey,omitempty"`
	// ArgSummary 入参简短摘要。
	ArgSummary string `json:"argSummary,omitempty"`
	// StartMs 工具开始时间（Unix 毫秒）。
	StartMs int64 `json:"startMs"`
	// EndMs 工具结束时间（Unix 毫秒）。
	EndMs int64 `json:"endMs"`
	// DurationMs 工具总耗时（毫秒）。
	DurationMs int64 `json:"durationMs"`
	// ReportedExecMs 工具输出中自报的真实执行耗时（如 Codex "Wall time X.X seconds"）。
	ReportedExecMs int64 `json:"reportedExecMs,omitempty"`
	// ApprovalMs 该工具触发审批等待的耗时（毫秒）。
	ApprovalMs int64 `json:"approvalMs,omitempty"`
	// HadApproval 是否经历过权限审批。
	HadApproval bool `json:"hadApproval,omitempty"`
	// IsBatched 标识单次工具调用内部是否已经批处理/并行了多个子操作（如 Codex exec 内 Promise.all 或多文件合并读取）。
	IsBatched bool `json:"isBatched,omitempty"`
	// Error 工具执行错误信息。
	Error string `json:"error,omitempty"`
}

// InvocationMetrics 表示单次模型推理及其紧随的工具批次指标。
type InvocationMetrics struct {
	// Index 轮内第几次模型调用（从 0 开始）。
	Index int `json:"index"`
	// Model 模型名称。
	Model string `json:"model,omitempty"`
	// PrimaryIntent 本次模型调用批次的主业务意图。
	PrimaryIntent ToolIntent `json:"primaryIntent,omitempty"`
	// StartMs 模型调用开始时间（Unix 毫秒）。
	StartMs int64 `json:"startMs"`
	// LLMEndMs 模型返回时间（Unix 毫秒）。
	LLMEndMs int64 `json:"llmEndMs"`
	// EndMs 本次调用及关联工具全部完成的时间（Unix 毫秒）。
	EndMs int64 `json:"endMs"`
	// LLMDurationMs 模型推理（Thinking/生成）耗时（毫秒）。
	LLMDurationMs int64 `json:"llmDurationMs"`
	// ToolWallMs 真实工具执行合并重叠区间后的墙钟耗时（不含纯审批与阻塞等待，毫秒）。
	ToolWallMs int64 `json:"toolWallMs"`
	// WaitMs 阻塞等待类工具的墙钟耗时（毫秒）。
	WaitMs int64 `json:"waitMs,omitempty"`
	// ToolSumMs 批次内所有工具耗时的累加值（毫秒）。
	ToolSumMs int64 `json:"toolSumMs"`
	// ApprovalMs 本批次工具中归属审批等待的耗时（毫秒）。
	ApprovalMs int64 `json:"approvalMs,omitempty"`
	// InputTokens 非缓存输入 token 数。
	InputTokens int64 `json:"inputTokens,omitempty"`
	// CacheReadTokens 命中缓存的输入 token 数。
	CacheReadTokens int64 `json:"cacheReadTokens,omitempty"`
	// CacheWriteTokens 写入缓存的输入 token 数。
	CacheWriteTokens int64 `json:"cacheWriteTokens,omitempty"`
	// OutputTokens 输出 token 数。
	OutputTokens int64 `json:"outputTokens,omitempty"`
	// ReasoningTokens 推理/思考输出 token 数。
	ReasoningTokens int64 `json:"reasoningTokens,omitempty"`
	// Tools 本次模型调用触发的工具明细。
	Tools []ToolSpan `json:"tools,omitempty"`
}

// TurnMetrics 表示一轮完整对话（用户提问 -> Agent 回复完成）的耗时拆解。
type TurnMetrics struct {
	// Index 会话内轮次编号（从 1 开始）。
	Index int `json:"index"`
	// PromptPreview 用户提问摘要。
	PromptPreview string `json:"promptPreview,omitempty"`
	// StartMs 本轮开始时间（Unix 毫秒）。
	StartMs int64 `json:"startMs"`
	// EndMs 本轮结束时间（Unix 毫秒）。
	EndMs int64 `json:"endMs"`
	// TotalDurationMs 本轮总墙钟耗时（毫秒）。
	TotalDurationMs int64 `json:"totalDurationMs"`
	// LLMDurationMs 本轮模型推理总耗时（毫秒）。
	LLMDurationMs int64 `json:"llmDurationMs"`
	// ToolWallMs 本轮真实工具执行墙钟耗时（毫秒）。
	ToolWallMs int64 `json:"toolWallMs"`
	// WaitMs 本轮阻塞等待墙钟耗时（毫秒）。
	WaitMs int64 `json:"waitMs"`
	// ToolSumMs 本轮工具累计耗时（毫秒）。
	ToolSumMs int64 `json:"toolSumMs"`
	// ApprovalMs 本轮人工/飞书审批等待总耗时（毫秒）。
	ApprovalMs int64 `json:"approvalMs"`
	// OverheadMs 框架/Hook/调度等其他开销（毫秒）。
	OverheadMs int64 `json:"overheadMs"`
	// TerminationReason 本轮终止原因。
	TerminationReason string `json:"terminationReason,omitempty"`
	// Invocations 轮内每次模型调用与工具批次明细。
	Invocations []InvocationMetrics `json:"invocations"`
	// TotalInputTokens 本轮非缓存输入 token 总计。
	TotalInputTokens int64 `json:"totalInputTokens,omitempty"`
	// TotalCacheReadTokens 本轮缓存命中 token 总计。
	TotalCacheReadTokens int64 `json:"totalCacheReadTokens,omitempty"`
	// TotalCacheWriteTokens 本轮缓存写入 token 总计。
	TotalCacheWriteTokens int64 `json:"totalCacheWriteTokens,omitempty"`
	// TotalOutputTokens 本轮输出 token 总计。
	TotalOutputTokens int64 `json:"totalOutputTokens,omitempty"`
	// Unfinished 标记本轮是否未正常闭合。
	Unfinished bool `json:"unfinished,omitempty"`
}

// StageMetric 表示按业务意图阶段汇总的耗时统计（连带对应 LLM 推理 + 工具耗时）。
type StageMetric struct {
	// Intent 意图枚举值。
	Intent ToolIntent `json:"intent"`
	// Label 中文展示名称。
	Label string `json:"label"`
	// Invocations 涉及的模型往返次数。
	Invocations int `json:"invocations"`
	// ToolCalls 涉及的工具调用次数。
	ToolCalls int `json:"toolCalls"`
	// LLMMs 该阶段消耗的 LLM 推理耗时（毫秒）。
	LLMMs int64 `json:"llmMs"`
	// ToolMs 该阶段消耗的工具/等待耗时（毫秒）。
	ToolMs int64 `json:"toolMs"`
	// TotalMs 该阶段总耗时（LLMMs + ToolMs，毫秒）。
	TotalMs int64 `json:"totalMs"`
	// SharePct 占全部阶段耗时的百分比（0-100）。
	SharePct float64 `json:"sharePct"`
}

// RoundTripStats 表示会话或全局的 LLM 串行往返特征。
type RoundTripStats struct {
	// TotalInvocations 总 LLM 往返次数。
	TotalInvocations int `json:"totalInvocations"`
	// AvgPerTurn 平均每轮往返次数。
	AvgPerTurn float64 `json:"avgPerTurn"`
	// MaxInTurn 单轮最高往返次数。
	MaxInTurn int `json:"maxInTurn"`
	// SingleToolRate 仅调用单个工具的串行批次占比（0-100）。
	SingleToolRate float64 `json:"singleToolRate"`
	// LongTurns20Plus 超过 20 次往返的长链轮次数。
	LongTurns20Plus int `json:"longTurns20Plus"`
}

// SkillUsage 表示单次会话内某个 Skill 的触发统计。
type SkillUsage struct {
	// Name Skill 名称。
	Name string `json:"name"`
	// Count 触发读取次数。
	Count int `json:"count"`
	// TotalMs 连带 LLM 推理与读取总耗时（毫秒）。
	TotalMs int64 `json:"totalMs"`
}

// RepeatItem 表示同一会话内重复读同一文件或重复跑同类检查的记录。
type RepeatItem struct {
	// Target 目标文件名或检查类型。
	Target string `json:"target"`
	// Count 累计出现次数。
	Count int `json:"count"`
	// ExtraCount 超出第 1 次的重复次数。
	ExtraCount int `json:"extraCount"`
	// ExtraMs 重复部分连带耗时估计（毫秒）。
	ExtraMs int64 `json:"extraMs"`
	// SampleSession 典型会话 ID。
	SampleSession string `json:"sampleSession,omitempty"`
	// SampleAgent 典型会话所属 Agent。
	SampleAgent AgentType `json:"sampleAgent,omitempty"`
}

// Insight 表示自动慢因诊断生成的一条可行动洞察。
type Insight struct {
	// Level 严重等级：warn（显著瓶颈）/ info（值得关注）/ tip（优化建议）。
	Level string `json:"level"`
	// Code 诊断类别码。
	Code string `json:"code"`
	// Title 简短标题。
	Title string `json:"title"`
	// Detail 带量化数据的详细说明。
	Detail string `json:"detail"`
	// ImpactMs 该项影响的耗时估计（毫秒），用于排序。
	ImpactMs int64 `json:"impactMs,omitempty"`
}

// ToolAggregate 表示按工具名称聚合的耗时排行项。
type ToolAggregate struct {
	// Name 工具名称。
	Name string `json:"name"`
	// Category 工具语义分类（exec 或 wait）。
	Category ToolCategory `json:"category,omitempty"`
	// Agents 来源端列表（逗号拼接）。
	Agents string `json:"agents,omitempty"`
	// Count 调用次数。
	Count int `json:"count"`
	// ErrorCount 失败次数。
	ErrorCount int `json:"errorCount"`
	// TotalMs 累计耗时（毫秒）。
	TotalMs int64 `json:"totalMs"`
	// AvgMs 平均耗时（毫秒）。
	AvgMs int64 `json:"avgMs"`
	// MaxMs 最慢单次耗时（毫秒）。
	MaxMs int64 `json:"maxMs"`
	// SlowestArg 最慢那次的参数预览。
	SlowestArg string `json:"slowestArg,omitempty"`
}

// SessionReport 表示单个会话的完整分析报告。
type SessionReport struct {
	// SessionID 会话唯一 ID。
	SessionID string `json:"sessionId"`
	// Agent 来源 Agent。
	Agent AgentType `json:"agent"`
	// Kind 会话来源分类（interactive / auto-review / workbench / cron）。
	Kind SessionKind `json:"kind"`
	// DataSource 数据来源：hook+transcript、hook-only 或 transcript-only。
	DataSource string `json:"dataSource"`
	// Repo 所属项目/仓库名。
	Repo string `json:"repo"`
	// Cwd 原始工作目录。
	Cwd string `json:"cwd,omitempty"`
	// TranscriptPath 关联的 transcript 文件路径。
	TranscriptPath string `json:"transcriptPath,omitempty"`
	// HookFilePath 关联的 hook 事件文件路径。
	HookFilePath string `json:"hookFilePath,omitempty"`
	// Model 主要使用的模型名。
	Model string `json:"model,omitempty"`
	// StartedAt 会话开始时间。
	StartedAt time.Time `json:"startedAt"`
	// LastActiveAt 会话最近活跃时间。
	LastActiveAt time.Time `json:"lastActiveAt"`
	// FirstPrompt 首条用户提问摘要。
	FirstPrompt string `json:"firstPrompt,omitempty"`
	// TotalDurationMs 所有轮次累计总耗时（毫秒）。
	TotalDurationMs int64 `json:"totalDurationMs"`
	// LLMDurationMs 模型推理总耗时（毫秒）。
	LLMDurationMs int64 `json:"llmDurationMs"`
	// ToolWallMs 真实工具执行墙钟总耗时（毫秒）。
	ToolWallMs int64 `json:"toolWallMs"`
	// WaitMs 阻塞等待总耗时（毫秒）。
	WaitMs int64 `json:"waitMs"`
	// ApprovalMs 审批等待总耗时（毫秒）。
	ApprovalMs int64 `json:"approvalMs"`
	// OverheadMs 框架/Hook/调度总开销（毫秒）。
	OverheadMs int64 `json:"overheadMs"`
	// TotalInputTokens 总非缓存输入 token。
	TotalInputTokens int64 `json:"totalInputTokens"`
	// TotalCacheReadTokens 总缓存读取 token。
	TotalCacheReadTokens int64 `json:"totalCacheReadTokens"`
	// TotalCacheWriteTokens 总缓存写入 token。
	TotalCacheWriteTokens int64 `json:"totalCacheWriteTokens"`
	// TotalOutputTokens 总输出 token。
	TotalOutputTokens int64 `json:"totalOutputTokens"`
	// CacheHitRate 缓存命中率（0-100）。
	CacheHitRate float64 `json:"cacheHitRate"`
	// Turns 轮次明细列表。
	Turns []TurnMetrics `json:"turns"`
	// ToolStats 会话内按工具聚合统计。
	ToolStats []ToolAggregate `json:"toolStats"`
	// StageBreakdown 本会话按业务意图拆解的耗时构成。
	StageBreakdown []StageMetric `json:"stageBreakdown,omitempty"`
	// RoundTrips 本会话 LLM 往返与串行率统计。
	RoundTrips RoundTripStats `json:"roundTrips"`
	// SkillHits 本会话触发的 Skill 列表。
	SkillHits []SkillUsage `json:"skillHits,omitempty"`
	// RepeatedReads 同会话重复读取同一文件的记录。
	RepeatedReads []RepeatItem `json:"repeatedReads,omitempty"`
	// RepeatedChecks 同会话重复执行检查/测试的记录。
	RepeatedChecks []RepeatItem `json:"repeatedChecks,omitempty"`
	// Verdict 一句话慢因诊断结论。
	Verdict string `json:"verdict,omitempty"`
	// Insights 自动识别的慢因诊断列表。
	Insights []Insight `json:"insights,omitempty"`
}

// SessionListItem 表示列表页展示的轻量会话摘要。
type SessionListItem struct {
	// SessionID 会话 ID。
	SessionID string `json:"sessionId"`
	// Agent Agent 类型。
	Agent AgentType `json:"agent"`
	// Kind 会话来源分类。
	Kind SessionKind `json:"kind"`
	// DataSource 数据来源。
	DataSource string `json:"dataSource"`
	// Repo 所属项目/仓库名。
	Repo string `json:"repo"`
	// Cwd 工作目录。
	Cwd string `json:"cwd,omitempty"`
	// Model 模型名称。
	Model string `json:"model,omitempty"`
	// StartedAt 开始时间。
	StartedAt time.Time `json:"startedAt"`
	// LastActiveAt 最近活跃时间。
	LastActiveAt time.Time `json:"lastActiveAt"`
	// TurnCount 轮次数。
	TurnCount int `json:"turnCount"`
	// TotalInvocations 总往返次数。
	TotalInvocations int `json:"totalInvocations"`
	// TotalDurationMs 总耗时（毫秒）。
	TotalDurationMs int64 `json:"totalDurationMs"`
	// LLMDurationMs LLM 耗时（毫秒）。
	LLMDurationMs int64 `json:"llmDurationMs"`
	// ToolWallMs 真实工具执行耗时（毫秒）。
	ToolWallMs int64 `json:"toolWallMs"`
	// WaitMs 阻塞等待耗时（毫秒）。
	WaitMs int64 `json:"waitMs"`
	// ApprovalMs 审批等待耗时（毫秒）。
	ApprovalMs int64 `json:"approvalMs"`
	// CacheHitRate 缓存命中率（0-100）。
	CacheHitRate float64 `json:"cacheHitRate"`
	// FirstPrompt 首条提问摘要。
	FirstPrompt string `json:"firstPrompt,omitempty"`
	// Verdict 一句话慢因摘要。
	Verdict string `json:"verdict,omitempty"`
}

// SkillAuditItem 表示跨会话的 Skill 触发审计记录。
type SkillAuditItem struct {
	// Name Skill 名称。
	Name string `json:"name"`
	// Calls 触发次数。
	Calls int `json:"calls"`
	// Sessions 涉及会话数。
	Sessions int `json:"sessions"`
	// TotalMs 连带 LLM 与读取总耗时（毫秒）。
	TotalMs int64 `json:"totalMs"`
	// AvgMs 平均每次触发耗时（毫秒）。
	AvgMs int64 `json:"avgMs"`
	// Agents 触发端列表。
	Agents string `json:"agents"`
	// SampleSession 最近触发的会话 ID（用于一键跳转核对）。
	SampleSession string `json:"sampleSession,omitempty"`
	// SampleAgent 最近触发的会话端。
	SampleAgent AgentType `json:"sampleAgent,omitempty"`
}

// CheckAuditItem 表示测试、构建、合规检查、Git 巡检的审计项。
type CheckAuditItem struct {
	// Kind 检查类型码（unit_test / build_lint / compliance / git_inspect）。
	Kind string `json:"kind"`
	// Label 中文名称。
	Label string `json:"label"`
	// Calls 总执行次数。
	Calls int `json:"calls"`
	// ExtraCalls 同一会话内重复执行的次数。
	ExtraCalls int `json:"extraCalls"`
	// TotalMs 连带 LLM 推理与执行总耗时（毫秒）。
	TotalMs int64 `json:"totalMs"`
	// ToolMs 纯工具执行耗时（毫秒）。
	ToolMs int64 `json:"toolMs"`
}

// LongTurnItem 表示往返次数多或耗时极长的慢轮次，便于点开解剖。
type LongTurnItem struct {
	// SessionID 所属会话 ID。
	SessionID string `json:"sessionId"`
	// Agent 所属端。
	Agent AgentType `json:"agent"`
	// Repo 所属项目。
	Repo string `json:"repo"`
	// TurnIndex 轮次号。
	TurnIndex int `json:"turnIndex"`
	// Invocations 往返次数。
	Invocations int `json:"invocations"`
	// SingleToolRate 串行率（0-100）。
	SingleToolRate float64 `json:"singleToolRate"`
	// TotalMs 本轮总耗时（毫秒）。
	TotalMs int64 `json:"totalMs"`
	// LLMMs LLM 耗时（毫秒）。
	LLMMs int64 `json:"llmMs"`
	// ToolMs 真实工具耗时（毫秒）。
	ToolMs int64 `json:"toolMs"`
	// WaitMs 阻塞等待耗时（毫秒）。
	WaitMs int64 `json:"waitMs"`
	// TopStage 本轮最耗时业务阶段中文名。
	TopStage string `json:"topStage"`
	// PromptPreview 用户输入摘要。
	PromptPreview string `json:"promptPreview"`
}

// FeelWaitMetric 表示“敲一次回车平均要等多久”的体感等待指标（按端×模型）。
type FeelWaitMetric struct {
	// Agent 来源端。
	Agent AgentType `json:"agent"`
	// Model 模型名。
	Model string `json:"model"`
	// ShortTurns 3 分钟以内的常规交互轮次数。
	ShortTurns int `json:"shortTurns"`
	// LongTurns 超过 3 分钟的长托管轮次数。
	LongTurns int `json:"longTurns"`
	// ShortP50Ms 常规交互单轮 P50 等待时间（毫秒）。
	ShortP50Ms int64 `json:"shortP50Ms"`
	// ShortAvgMs 常规交互单轮平均等待时间（毫秒）。
	ShortAvgMs int64 `json:"shortAvgMs"`
	// AvgInvMs 单次 LLM 思考平均等待时间（毫秒）。
	AvgInvMs int64 `json:"avgInvMs"`
	// AvgRoundTrips 常规交互平均往返次数。
	AvgRoundTrips float64 `json:"avgRoundTrips"`
	// TokensPerSec 平均输出吞吐（tok/s）。
	TokensPerSec float64 `json:"tokensPerSec"`
}

// ActionTip 表示面向提效的可落地优化建议。
type ActionTip struct {
	// Priority 优先级：P0 / P1 / P2。
	Priority string `json:"priority"`
	// Title 建议标题。
	Title string `json:"title"`
	// Evidence 基于本机实测数据的依据。
	Evidence string `json:"evidence"`
	// Action 具体怎么改配置或用法。
	Action string `json:"action"`
	// EstSaveText 预期提速效果描述。
	EstSaveText string `json:"estSaveText"`
}

// EfficiencyReport 汇总提效诊断专页所需的全部业务意图、浪费审计与体感等待数据。
type EfficiencyReport struct {
	// StageBreakdown 全局 8 类业务意图耗时拆解。
	StageBreakdown []StageMetric `json:"stageBreakdown"`
	// RoundTrips 全局 LLM 往返与串行率。
	RoundTrips RoundTripStats `json:"roundTrips"`
	// SkillAudit Skill 触发审计排行。
	SkillAudit []SkillAuditItem `json:"skillAudit"`
	// CheckAudit 测试/构建/合规/Git 检查统计。
	CheckAudit []CheckAuditItem `json:"checkAudit"`
	// TopRepeatedFiles 同一会话内反复读取最多次的文件 Top 10。
	TopRepeatedFiles []RepeatItem `json:"topRepeatedFiles"`
	// TotalExtraReads 重复读文件累计多余次数。
	TotalExtraReads int `json:"totalExtraReads"`
	// ExtraReadMs 重复读文件估计浪费耗时（毫秒）。
	ExtraReadMs int64 `json:"extraReadMs"`
	// LongTurns 最慢/最长链的 Top 12 轮次。
	LongTurns []LongTurnItem `json:"longTurns"`
	// FeelWait 按端×模型对比“敲回车等多久”。
	FeelWait []FeelWaitMetric `json:"feelWait"`
	// ActionTips 动态生成的量化提效行动清单。
	ActionTips []ActionTip `json:"actionTips"`
}

// AgentSummary 表示按 Agent 聚合的汇总指标。
type AgentSummary struct {
	// Agent Agent 类型。
	Agent AgentType `json:"agent"`
	// SessionCount 会话数。
	SessionCount int `json:"sessionCount"`
	// TurnCount 轮次数。
	TurnCount int `json:"turnCount"`
	// TotalDurationMs 总耗时（毫秒）。
	TotalDurationMs int64 `json:"totalDurationMs"`
	// LLMDurationMs LLM 总耗时（毫秒）。
	LLMDurationMs int64 `json:"llmDurationMs"`
	// ToolWallMs 真实工具总耗时（毫秒）。
	ToolWallMs int64 `json:"toolWallMs"`
	// WaitMs 阻塞等待总耗时（毫秒）。
	WaitMs int64 `json:"waitMs"`
	// ApprovalMs 审批总耗时（毫秒）。
	ApprovalMs int64 `json:"approvalMs"`
	// OverheadMs 其他开销总耗时（毫秒）。
	OverheadMs int64 `json:"overheadMs"`
	// TurnP50Ms 单轮 P50 耗时（毫秒）。
	TurnP50Ms int64 `json:"turnP50Ms"`
	// TurnP95Ms 单轮 P95 耗时（毫秒）。
	TurnP95Ms int64 `json:"turnP95Ms"`
	// CacheHitRate 缓存命中率（0-100）。
	CacheHitRate float64 `json:"cacheHitRate"`
}

// RepoSummary 表示按项目目录/仓库聚合的汇总指标。
type RepoSummary struct {
	// Repo 项目/仓库名。
	Repo string `json:"repo"`
	// Agents 该项目下使用过的 Agent 列表。
	Agents []AgentType `json:"agents"`
	// SessionCount 会话数。
	SessionCount int `json:"sessionCount"`
	// TurnCount 轮次数。
	TurnCount int `json:"turnCount"`
	// TotalDurationMs 总耗时（毫秒）。
	TotalDurationMs int64 `json:"totalDurationMs"`
	// AvgTurnMs 平均单轮耗时（毫秒）。
	AvgTurnMs int64 `json:"avgTurnMs"`
	// TurnP50Ms 单轮 P50 耗时（毫秒）。
	TurnP50Ms int64 `json:"turnP50Ms"`
	// TurnP95Ms 单轮 P95 耗时（毫秒）。
	TurnP95Ms int64 `json:"turnP95Ms"`
	// LLMDurationMs LLM 总耗时（毫秒）。
	LLMDurationMs int64 `json:"llmDurationMs"`
	// ToolWallMs 真实工具总耗时（毫秒）。
	ToolWallMs int64 `json:"toolWallMs"`
	// WaitMs 阻塞等待总耗时（毫秒）。
	WaitMs int64 `json:"waitMs"`
	// ApprovalMs 审批总耗时（毫秒）。
	ApprovalMs int64 `json:"approvalMs"`
	// OverheadMs 其他开销总耗时（毫秒）。
	OverheadMs int64 `json:"overheadMs"`
	// TotalInputTokens 总非缓存输入 token。
	TotalInputTokens int64 `json:"totalInputTokens"`
	// TotalCacheReadTokens 总缓存读取 token。
	TotalCacheReadTokens int64 `json:"totalCacheReadTokens"`
	// TotalOutputTokens 总输出 token。
	TotalOutputTokens int64 `json:"totalOutputTokens"`
	// CacheHitRate 缓存命中率（0-100）。
	CacheHitRate float64 `json:"cacheHitRate"`
}

// ModelSummary 表示按模型聚合的性能统计。
type ModelSummary struct {
	// Model 模型名称。
	Model string `json:"model"`
	// Agent 所属 Agent。
	Agent AgentType `json:"agent"`
	// Invocations 调用次数。
	Invocations int `json:"invocations"`
	// TotalLLMMs 累计推理耗时（毫秒）。
	TotalLLMMs int64 `json:"totalLlmMs"`
	// AvgLLMMs 平均推理耗时（毫秒）。
	AvgLLMMs int64 `json:"avgLlmMs"`
	// TotalOutputTokens 累计输出 token。
	TotalOutputTokens int64 `json:"totalOutputTokens"`
	// AvgTokensPerSec 平均输出速率（tokens/s）。
	AvgTokensPerSec float64 `json:"avgTokensPerSec"`
	// CacheHitRate 缓存命中率（0-100）。
	CacheHitRate float64 `json:"cacheHitRate"`
}

// CacheStats 记录增量缓存的命中与加载耗时情况。
type CacheStats struct {
	// Hits 命中磁盘增量缓存的会话数。
	Hits int `json:"hits"`
	// Misses 本次增量重新解析的会话数。
	Misses int `json:"misses"`
	// LoadMs 本次加载总耗时（毫秒）。
	LoadMs int64 `json:"loadMs"`
}

// GlobalSummary 表示跨会话、跨端、跨项目的全局汇总看板数据。
type GlobalSummary struct {
	// Days 统计天数窗口。
	Days int `json:"days"`
	// AgentFilter 若按 Agent 筛选则记录值。
	AgentFilter string `json:"agentFilter,omitempty"`
	// RepoFilter 若按项目筛选则记录值。
	RepoFilter string `json:"repoFilter,omitempty"`
	// KindFilter 若按会话类型筛选则记录值。
	KindFilter string `json:"kindFilter,omitempty"`
	// KindCounts 统计窗口内各类型会话的数量分布。
	KindCounts map[SessionKind]int `json:"kindCounts,omitempty"`
	// SessionCount 会话总数。
	SessionCount int `json:"sessionCount"`
	// TurnCount 轮次总数。
	TurnCount int `json:"turnCount"`
	// TotalDurationMs 总耗时（毫秒）。
	TotalDurationMs int64 `json:"totalDurationMs"`
	// LLMDurationMs LLM 总耗时（毫秒）。
	LLMDurationMs int64 `json:"llmDurationMs"`
	// ToolWallMs 真实工具墙钟总耗时（毫秒）。
	ToolWallMs int64 `json:"toolWallMs"`
	// WaitMs 阻塞等待总耗时（毫秒）。
	WaitMs int64 `json:"waitMs"`
	// ApprovalMs 审批总耗时（毫秒）。
	ApprovalMs int64 `json:"approvalMs"`
	// OverheadMs 其他开销总耗时（毫秒）。
	OverheadMs int64 `json:"overheadMs"`
	// TurnP50Ms 单轮 P50 耗时（毫秒）。
	TurnP50Ms int64 `json:"turnP50Ms"`
	// TurnP95Ms 单轮 P95 耗时（毫秒）。
	TurnP95Ms int64 `json:"turnP95Ms"`
	// TurnMaxMs 单轮最慢耗时（毫秒）。
	TurnMaxMs int64 `json:"turnMaxMs"`
	// CacheHitRate 全局缓存命中率（0-100）。
	CacheHitRate float64 `json:"cacheHitRate"`
	// Agents 按 Agent 维度对比。
	Agents []AgentSummary `json:"agents"`
	// Repos 按项目目录/仓库维度对比。
	Repos []RepoSummary `json:"repos"`
	// TopTools 最耗时工具排行。
	TopTools []ToolAggregate `json:"topTools"`
	// Models 按模型维度性能统计。
	Models []ModelSummary `json:"models"`
	// Efficiency 提效诊断与浪费审计报告。
	Efficiency EfficiencyReport `json:"efficiency"`
	// Insights 全局慢因诊断与优化建议。
	Insights []Insight `json:"insights,omitempty"`
}
