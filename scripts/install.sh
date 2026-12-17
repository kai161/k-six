#!/usr/bin/env sh
# agent-trace 一键安装脚本（从当前仓库构建并安装到 ~/.local/bin/agent-trace，并自动接入三端 Hook）
# 用法：
#   ./scripts/install.sh                  # 默认安装（Gemini + Claude，Codex 仅读原生日志免信任）
#   ./scripts/install.sh --codex-approval # 同时为 Codex 装 2 条审批 Hook（需在 Codex 中执行 /hooks 信任）
set -eu

BIN_DIR="${HOME}/.local/bin"
BIN_PATH="${BIN_DIR}/agent-trace"
SCRIPT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
REPO_DIR="$(dirname -- "${SCRIPT_DIR}")"

if ! command -v go >/dev/null 2>&1; then
  echo "错误：未检测到 go 工具链，请先安装 Go 1.22+" >&2
  exit 1
fi

echo "==> 正在编译 agent-trace..."
mkdir -p "${BIN_DIR}"
(cd "${REPO_DIR}" && go build -ldflags="-s -w" -o "${BIN_PATH}" .)
chmod 755 "${BIN_PATH}"
echo "==> 已安装二进制：${BIN_PATH}"

echo "==> 正在配置全局 Hook..."
"${BIN_PATH}" install "$@"

case ":${PATH}:" in
  *":${BIN_DIR}:"*) ;;
  *)
    echo ""
    echo "提示：${BIN_DIR} 不在当前 PATH 中，建议在 ~/.zshrc 中加入："
    echo "  export PATH=\"\${HOME}/.local/bin:\${PATH}\""
    ;;
esac
