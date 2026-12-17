package web

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"agent-trace/internal/analyzer"
	"agent-trace/internal/model"
	"agent-trace/internal/store"
)

//go:embed static/*
var staticFS embed.FS

// Server 提供本地 HTML 瀑布图看板和 REST API。
type Server struct {
	cfg         store.Config
	defaultDays int

	mu         sync.RWMutex
	cacheAt    time.Time
	cacheTTL   time.Duration
	reports    []*model.SessionReport
	reportMap  map[string]*model.SessionReport
	sources    map[string]store.SessionSource
	cacheStats model.CacheStats
}

// NewServer 创建本地看板服务实例。
func NewServer(cfg store.Config, defaultDays int) *Server {
	return &Server{
		cfg:         cfg,
		defaultDays: defaultDays,
		cacheTTL:    10 * time.Second,
		reportMap:   make(map[string]*model.SessionReport),
		sources:     make(map[string]store.SessionSource),
	}
}

// LoadReportsCached 封装磁盘增量缓存加载，供 CLI 与 Web 复用；加载前按保留期清理过期 Hook 事件文件。
func LoadReportsCached(cfg store.Config, sources []store.SessionSource) ([]*model.SessionReport, model.CacheStats) {
	store.CleanupOldEvents(cfg, store.RetentionDays())
	return store.LoadReportsCached(cfg, sources, analyzer.AnalyzeSession)
}

func (s *Server) ensureLoaded(force bool) ([]*model.SessionReport, model.CacheStats) {
	s.mu.RLock()
	if !force && !s.cacheAt.IsZero() && time.Since(s.cacheAt) < s.cacheTTL {
		reps := s.reports
		cs := s.cacheStats
		s.mu.RUnlock()
		return reps, cs
	}
	s.mu.RUnlock()

	sources := s.cfg.DiscoverSessions("", time.Time{})
	reps, cs := LoadReportsCached(s.cfg, sources)

	repMap := make(map[string]*model.SessionReport, len(reps))
	srcMap := make(map[string]store.SessionSource, len(sources))
	for _, src := range sources {
		srcMap[string(src.Agent)+":"+src.SessionID] = src
	}
	for _, r := range reps {
		repMap[string(r.Agent)+":"+r.SessionID] = r
	}

	s.mu.Lock()
	s.reports = reps
	s.reportMap = repMap
	s.sources = srcMap
	s.cacheStats = cs
	s.cacheAt = time.Now()
	s.mu.Unlock()
	return reps, cs
}

type overviewResponse struct {
	Summary    model.GlobalSummary     `json:"summary"`
	Sessions   []model.SessionListItem `json:"sessions"`
	AllRepos   []string                `json:"allRepos"`
	CacheStats model.CacheStats        `json:"cacheStats"`
	LoadedAt   time.Time               `json:"loadedAt"`
}

// Handler 返回完整 HTTP 路由处理器，方便直接启动或单元测试。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/overview", s.handleOverview)
	mux.HandleFunc("/api/session", s.handleSession)

	sub, err := fs.Sub(staticFS, "static")
	if err == nil {
		mux.Handle("/", http.FileServer(http.FS(sub)))
	}
	return mux
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	days := s.defaultDays
	if v := q.Get("days"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil {
			days = parsed
		}
	}
	agentRaw := strings.TrimSpace(q.Get("agent"))
	agentFilter := model.NormalizeAgent(agentRaw)
	if agentRaw == "" || agentRaw == "all" {
		agentFilter = ""
	}
	repoFilter := strings.TrimSpace(q.Get("repo"))
	kindFilter := strings.TrimSpace(q.Get("kind"))
	if kindFilter == "all" {
		kindFilter = ""
	}
	force := q.Get("refresh") == "1"

	allReports, cacheStats := s.ensureLoaded(force)

	var cutoff time.Time
	if days > 0 {
		cutoff = time.Now().AddDate(0, 0, -days)
	}

	repoSet := make(map[string]struct{})
	var windowReports []*model.SessionReport
	for _, rep := range allReports {
		if !cutoff.IsZero() && rep.LastActiveAt.Before(cutoff) {
			continue
		}
		if rep.Repo != "" {
			repoSet[rep.Repo] = struct{}{}
		}
		if agentFilter != "" && rep.Agent != agentFilter {
			continue
		}
		windowReports = append(windowReports, rep)
	}

	summary := analyzer.BuildSummary(windowReports, days, string(agentFilter), repoFilter, kindFilter)

	items := make([]model.SessionListItem, 0, len(windowReports))
	for _, rep := range windowReports {
		if repoFilter != "" && !strings.EqualFold(rep.Repo, repoFilter) {
			continue
		}
		if !analyzer.MatchKindFilter(rep.Kind, kindFilter) {
			continue
		}
		items = append(items, analyzer.ToListItem(rep))
	}

	allRepos := make([]string, 0, len(repoSet))
	for k := range repoSet {
		allRepos = append(allRepos, k)
	}
	sort.Strings(allRepos)

	writeJSON(w, overviewResponse{
		Summary:    summary,
		Sessions:   items,
		AllRepos:   allRepos,
		CacheStats: cacheStats,
		LoadedAt:   time.Now(),
	})
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	agent := model.NormalizeAgent(strings.TrimSpace(q.Get("agent")))
	sid := strings.TrimSpace(q.Get("id"))
	if sid == "" {
		http.Error(w, "missing id", http.StatusBadRequest)
		return
	}

	s.ensureLoaded(false)
	key := string(agent) + ":" + sid

	s.mu.RLock()
	rep := s.reportMap[key]
	src, hasSrc := s.sources[key]
	s.mu.RUnlock()

	if q.Get("refresh") == "1" && hasSrc {
		if fresh, err := analyzer.AnalyzeSession(src); err == nil {
			rep = fresh
			s.mu.Lock()
			s.reportMap[key] = fresh
			s.mu.Unlock()
		}
	}
	if rep == nil {
		s.mu.RLock()
		for _, candidate := range s.reports {
			if candidate.SessionID == sid || strings.HasPrefix(candidate.SessionID, sid) {
				rep = candidate
				break
			}
		}
		s.mu.RUnlock()
	}
	if rep == nil {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	writeJSON(w, rep)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)
	_ = enc.Encode(v)
}

// ListenAndServe 启动仅监听 127.0.0.1 的本地 Web 看板服务。
func (s *Server) ListenAndServe(port int, autoOpen bool) error {
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	url := fmt.Sprintf("http://%s", ln.Addr().String())
	fmt.Printf("Agent Trace Web 看板已启动: %s\n", url)
	fmt.Println("按 Ctrl+C 停止服务。")

	if autoOpen {
		go openBrowser(url)
	}
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	return srv.Serve(ln)
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "linux":
		cmd = exec.Command("xdg-open", url)
	default:
		return
	}
	_ = cmd.Start()
}
