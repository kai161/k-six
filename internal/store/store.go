package store

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"agent-trace/internal/model"
)

// SessionSource 表示一次会话在磁盘上的定位信息（Hook 事件文件与原生 Transcript 可同时或单独存在）。
type SessionSource struct {
	// Agent 来源 Agent 类型。
	Agent model.AgentType
	// SessionID 会话唯一 ID。
	SessionID string
	// HookPath Hook 打点事件文件路径（可选）。
	HookPath string
	// TranscriptPath 原生 Transcript 日志路径（可选）。
	TranscriptPath string
	// ModTime 关联文件最近修改时间。
	ModTime time.Time
}

// AppendEvent 以原子追加方式向对应会话的 JSONL 写入一条打点事件。
func (c Config) AppendEvent(ev model.TraceEvent) error {
	dir := c.EventsDir(string(ev.Agent))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	line, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	line = append(line, '\n')

	path := c.EventFilePath(string(ev.Agent), ev.SessionID)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(line)
	return err
}

// ReadEvents 读取指定 Hook 事件文件的全部打点记录。
func ReadEvents(path string) ([]model.TraceEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var events []model.TraceEvent
	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				var ev model.TraceEvent
				if json.Unmarshal([]byte(trimmed), &ev) == nil && ev.TimestampMs > 0 {
					events = append(events, ev)
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return events, err
		}
	}
	return events, nil
}

// DiscoverSessions 扫描 Hook 打点目录与三端原生 Transcript 目录，合并去重后按最近活跃时间倒序返回。
func (c Config) DiscoverSessions(agentFilter model.AgentType, since time.Time) []SessionSource {
	index := make(map[string]*SessionSource)
	upsert := func(agent model.AgentType, sid, hookPath, transcriptPath string, mod time.Time) {
		if sid == "" {
			return
		}
		if agentFilter != "" && agent != agentFilter {
			return
		}
		key := string(agent) + ":" + sid
		src, ok := index[key]
		if !ok {
			src = &SessionSource{
				Agent:     agent,
				SessionID: sid,
				ModTime:   mod,
			}
			index[key] = src
		}
		if hookPath != "" {
			src.HookPath = hookPath
		}
		if transcriptPath != "" {
			src.TranscriptPath = transcriptPath
		}
		if mod.After(src.ModTime) {
			src.ModTime = mod
		}
	}

	// 1. 扫描 agent-trace 自身的 Hook 事件文件
	agents := []model.AgentType{model.AgentGemini, model.AgentClaude, model.AgentCodex}
	for _, ag := range agents {
		if agentFilter != "" && ag != agentFilter {
			continue
		}
		dir := c.EventsDir(string(ag))
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			sid := strings.TrimSuffix(e.Name(), ".jsonl")
			full := filepath.Join(dir, e.Name())
			upsert(ag, sid, full, "", info.ModTime())
		}
	}

	// 2. 扫描 Gemini (Antigravity) 原生 transcript.jsonl
	if agentFilter == "" || agentFilter == model.AgentGemini {
		for _, brainDir := range c.GeminiBrainDirs {
			entries, err := os.ReadDir(brainDir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if !e.IsDir() {
					continue
				}
				sid := e.Name()
				tp := filepath.Join(brainDir, sid, ".system_generated", "logs", "transcript.jsonl")
				info, err := os.Stat(tp)
				if err != nil || info.IsDir() {
					continue
				}
				upsert(model.AgentGemini, sid, "", tp, info.ModTime())
			}
		}
	}

	// 3. 扫描 Claude Code 原生 projects/*/*.jsonl
	if agentFilter == "" || agentFilter == model.AgentClaude {
		if projDirs, err := os.ReadDir(c.ClaudeProjectsDir); err == nil {
			for _, pd := range projDirs {
				if !pd.IsDir() {
					continue
				}
				pdir := filepath.Join(c.ClaudeProjectsDir, pd.Name())
				files, err := os.ReadDir(pdir)
				if err != nil {
					continue
				}
				for _, f := range files {
					if f.IsDir() || !strings.HasSuffix(f.Name(), ".jsonl") {
						continue
					}
					info, err := f.Info()
					if err != nil || info.Size() == 0 {
						continue
					}
					sid := strings.TrimSuffix(f.Name(), ".jsonl")
					upsert(model.AgentClaude, sid, "", filepath.Join(pdir, f.Name()), info.ModTime())
				}
			}
		}
	}

	// 4. 扫描 Codex 原生 sessions/YYYY/MM/DD/rollout-*.jsonl
	if agentFilter == "" || agentFilter == model.AgentCodex {
		_ = filepath.WalkDir(c.CodexSessionsDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			name := d.Name()
			if !strings.HasPrefix(name, "rollout-") || !strings.HasSuffix(name, ".jsonl") {
				return nil
			}
			info, statErr := d.Info()
			if statErr != nil || info.Size() == 0 {
				return nil
			}
			sid := extractCodexSessionID(name)
			if sid == "" {
				sid = strings.TrimSuffix(name, ".jsonl")
			}
			upsert(model.AgentCodex, sid, "", path, info.ModTime())
			return nil
		})
	}

	results := make([]SessionSource, 0, len(index))
	for _, src := range index {
		if !since.IsZero() && src.ModTime.Before(since) {
			continue
		}
		results = append(results, *src)
	}
	sort.Slice(results, func(i, j int) bool {
		return results[i].ModTime.After(results[j].ModTime)
	})
	return results
}

// FindSession 按完整 ID 或前缀匹配查找会话。
func (c Config) FindSession(agentFilter model.AgentType, idOrPrefix string) (*SessionSource, bool) {
	all := c.DiscoverSessions(agentFilter, time.Time{})
	for i := range all {
		if all[i].SessionID == idOrPrefix {
			return &all[i], true
		}
	}
	for i := range all {
		if strings.HasPrefix(all[i].SessionID, idOrPrefix) {
			return &all[i], true
		}
	}
	return nil, false
}

var uuidSuffixRe = regexp.MustCompile(`([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})\.jsonl$`)

// extractCodexSessionID 从 rollout-YYYY-MM-DDTHH-MM-SS-<uuid>.jsonl 文件名末尾提取 UUID。
func extractCodexSessionID(filename string) string {
	m := uuidSuffixRe.FindStringSubmatch(filename)
	if len(m) == 2 {
		return m[1]
	}
	return ""
}
