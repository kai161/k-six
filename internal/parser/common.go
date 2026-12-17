package parser

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"agent-trace/internal/model"
	"agent-trace/internal/recorder"
	"agent-trace/internal/store"
)

// ParsedTranscript 是三端原生日志解析后的统一中间结构，供 analyzer 单独分析或与 Hook 事件融合。
type ParsedTranscript struct {
	// Agent 来源 Agent。
	Agent model.AgentType
	// SessionID 会话 ID。
	SessionID string
	// Path 日志文件路径。
	Path string
	// Cwd 检测到的工作目录。
	Cwd string
	// Repo 归一化后的项目/仓库名。
	Repo string
	// Model 主模型名。
	Model string
	// StartedAt 会话首条记录时间。
	StartedAt time.Time
	// LastActiveAt 会话末条记录时间。
	LastActiveAt time.Time
	// Turns 解析出的对话轮次列表。
	Turns []model.TurnMetrics
	// RepoHints 工具参数中出现过的仓库路径及次数，用于在 cwd 不可用（home/临时目录）时反推真实项目。
	RepoHints map[string]int
}

// AddRepoHint 从一段工具参数中提取所有仓库路径并计数。
func (pt *ParsedTranscript) AddRepoHint(text string) {
	for _, p := range FindRepoPaths(text) {
		if pt.RepoHints == nil {
			pt.RepoHints = make(map[string]int)
		}
		pt.RepoHints[p]++
	}
}

// ParseByAgent 按 Agent 类型分发到对应原生日志解析器。
func ParseByAgent(agent model.AgentType, sessionID, path string) (*ParsedTranscript, error) {
	switch agent {
	case model.AgentGemini:
		return ParseGeminiTranscript(sessionID, path)
	case model.AgentClaude:
		return ParseClaudeTranscript(sessionID, path)
	case model.AgentCodex:
		return ParseCodexTranscript(sessionID, path)
	default:
		return nil, errors.New("unsupported agent type")
	}
}

// ClassifyToolCategory 区分阻塞等待类工具与真实执行类工具。
func ClassifyToolCategory(name string) model.ToolCategory {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch lower {
	case "sleep", "wait", "wait_agent", "wait_for_user",
		"askuserquestion", "ask_question", "schedule":
		return model.ToolCatWait
	default:
		return model.ToolCatExec
	}
}

// ForEachJSONLine 使用大缓冲流式逐行读取 JSONL，支持单行超过数 MB 的大工具输出。
func ForEachJSONLine(path string, fn func(line []byte) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 128*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := trimBytes(line)
			if len(trimmed) > 0 {
				if cbErr := fn(trimmed); cbErr != nil {
					return cbErr
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}
	}
	return nil
}

func trimBytes(b []byte) []byte {
	start := 0
	for start < len(b) && (b[start] == ' ' || b[start] == '\t' || b[start] == '\r' || b[start] == '\n') {
		start++
	}
	end := len(b)
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t' || b[end-1] == '\r' || b[end-1] == '\n') {
		end--
	}
	return b[start:end]
}

// ParseTimeMs 解析 RFC3339 / RFC3339Nano 时间字符串为 Unix 毫秒时间戳。
func ParseTimeMs(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UnixMilli()
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UnixMilli()
	}
	return 0
}

// SummarizeMapArgs 从已反序列化的 map 中提取简短工具参数摘要。
func SummarizeMapArgs(m map[string]any) string {
	if len(m) == 0 {
		return ""
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return ""
	}
	return recorder.SummarizeArgs(raw)
}

// ComputeWallMs 计算一组可能并发重叠的时间区间的合并墙钟总耗时（毫秒）。
func ComputeWallMs(spans []model.ToolSpan) int64 {
	if len(spans) == 0 {
		return 0
	}
	type interval struct {
		start int64
		end   int64
	}
	ivs := make([]interval, 0, len(spans))
	for _, s := range spans {
		if s.StartMs > 0 && s.EndMs >= s.StartMs {
			ivs = append(ivs, interval{start: s.StartMs, end: s.EndMs})
		}
	}
	if len(ivs) == 0 {
		return 0
	}
	for i := 1; i < len(ivs); i++ {
		cur := ivs[i]
		j := i - 1
		for j >= 0 && ivs[j].start > cur.start {
			ivs[j+1] = ivs[j]
			j--
		}
		ivs[j+1] = cur
	}
	var total int64
	curStart, curEnd := ivs[0].start, ivs[0].end
	for _, iv := range ivs[1:] {
		if iv.start <= curEnd {
			if iv.end > curEnd {
				curEnd = iv.end
			}
		} else {
			total += curEnd - curStart
			curStart, curEnd = iv.start, iv.end
		}
	}
	total += curEnd - curStart
	return total
}

var (
	codeRepoPathRe = regexp.MustCompile(`/Users/[^/\s"']+/code/([^/\s"'.][^/\s"']*)`)
	orcaWorkPathRe = regexp.MustCompile(`/Users/[^/\s"']+/orca(?:-workspaces|/workspaces)/([^/\s"'.][^/\s"']*)`)
	// repoPathRe 匹配文本中的仓库根路径（~/code/<repo> 或 Orca worktree 目录），用于反推会话实际操作的项目。
	repoPathRe = regexp.MustCompile(`/Users/[^/\s"'\x60]+/(?:code|orca/workspaces|orca-workspaces)/[A-Za-z0-9_][A-Za-z0-9_.\-]*`)
)

// FindRepoPaths 返回文本中出现的所有仓库根路径（排除知识库仓库）。
func FindRepoPaths(text string) []string {
	if text == "" {
		return nil
	}
	var out []string
	for _, m := range repoPathRe.FindAllString(text, -1) {
		m = strings.TrimRight(m, ".")
		if strings.Contains(m, "work-agent-kb") {
			continue
		}
		out = append(out, m)
	}
	return out
}

// BestRepoHint 返回出现次数最多的仓库路径。
func BestRepoHint(hints map[string]int) string {
	best, bestN := "", 0
	for p, n := range hints {
		if n > bestN || (n == bestN && p < best) {
			best, bestN = p, n
		}
	}
	return best
}

// RefineRepo 在 repo 为 home/临时目录等噪声名时，尝试用会话内访问最多的仓库修正；修正不了则归入统一标签。
func RefineRepo(repo, cwd string, hints map[string]int) string {
	if !store.IsNoisyRepo(repo, cwd) {
		return repo
	}
	if best := BestRepoHint(hints); best != "" {
		if r := store.ResolveRepo(best); !store.IsNoisyRepo(r, best) {
			return r
		}
	}
	return store.NoisyRepoLabel(repo, cwd)
}

// InferCwdFromText 在缺少显式 cwd 的日志中（如旧 Gemini 对话），从文件路径里尝试推断项目目录。
func InferCwdFromText(text string) string {
	for _, re := range []*regexp.Regexp{codeRepoPathRe, orcaWorkPathRe} {
		m := re.FindStringSubmatch(text)
		if len(m) == 2 {
			repo := strings.TrimSuffix(m[1], "...")
			if repo != "" && !strings.HasPrefix(repo, "work-agent-kb") && !strings.Contains(repo, "...") {
				full := m[0]
				if strings.HasSuffix(full, "...") {
					full = strings.TrimSuffix(full, "...")
				}
				return full
			}
		}
	}
	return ""
}

// FinalizeTurn 计算单个 Turn 的五段耗时拆解（LLM / 真实工具 / 阻塞等待 / 审批 / 开销）与 Token 总计。
func FinalizeTurn(t *model.TurnMetrics) {
	var llmMs, toolWallMs, waitWallMs, toolSumMs, approvalMs int64
	var inTok, cacheReadTok, cacheWriteTok, outTok int64

	for i := range t.Invocations {
		inv := &t.Invocations[i]
		if inv.LLMDurationMs < 0 {
			inv.LLMDurationMs = 0
		}

		var waitSpans []model.ToolSpan
		var sum, appr int64
		for k := range inv.Tools {
			tool := &inv.Tools[k]
			if tool.Category == "" {
				tool.Category = ClassifyToolCategory(tool.Name)
			}
			if tool.Intent == "" {
				intent, skill, checkKind, target := ClassifyToolIntent(tool.Name, tool.ArgSummary)
				tool.Intent = intent
				if tool.SkillName == "" {
					tool.SkillName = skill
				}
				if tool.CheckKind == "" {
					tool.CheckKind = checkKind
				}
				if tool.TargetKey == "" {
					tool.TargetKey = target
				}
			}
			if tool.ApprovalMs > tool.DurationMs && tool.DurationMs > 0 {
				tool.ApprovalMs = tool.DurationMs
			}
			sum += tool.DurationMs
			appr += tool.ApprovalMs
			if tool.Category == model.ToolCatWait {
				waitSpans = append(waitSpans, *tool)
			}
		}
		inv.PrimaryIntent = PrimaryInvocationIntent(inv.Tools)

		totalSpanWall := ComputeWallMs(inv.Tools)
		if totalSpanWall == 0 && inv.ToolWallMs > 0 {
			totalSpanWall = inv.ToolWallMs
		}
		waitWall := ComputeWallMs(waitSpans)
		if waitWall > totalSpanWall {
			waitWall = totalSpanWall
		}
		if appr > totalSpanWall {
			appr = totalSpanWall
		}

		// 剩余部分归属真实工具执行墙钟，保证 execWall + waitWall + appr <= totalSpanWall
		execWall := totalSpanWall - waitWall - appr
		if execWall < 0 {
			execWall = 0
			if waitWall+appr > totalSpanWall {
				waitWall = totalSpanWall - appr
				if waitWall < 0 {
					waitWall = 0
				}
			}
		}

		inv.ToolWallMs = execWall
		inv.WaitMs = waitWall
		inv.ApprovalMs = appr
		inv.ToolSumMs = sum

		llmMs += inv.LLMDurationMs
		toolWallMs += execWall
		waitWallMs += waitWall
		toolSumMs += sum
		approvalMs += appr

		inTok += inv.InputTokens
		cacheReadTok += inv.CacheReadTokens
		cacheWriteTok += inv.CacheWriteTokens
		outTok += inv.OutputTokens

		if t.StartMs == 0 || (inv.StartMs > 0 && inv.StartMs < t.StartMs) {
			t.StartMs = inv.StartMs
		}
		if inv.EndMs > t.EndMs {
			t.EndMs = inv.EndMs
		}
	}

	t.LLMDurationMs = llmMs
	t.ToolWallMs = toolWallMs
	t.WaitMs = waitWallMs
	t.ToolSumMs = toolSumMs
	t.ApprovalMs = approvalMs
	t.TotalInputTokens = inTok
	t.TotalCacheReadTokens = cacheReadTok
	t.TotalCacheWriteTokens = cacheWriteTok
	t.TotalOutputTokens = outTok

	if t.EndMs >= t.StartMs && t.StartMs > 0 {
		t.TotalDurationMs = t.EndMs - t.StartMs
	} else {
		t.TotalDurationMs = llmMs + toolWallMs + waitWallMs + approvalMs
	}
	overhead := t.TotalDurationMs - llmMs - toolWallMs - waitWallMs - approvalMs
	if overhead < 0 {
		overhead = 0
	}
	t.OverheadMs = overhead
}

// FillRepoIfMissing 在缺少 Repo 时依据 Cwd 计算并回填，噪声目录用参数中的仓库路径修正。
func FillRepoIfMissing(pt *ParsedTranscript) {
	if pt.Repo == "" {
		pt.Repo = store.ResolveRepo(pt.Cwd)
	}
	pt.Repo = RefineRepo(pt.Repo, pt.Cwd, pt.RepoHints)
}
