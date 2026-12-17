package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// Config 保存 agent-trace 的本地存储与三端原生日志根目录。
type Config struct {
	// DataDir agent-trace 自身的打点存储目录（默认 ~/.agent-trace）。
	DataDir string
	// HomeDir 当前用户主目录。
	HomeDir string
	// GeminiBrainDirs Antigravity (App/CLI/IDE) 的 brain 目录列表。
	GeminiBrainDirs []string
	// ClaudeProjectsDir Claude Code 会话日志目录（默认 ~/.claude/projects）。
	ClaudeProjectsDir string
	// CodexSessionsDir Codex CLI 会话日志目录（默认 ~/.codex/sessions）。
	CodexSessionsDir string
}

// RepoRules 表示 ~/.agent-trace/repos.json 的自定义仓库归并配置。
type RepoRules struct {
	// Exact 按解析后的目录名或原名精确映射，如 {"km-fast-1013-studyroom-account": "studyroom-account-manager"}。
	Exact map[string]string `json:"exact,omitempty"`
	// Prefix 按目录名前缀映射，如 {"req-": "workbench"}。
	Prefix map[string]string `json:"prefix,omitempty"`
	// PathContains 按完整 cwd 路径包含关键字映射。
	PathContains map[string]string `json:"pathContains,omitempty"`
}

// DefaultConfig 返回基于当前用户主目录与环境变量的默认配置。
func DefaultConfig() Config {
	home, _ := os.UserHomeDir()
	dataDir := os.Getenv("AGENT_TRACE_DIR")
	if dataDir == "" {
		dataDir = filepath.Join(home, ".agent-trace")
	}
	return Config{
		DataDir: dataDir,
		HomeDir: home,
		GeminiBrainDirs: []string{
			filepath.Join(home, ".gemini", "antigravity", "brain"),
			filepath.Join(home, ".gemini", "antigravity-cli", "brain"),
			filepath.Join(home, ".gemini", "antigravity-ide", "brain"),
		},
		ClaudeProjectsDir: filepath.Join(home, ".claude", "projects"),
		CodexSessionsDir:  filepath.Join(home, ".codex", "sessions"),
	}
}

// EventsDir 返回指定 Agent 的 Hook 事件目录。
func (c Config) EventsDir(agent string) string {
	return filepath.Join(c.DataDir, "events", agent)
}

// EventFilePath 返回单个会话的 Hook 事件 JSONL 路径。
func (c Config) EventFilePath(agent, sessionID string) string {
	safeID := sanitizeFilename(sessionID)
	return filepath.Join(c.EventsDir(agent), safeID+".jsonl")
}

// CacheFilePath 返回增量索引缓存文件路径（gzip 压缩）。
func (c Config) CacheFilePath() string {
	return filepath.Join(c.DataDir, "cache-v6.json.gz")
}

var datePrefixRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}`)

// IsNoisyRepo 判断解析出的 repo 是否为无意义的噪声名（home、~/code 根目录、Codex 日期临时目录等）。
func IsNoisyRepo(repo, cwd string) bool {
	switch repo {
	case "", "~", "code", "(no-workspace)", "(home)", "(codex-scratch)", "(code-root)",
		"Documents", "Downloads", "Desktop", "tmp", "scratch", "Codex":
		return true
	}
	if datePrefixRe.MatchString(repo) {
		return true
	}
	return strings.Contains(cwd, "/Documents/Codex/")
}

// NoisyRepoLabel 为无法修正的噪声目录给出统一标签，避免按项目对比被打散。
func NoisyRepoLabel(repo, cwd string) string {
	switch {
	case strings.Contains(cwd, "/Documents/Codex/") || datePrefixRe.MatchString(repo) || repo == "(codex-scratch)":
		return "(codex-scratch)"
	case repo == "~" || repo == "(home)":
		return "(home)"
	case repo == "code" || repo == "(code-root)":
		return "(code-root)"
	case repo == "":
		return "(no-workspace)"
	}
	return repo
}

// RepoRulesPath 返回自定义项目归并配置文件路径。
func (c Config) RepoRulesPath() string {
	return filepath.Join(c.DataDir, "repos.json")
}

// RepoRulesModNano 返回 repos.json 的修改时间纳秒值，用于联动增量缓存失效。
func (c Config) RepoRulesModNano() int64 {
	if info, err := os.Stat(c.RepoRulesPath()); err == nil {
		return info.ModTime().UnixNano()
	}
	return 0
}

// sanitizeFilename 清洗会话 ID 中可能出现的不安全路径字符。
func sanitizeFilename(id string) string {
	if id == "" {
		return "unknown"
	}
	var b strings.Builder
	b.Grow(len(id))
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

var (
	repoCacheMu   sync.RWMutex
	repoCache           = make(map[string]string)
	rulesLoadedAt int64 = -1
	cachedRules   RepoRules
)

// ClearRepoCache 清空内存中的 Repo 解析缓存（主要用于测试）。
func ClearRepoCache() {
	repoCacheMu.Lock()
	repoCache = make(map[string]string)
	rulesLoadedAt = -1
	cachedRules = RepoRules{}
	repoCacheMu.Unlock()
}

func loadRepoRules() RepoRules {
	cfg := DefaultConfig()
	mod := cfg.RepoRulesModNano()

	repoCacheMu.RLock()
	if rulesLoadedAt == mod {
		r := cachedRules
		repoCacheMu.RUnlock()
		return r
	}
	repoCacheMu.RUnlock()

	var rules RepoRules
	if data, err := os.ReadFile(cfg.RepoRulesPath()); err == nil {
		_ = json.Unmarshal(data, &rules)
	}

	repoCacheMu.Lock()
	if rulesLoadedAt != mod {
		// 规则文件更新时同步清空路径缓存
		repoCache = make(map[string]string)
	}
	cachedRules = rules
	rulesLoadedAt = mod
	repoCacheMu.Unlock()
	return rules
}

// ResolveRepo 将工作目录归一化为简洁稳定的项目/仓库名。
// 支持解析普通 git 仓库、任意位置 git worktree（含 .git/commondir）以及 ~/.agent-trace/repos.json 自定义映射。
func ResolveRepo(cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return "(no-workspace)"
	}

	rules := loadRepoRules()

	repoCacheMu.RLock()
	if cached, ok := repoCache[cwd]; ok {
		repoCacheMu.RUnlock()
		return cached
	}
	repoCacheMu.RUnlock()

	resolved := applyRepoRules(cwd, resolveRepoUncached(cwd), rules)

	repoCacheMu.Lock()
	repoCache[cwd] = resolved
	repoCacheMu.Unlock()
	return resolved
}

func applyRepoRules(cwd, base string, rules RepoRules) string {
	for substr, target := range rules.PathContains {
		if substr != "" && strings.Contains(cwd, substr) {
			return target
		}
	}
	if target, ok := rules.Exact[base]; ok && target != "" {
		return target
	}
	for prefix, target := range rules.Prefix {
		if prefix != "" && strings.HasPrefix(base, prefix) {
			return target
		}
	}
	return base
}

func resolveRepoUncached(cwd string) string {
	clean := filepath.Clean(cwd)
	home, _ := os.UserHomeDir()
	if clean == home || clean == "/" {
		return "~"
	}

	// 向上查找 .git 目录或 worktree .git 文件
	cur := clean
	for i := 0; i < 12; i++ {
		gitPath := filepath.Join(cur, ".git")
		info, err := os.Stat(gitPath)
		if err == nil {
			if info.IsDir() {
				return filepath.Base(cur)
			}
			// worktree 的 .git 是一个文本文件，内容如：gitdir: /path/to/main-repo/.git/worktrees/<name>
			if data, readErr := os.ReadFile(gitPath); readErr == nil {
				if mainRepo := parseWorktreeMainRepo(cur, string(data)); mainRepo != "" {
					return mainRepo
				}
			}
			return filepath.Base(cur)
		}
		parent := filepath.Dir(cur)
		if parent == cur || parent == home || parent == "/" {
			break
		}
		cur = parent
	}

	// 若目录已被清理（如临时 worktree），从路径特征推断真实仓库名
	base := filepath.Base(clean)
	if strings.Contains(clean, "orca-workspaces") ||
		strings.Contains(clean, "orca/workspaces") ||
		strings.Contains(clean, "multica_workspaces") ||
		strings.HasPrefix(base, "km-fast-") ||
		strings.HasPrefix(base, "km-pro-") {
		if matched := matchKnownCodeRepo(home, base); matched != "" {
			return matched
		}
	}
	if base == "" || base == "." || base == "/" {
		return "(no-workspace)"
	}
	return base
}

// parseWorktreeMainRepo 从 worktree 的 .git 文件与 commondir 解析主仓库名。
func parseWorktreeMainRepo(worktreeDir, content string) string {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "gitdir:") {
			continue
		}
		gitDir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
		if !filepath.IsAbs(gitDir) {
			gitDir = filepath.Clean(filepath.Join(worktreeDir, gitDir))
		}
		// 1. 直接识别 /.git/worktrees/
		if idx := strings.Index(gitDir, "/.git/worktrees/"); idx > 0 {
			return filepath.Base(gitDir[:idx])
		}
		// 2. 读取 <gitdir>/commondir 获取共享 .git 目录
		if cdBytes, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
			common := strings.TrimSpace(string(cdBytes))
			if common != "" {
				if !filepath.IsAbs(common) {
					common = filepath.Clean(filepath.Join(gitDir, common))
				}
				if filepath.Base(common) == ".git" {
					return filepath.Base(filepath.Dir(common))
				}
			}
		}
	}
	return ""
}

// matchKnownCodeRepo 尝试将带 worktree/分支前缀或后缀的目录名匹配回 ~/code 下已有仓库名。
func matchKnownCodeRepo(home, name string) string {
	if home == "" || name == "" {
		return ""
	}
	entries, err := os.ReadDir(filepath.Join(home, "code"))
	if err != nil {
		return ""
	}
	normName := strings.ReplaceAll(strings.ToLower(name), "_", "-")
	best := ""
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		cand := e.Name()
		normCand := strings.ReplaceAll(strings.ToLower(cand), "_", "-")
		if len(normCand) < 4 {
			continue
		}
		if strings.HasPrefix(normName, normCand+"-") || normName == normCand || strings.Contains(normName, normCand) {
			if len(cand) > len(best) {
				best = cand
			}
		}
	}
	return best
}
