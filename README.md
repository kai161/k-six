<p align="left">
  <img src="./assets/logo.svg" alt="agent-trace logo" width="48" height="48" />
</p>

# agent-trace

统一监控 **Gemini (Antigravity)**、**Claude Code**、**Codex CLI** 每次对话耗时的轻量 Go 工具（单二进制、标准库零依赖、单次 Hook 开销 ~5ms）。

## 核心能力

- **三端统一采集**：通过全局 Lifecycle Hooks 毫秒级打点，并融合三端原生会话日志补全 Token、缓存命中率、模型与历史对话。
- **五段精细耗时拆解**：把每一轮拆成 `LLM 推理` / `真实工具执行（并行墙钟）` / `阻塞等待 (sleep/wait_agent/提问)` / `人工或飞书审批等待（支持 Codex Wall time 精准扣减）` / `框架与 Hook 开销`。
- **自动区分人工与后台任务**：自动标记 `interactive` / `auto-review` / `workbench` / `cron`，避免自动审批与定时巡检拉偏 P50/P95。
- **自动慢因诊断 (Insights)**：自动识别首轮规则/知识库冷启动成本、Prompt 缓存失效、阻塞等待过高、审批等待、工具报错返工与同步 Hook 开销。
- **增量磁盘缓存**：基于文件 `(mtime, size)` 指纹增量解析并原子落盘 `~/.agent-trace/cache-v2.json`，二次加载仅需几十毫秒。
- **多维度对比 + 本地 HTML 瀑布图看板**：支持按 **项目目录 (Repo)**、**Agent 端**、**模型**、**慢工具** 对比分析。

## 安装与卸载

```bash
# 方式 1：一键编译安装 + 自动配置 Hook（默认 Gemini + Claude，Codex 仅读原生日志免信任）
./scripts/install.sh
# 或使用 Makefile
make install

# 如需额外统计 Codex 审批等待（装 2 条 Hook，之后在 Codex 中执行 /hooks 信任）
agent-trace install --codex-approval

# 检查三端 Hook 健康度与缓存状态
agent-trace doctor

# 干净卸载（移除 agent-trace Hook，保留用户原有 Orca/飞书等配置）
agent-trace uninstall
```

## 常用命令

```bash
# 一键启动本地 HTML 瀑布图看板（默认 http://127.0.0.1:4321，默认仅看人工对话）
agent-trace web

# 终端查看最近人工对话列表（可筛选端、项目、来源类型）
agent-trace list --interactive --days 7 -n 20
agent-trace list --agent claude --repo studyroom-account-manager

# 终端查看跨端 + 按项目目录 (Repo) 汇总对比与慢因诊断
agent-trace summary --interactive --days 7
agent-trace summary --days 30 --repo study_manager_api

# 终端查看单次对话的瀑布图与慢因诊断
agent-trace report --latest
agent-trace report <session-id前几位>
```

## 自定义项目目录归并（可选）

若某些临时目录或工作台目录希望归入固定项目，可创建 `~/.agent-trace/repos.json`（修改后会自动失效增量缓存）：

```json
{
  "exact": {
    "k-k": "studyroom-account-manager"
  },
  "prefix": {
    "req-": "workbench"
  },
  "pathContains": {
    "requirement-workbench": "workbench"
  }
}
```
