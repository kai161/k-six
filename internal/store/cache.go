package store

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"agent-trace/internal/model"
)

const cacheSchemaVersion = 6 // 解析或分类逻辑变化时必须同步递增，触发全量重算

// defaultRetentionDays 为 Hook 事件文件默认保留天数，可通过 AGENT_TRACE_RETENTION_DAYS 覆盖（0 表示不清理）。
const defaultRetentionDays = 30

// fileFingerprint 用于判定单个会话的磁盘文件是否发生变化。
type fileFingerprint struct {
	HookPath       string `json:"hp,omitempty"`
	HookMtimeNano  int64  `json:"hm,omitempty"`
	HookSize       int64  `json:"hs,omitempty"`
	TransPath      string `json:"tp,omitempty"`
	TransMtimeNano int64  `json:"tm,omitempty"`
	TransSize      int64  `json:"ts,omitempty"`
	RepoRulesMod   int64  `json:"rm,omitempty"`
}

type cacheEntry struct {
	Fingerprint fileFingerprint      `json:"fp"`
	Report      *model.SessionReport `json:"report"`
}

type diskCache struct {
	SchemaVersion int                   `json:"schemaVersion"`
	Entries       map[string]cacheEntry `json:"entries"`
}

// LoadReportsCached 基于文件指纹 (mtime + size) 增量加载会话报告。
// 未变化的会话直接复用磁盘缓存，仅对新增或已修改的会话并发解析并原子回写缓存。
func LoadReportsCached(
	cfg Config,
	sources []SessionSource,
	parseFn func(SessionSource) (*model.SessionReport, error),
) ([]*model.SessionReport, model.CacheStats) {
	t0 := time.Now()
	stats := model.CacheStats{}
	if len(sources) == 0 {
		stats.LoadMs = time.Since(t0).Milliseconds()
		return nil, stats
	}

	rulesMod := cfg.RepoRulesModNano()
	dc := readDiskCache(cfg.CacheFilePath())

	type missJob struct {
		idx int
		key string
		src SessionSource
		fp  fileFingerprint
	}

	results := make([]*model.SessionReport, len(sources))
	var misses []missJob
	seenKeys := make(map[string]struct{}, len(sources))

	for i, src := range sources {
		key := string(src.Agent) + ":" + src.SessionID
		seenKeys[key] = struct{}{}
		fp := buildFingerprint(src, rulesMod)

		if cached, ok := dc.Entries[key]; ok && cached.Fingerprint == fp && cached.Report != nil {
			results[i] = cached.Report
			stats.Hits++
			continue
		}
		misses = append(misses, missJob{idx: i, key: key, src: src, fp: fp})
	}
	stats.Misses = len(misses)

	if len(misses) > 0 {
		workers := runtime.NumCPU()
		if workers > 8 {
			workers = 8
		}
		if workers < 2 {
			workers = 2
		}
		if workers > len(misses) {
			workers = len(misses)
		}

		jobs := make(chan missJob, len(misses))
		var mu sync.Mutex
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for job := range jobs {
					rep, err := parseFn(job.src)
					if err != nil || rep == nil {
						continue
					}
					results[job.idx] = rep
					mu.Lock()
					dc.Entries[job.key] = cacheEntry{
						Fingerprint: job.fp,
						Report:      rep,
					}
					mu.Unlock()
				}
			}()
		}
		for _, m := range misses {
			jobs <- m
		}
		close(jobs)
		wg.Wait()
	}

	// 清理底层文件已不存在的缓存条目，防止缓存只增不减
	pruned := 0
	for key, entry := range dc.Entries {
		if _, seen := seenKeys[key]; seen {
			continue
		}
		if !fileExists(entry.Fingerprint.HookPath) && !fileExists(entry.Fingerprint.TransPath) {
			delete(dc.Entries, key)
			pruned++
		}
	}

	if len(misses) > 0 || pruned > 0 {
		_ = writeDiskCacheAtomic(cfg.CacheFilePath(), dc)
	}
	removeStaleCacheFiles(cfg)

	filtered := make([]*model.SessionReport, 0, len(results))
	for _, r := range results {
		if r != nil && len(r.Turns) > 0 {
			filtered = append(filtered, r)
		}
	}
	sort.Slice(filtered, func(i, j int) bool {
		return filtered[i].LastActiveAt.After(filtered[j].LastActiveAt)
	})
	stats.LoadMs = time.Since(t0).Milliseconds()
	return filtered, stats
}

func buildFingerprint(src SessionSource, rulesMod int64) fileFingerprint {
	fp := fileFingerprint{
		HookPath:     src.HookPath,
		TransPath:    src.TranscriptPath,
		RepoRulesMod: rulesMod,
	}
	if src.HookPath != "" {
		if info, err := os.Stat(src.HookPath); err == nil {
			fp.HookMtimeNano = info.ModTime().UnixNano()
			fp.HookSize = info.Size()
		}
	}
	if src.TranscriptPath != "" {
		if info, err := os.Stat(src.TranscriptPath); err == nil {
			fp.TransMtimeNano = info.ModTime().UnixNano()
			fp.TransSize = info.Size()
		}
	}
	return fp
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

// removeStaleCacheFiles 删除旧版本缓存文件（cache-v*.json / .json.gz），只保留当前版本。
func removeStaleCacheFiles(cfg Config) {
	current := filepath.Base(cfg.CacheFilePath())
	entries, err := os.ReadDir(cfg.DataDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || name == current || !strings.HasPrefix(name, "cache-v") {
			continue
		}
		if strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".json.gz") {
			_ = os.Remove(filepath.Join(cfg.DataDir, name))
		}
	}
}

// RetentionDays 返回 Hook 事件文件保留天数。
func RetentionDays() int {
	if v := strings.TrimSpace(os.Getenv("AGENT_TRACE_RETENTION_DAYS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	return defaultRetentionDays
}

// CleanupOldEvents 删除超过保留期的 Hook 事件文件（只清理 agent-trace 自己写的文件，不动三端原生日志），返回删除数量。
func CleanupOldEvents(cfg Config, days int) int {
	if days <= 0 {
		return 0
	}
	cutoff := time.Now().AddDate(0, 0, -days)
	removed := 0
	for _, ag := range []string{string(model.AgentGemini), string(model.AgentClaude), string(model.AgentCodex)} {
		dir := cfg.EventsDir(ag)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
				continue
			}
			info, err := e.Info()
			if err != nil || !info.ModTime().Before(cutoff) {
				continue
			}
			if os.Remove(filepath.Join(dir, e.Name())) == nil {
				removed++
			}
		}
	}
	return removed
}

func readDiskCache(path string) diskCache {
	empty := diskCache{
		SchemaVersion: cacheSchemaVersion,
		Entries:       make(map[string]cacheEntry),
	}
	f, err := os.Open(path)
	if err != nil {
		return empty
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return empty
	}
	defer zr.Close()
	data, err := io.ReadAll(zr)
	if err != nil || len(data) == 0 {
		return empty
	}
	var dc diskCache
	if err := json.Unmarshal(data, &dc); err != nil || dc.SchemaVersion != cacheSchemaVersion || dc.Entries == nil {
		return empty
	}
	return dc
}

// writeDiskCacheAtomic 压缩后先写临时文件再 rename 替换，避免并发访问损坏缓存。
func writeDiskCacheAtomic(path string, dc diskCache) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(dc)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		return err
	}
	if _, err := zw.Write(raw); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	data := buf.Bytes()
	tmp, err := os.CreateTemp(dir, ".cache-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}
