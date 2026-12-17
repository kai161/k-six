package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"agent-trace/internal/analyzer"
	"agent-trace/internal/doctor"
	"agent-trace/internal/formatter"
	"agent-trace/internal/installer"
	"agent-trace/internal/model"
	"agent-trace/internal/recorder"
	"agent-trace/internal/store"
	"agent-trace/internal/web"
)

const version = "0.5.0"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	cfg := store.DefaultConfig()
	cmd := os.Args[1]
	args := os.Args[2:]

	switch cmd {
	case "hook":
		runHookCmd(cfg, args)
	case "list", "ls":
		runListCmd(cfg, args)
	case "report", "show":
		runReportCmd(cfg, args)
	case "summary", "stats":
		runSummaryCmd(cfg, args)
	case "web", "ui":
		runWebCmd(cfg, args)
	case "doctor":
		runDoctorCmd(cfg, args)
	case "install":
		runInstallCmd(cfg, args, true)
	case "uninstall":
		runInstallCmd(cfg, args, false)
	case "version", "-v", "--version":
		fmt.Printf("agent-trace %s\n", version)
	case "help", "-h", "--help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "未知子命令: %s\n\n", cmd)
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println(`agent-trace — Gemini (Antigravity) / Claude Code / Codex CLI 统一耗时监控工具

用法:
  agent-trace web [--port 4321] [--days 7] [--no-open]
  agent-trace list [--agent all|gemini|claude|codex] [--repo NAME] [--kind all|interactive|auto|auto-review|workbench|cron] [--interactive] [--days 7] [-n 20] [--json]
  agent-trace report [SESSION_ID] [--latest] [--agent ...] [--transcript PATH] [--json]
  agent-trace summary [--days 7] [--agent ...] [--repo NAME] [--kind all|interactive|auto] [--interactive] [--json]
  agent-trace hook --agent <gemini|claude|codex> [--event NAME]
  agent-trace install [--agents gemini,claude,codex] [--codex-approval] [--dry-run] [--json]
  agent-trace uninstall [--agents gemini,claude,codex] [--dry-run] [--json]
  agent-trace doctor [--json]        检查三端 Hook 是否安装/信任/真的在采集，以及缓存健康度
  agent-trace version`)
}

func runHookCmd(cfg store.Config, args []string) {
	fs := flag.NewFlagSet("hook", flag.ContinueOnError)
	agentStr := fs.String("agent", "gemini", "agent type: gemini|claude|codex")
	eventStr := fs.String("event", "", "fallback hook event name")
	_ = fs.Parse(reorderFlagsFirst(args))

	agent := model.NormalizeAgent(*agentStr)
	recorder.HandleHook(cfg, agent, *eventStr, os.Stdin, os.Stdout)
}

func runListCmd(cfg store.Config, args []string) {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	agentStr := fs.String("agent", "", "filter by agent: gemini|claude|codex")
	repoStr := fs.String("repo", "", "filter by repo name")
	kindStr := fs.String("kind", "", "filter by session kind: all|interactive|auto|auto-review|workbench|cron")
	interactiveOnly := fs.Bool("interactive", false, "shortcut for --kind interactive")
	days := fs.Int("days", 7, "days window (0 = all)")
	limit := fs.Int("n", 20, "max rows to display")
	asJSON := fs.Bool("json", false, "output JSON")
	_ = fs.Parse(reorderFlagsFirst(args))

	kindFilter := resolveKindFlag(*kindStr, *interactiveOnly)
	agentFilter := normalizeAgentFilter(*agentStr)
	since := cutoffTime(*days)
	sources := cfg.DiscoverSessions(agentFilter, since)
	reports, _ := web.LoadReportsCached(cfg, sources)

	items := make([]model.SessionListItem, 0, len(reports))
	for _, r := range reports {
		if *repoStr != "" && !strings.EqualFold(r.Repo, *repoStr) {
			continue
		}
		if !analyzer.MatchKindFilter(r.Kind, kindFilter) {
			continue
		}
		items = append(items, analyzer.ToListItem(r))
		if *limit > 0 && len(items) >= *limit {
			break
		}
	}

	if *asJSON {
		printJSON(items)
		return
	}
	formatter.PrintSessionList(os.Stdout, items)
}

func runReportCmd(cfg store.Config, args []string) {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	agentStr := fs.String("agent", "", "agent type when using --transcript or disambiguating")
	latest := fs.Bool("latest", false, "show most recent session")
	transcriptPath := fs.String("transcript", "", "analyze a specific transcript file directly")
	asJSON := fs.Bool("json", false, "output JSON")
	_ = fs.Parse(reorderFlagsFirst(args))

	agentFilter := normalizeAgentFilter(*agentStr)

	var src store.SessionSource
	switch {
	case *transcriptPath != "":
		ag := agentFilter
		if ag == "" {
			ag = inferAgentFromPath(*transcriptPath)
		}
		src = store.SessionSource{
			Agent:          ag,
			SessionID:      "direct",
			TranscriptPath: *transcriptPath,
			ModTime:        time.Now(),
		}
	case *latest || fs.NArg() == 0:
		all := cfg.DiscoverSessions(agentFilter, time.Time{})
		if len(all) == 0 {
			fmt.Fprintln(os.Stderr, "未找到任何会话记录。")
			os.Exit(1)
		}
		src = all[0]
	default:
		found, ok := cfg.FindSession(agentFilter, fs.Arg(0))
		if !ok {
			fmt.Fprintf(os.Stderr, "未找到会话: %s\n", fs.Arg(0))
			os.Exit(1)
		}
		src = *found
	}

	rep, err := analyzer.AnalyzeSession(src)
	if err != nil {
		fmt.Fprintf(os.Stderr, "分析失败: %v\n", err)
		os.Exit(1)
	}
	if *asJSON {
		printJSON(rep)
		return
	}
	formatter.PrintSessionReport(os.Stdout, rep)
}

func runSummaryCmd(cfg store.Config, args []string) {
	fs := flag.NewFlagSet("summary", flag.ExitOnError)
	agentStr := fs.String("agent", "", "filter by agent: gemini|claude|codex")
	repoStr := fs.String("repo", "", "filter by repo name")
	kindStr := fs.String("kind", "", "filter by session kind: all|interactive|auto|auto-review|workbench|cron")
	interactiveOnly := fs.Bool("interactive", false, "shortcut for --kind interactive")
	days := fs.Int("days", 7, "days window (0 = all)")
	asJSON := fs.Bool("json", false, "output JSON")
	_ = fs.Parse(reorderFlagsFirst(args))

	kindFilter := resolveKindFlag(*kindStr, *interactiveOnly)
	agentFilter := normalizeAgentFilter(*agentStr)
	since := cutoffTime(*days)
	sources := cfg.DiscoverSessions(agentFilter, since)
	reports, cs := web.LoadReportsCached(cfg, sources)
	summary := analyzer.BuildSummary(reports, *days, string(agentFilter), *repoStr, kindFilter)

	if *asJSON {
		printJSON(summary)
		return
	}
	formatter.PrintGlobalSummary(os.Stdout, summary, cs)
}

func runWebCmd(cfg store.Config, args []string) {
	fs := flag.NewFlagSet("web", flag.ExitOnError)
	port := fs.Int("port", 4321, "local listen port")
	days := fs.Int("days", 7, "default days window")
	noOpen := fs.Bool("no-open", false, "do not auto-open browser")
	_ = fs.Parse(reorderFlagsFirst(args))

	srv := web.NewServer(cfg, *days)
	if err := srv.ListenAndServe(*port, !*noOpen); err != nil {
		fmt.Fprintf(os.Stderr, "启动 Web 看板失败: %v\n", err)
		os.Exit(1)
	}
}

func runInstallCmd(cfg store.Config, args []string, install bool) {
	name := "uninstall"
	if install {
		name = "install"
	}
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	agentsStr := fs.String("agents", "all", "comma-separated agents: gemini,claude,codex or all")
	codexApproval := fs.Bool("codex-approval", false, "also install PermissionRequest+Stop hooks for Codex (requires /hooks trust)")
	binPath := fs.String("bin", "", "override agent-trace binary path written into hook configs")
	dryRun := fs.Bool("dry-run", false, "preview changes without modifying files")
	asJSON := fs.Bool("json", false, "output JSON")
	_ = fs.Parse(reorderFlagsFirst(args))

	agents, err := installer.ParseAgents(*agentsStr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	resolvedBin := *binPath
	if install && resolvedBin == "" {
		if exe, exeErr := os.Executable(); exeErr == nil {
			resolvedBin = exe
		} else {
			resolvedBin = doctor.DefaultPaths(cfg.HomeDir).Binary
		}
	}

	opts := installer.Options{
		Home:          cfg.HomeDir,
		BinPath:       resolvedBin,
		Agents:        agents,
		CodexApproval: *codexApproval,
		DryRun:        *dryRun,
	}

	var changes []installer.Change
	if install {
		changes, err = installer.Install(opts)
	} else {
		changes, err = installer.Uninstall(opts)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s 失败: %v\n", name, err)
		os.Exit(1)
	}
	if *asJSON {
		printJSON(changes)
		return
	}

	for _, c := range changes {
		evInfo := ""
		if len(c.Events) > 0 {
			evInfo = " [" + strings.Join(c.Events, ", ") + "]"
		}
		fmt.Printf("%-7s %-10s %s%s\n", c.Agent, c.Action, c.File, evInfo)
		if c.Backup != "" {
			fmt.Printf("        备份: %s\n", c.Backup)
		}
		if c.Note != "" {
			fmt.Printf("        说明: %s\n", c.Note)
		}
	}

	if install && !*dryRun {
		fmt.Println("\n--- 健康检查 (agent-trace doctor) ---")
		checks := doctor.Run(cfg, doctor.DefaultPaths(cfg.HomeDir))
		doctor.Print(os.Stdout, checks)
	}
}

func runDoctorCmd(cfg store.Config, args []string) {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "output JSON")
	_ = fs.Parse(args)

	checks := doctor.Run(cfg, doctor.DefaultPaths(cfg.HomeDir))
	if *asJSON {
		printJSON(checks)
		return
	}
	if doctor.Print(os.Stdout, checks) {
		os.Exit(1)
	}
}

func reorderFlagsFirst(args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			// 非布尔且不带 "=" 的 flag 带值参数
			if !strings.Contains(a, "=") && a != "--json" && a != "--latest" && a != "--interactive" && a != "--no-open" && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				flags = append(flags, args[i])
			}
		} else {
			pos = append(pos, a)
		}
	}
	return append(flags, pos...)
}

func resolveKindFlag(kindStr string, interactiveOnly bool) string {
	if interactiveOnly {
		return string(model.KindInteractive)
	}
	k := strings.TrimSpace(strings.ToLower(kindStr))
	if k == "all" {
		return ""
	}
	return k
}

func normalizeAgentFilter(raw string) model.AgentType {
	raw = strings.TrimSpace(strings.ToLower(raw))
	if raw == "" || raw == "all" {
		return ""
	}
	return model.NormalizeAgent(raw)
}

func cutoffTime(days int) time.Time {
	if days <= 0 {
		return time.Time{}
	}
	return time.Now().AddDate(0, 0, -days)
}

func inferAgentFromPath(p string) model.AgentType {
	switch {
	case strings.Contains(p, ".claude"):
		return model.AgentClaude
	case strings.Contains(p, ".codex"):
		return model.AgentCodex
	default:
		return model.AgentGemini
	}
}

func printJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
