#!/usr/bin/env bash
# dsh 转发垫片安装器——把 DeepSeek Harness 桌面应用 bundle 内置 CLI 桥接为
# 平台推理后端可探测的形态。
#
# 背景：三个 dsh 推理后端（deepseek-harness / -acp / -sdk）的探测是 Go
# exec.LookPath("dsh")——Windows 只认 PATHEXT 可执行体（.cmd/.exe 等），无扩展名
# bash 包装脚本不可见；Linux/macOS 只要求可执行位。终端里 dsh 能跑（MSYS
# shebang / npm bin）≠ 平台探测得到，本工具按平台补齐形态。
#
# 用法：
#   bash tools/dsh-shim/install.sh [真实dsh路径]
#     真实路径可省略：按 DSH_REAL_BIN → 各平台常见 bundle 安装根自动定位。
#     npm 全局安装了官方 @deepseek-ai/dsh 的机器无需本工具（本身即在 PATH 且
#     形态可探测）。
#
# 落点（均为 PATH 常驻目录）：
#   Windows    $(npm prefix -g)/dsh.cmd    批处理转发（cmd/PowerShell/Go 通用）
#   Linux/macOS  npm 全局 bin（可写时），否则 ~/.local/bin/dsh   POSIX 转发
#
# 幂等：重复执行覆盖同名垫片；Linux/macOS 上 command -v dsh 已可解析则跳过。
# 注意：运行中的 backend 进程环境是启动时快照——垫片落点若此前不在其 PATH
# 上（或 backend 启动早于安装），需从新 shell 重启 backend 后再 reprobe。
set -euo pipefail

say() { printf '[dsh-shim] %s\n' "$*"; }

real_bin="${1:-${DSH_REAL_BIN:-}}"
os="$(uname -s)"

# 定位 bundle 内置真实 CLI（显式传参/DSH_REAL_BIN 优先，其次常见安装根）
locate_real() {
  local cands=() root c
  case "$os" in
    MINGW*|MSYS*|CYGWIN*)
      local lad pf pf86
      lad="$(printenv LOCALAPPDATA 2>/dev/null || true)"
      pf="$(printenv ProgramFiles 2>/dev/null || true)"
      pf86="$(printenv 'ProgramFiles(x86)' 2>/dev/null || true)"
      for root in "$lad/Programs" "$pf" "$pf86" "D:/Programs"; do
        if [ -n "$root" ]; then
          cands+=("$root/DeepSeek Harness/resources/runtime/cli/bin/dsh.cmd")
        fi
      done
      ;;
    Darwin)
      cands+=("/Applications/DeepSeek Harness.app/Contents/Resources/runtime/cli/bin/dsh")
      cands+=("$HOME/Applications/DeepSeek Harness.app/Contents/Resources/runtime/cli/bin/dsh")
      ;;
    *)
      for root in /opt/*[Dd]eep[Ss]eek*/ /usr/lib/deepseek-harness/; do
        if [ -d "$root" ]; then
          cands+=("$root/resources/runtime/cli/bin/dsh")
        fi
      done
      ;;
  esac
  for c in "${cands[@]}"; do
    if [ -f "$c" ]; then
      printf '%s' "$c"
      return 0
    fi
  done
  return 1
}

if [ -z "$real_bin" ]; then
  if real_bin="$(locate_real)"; then
    say "定位真实 CLI: $real_bin"
  else
    say "错误: 未找到 DeepSeek Harness bundle 内置 CLI（已搜索常见安装根）。"
    say "  请显式传参或设 DSH_REAL_BIN 指向真实 dsh 可执行体。"
    exit 1
  fi
fi
if [ ! -f "$real_bin" ]; then
  say "错误: 指定的真实 CLI 不存在: $real_bin"
  exit 1
fi

case "$os" in
  MINGW*|MSYS*|CYGWIN*)
    # Windows：垫片须为 PATHEXT 可执行体（.cmd），落 npm 全局 bin（恒在 PATH）
    if ! command -v npm >/dev/null 2>&1; then
      say "错误: 需要 npm 提供常驻 PATH 的全局 bin 目录"
      exit 1
    fi
    dest_dir="$(npm prefix -g 2>/dev/null || true)"
    if [ -z "$dest_dir" ]; then
      say "错误: npm prefix -g 失败"
      exit 1
    fi
    dest="$dest_dir/dsh.cmd"
    win_bin="$(cygpath -w "$real_bin" 2>/dev/null || printf '%s' "$real_bin")"
    cat > "$dest" <<SHIM
@echo off
rem dsh 转发垫片（tools/dsh-shim/install.sh 生成）——供 Go exec.LookPath("dsh") 与 cmd/PowerShell 调用
@"$win_bin" %*
SHIM
    sed -i 's/$/\r/' "$dest"
    say "已写入 Windows 垫片: $dest"
    say "验证: cmd /c dsh --version ；平台侧 POST /api/inference-backends/reprobe"
    ;;
  *)
    # Linux/macOS：有可执行位即可被 Go 探测；已有且可用的 dsh 则无需垫片
    # （仅存在不够——可能是 exec 指向缺失目标的坏包装，如 WSL interop 注入的
    #   Windows 侧脚本）
    if p="$(command -v dsh 2>/dev/null)"; then
      if "$p" --version >/dev/null 2>&1; then
        say "已存在可用 dsh: $p —— 跳过"
        exit 0
      fi
      say "PATH 上的 dsh 不可运行（$p），改写转发垫片"
    fi
    dest_dir=""
    if command -v npm >/dev/null 2>&1; then
      pfx="$(npm prefix -g 2>/dev/null || true)"
      if [ -n "$pfx" ] && [ -d "$pfx/bin" ] && [ -w "$pfx/bin" ]; then
        dest_dir="$pfx/bin"
      fi
    fi
    if [ -z "$dest_dir" ]; then
      dest_dir="$HOME/.local/bin"
      mkdir -p "$dest_dir"
      case ":$PATH:" in
        *":$dest_dir:"*) ;;
        *) say "注意: $dest_dir 不在当前 PATH——垫片已写入，需加入 PATH 并重启 backend" ;;
      esac
    fi
    dest="$dest_dir/dsh"
    cat > "$dest" <<SHIM
#!/usr/bin/env bash
# dsh 转发垫片（tools/dsh-shim/install.sh 生成）
exec "$real_bin" "\$@"
SHIM
    chmod +x "$dest"
    say "已写入 POSIX 垫片: $dest"
    q="$(command -v dsh 2>/dev/null || true)"
    if [ -n "$q" ] && [ "$q" != "$dest" ]; then
      say "警告: PATH 上另有 dsh（$q）先于本垫片解析——请调整 PATH 顺序避免遮蔽"
    fi
    say "验证: dsh --version ；平台侧 reprobe（backend 需以含 $dest_dir 的 PATH 重启）"
    ;;
esac
