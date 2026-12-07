#!/usr/bin/env bash
# REQ-386/M182：T1 归因基准执行方案——同模型 einoADK vs dsh-acp A/B（57 号 T1「零代码」落码形态）。
# REQ-627-2881/M435③：泛化——任务集可选（AGENTEVAL_SET）、B 臂可选（单臂=补齐前基线形态）、
#   报告路径可选（AGENTEVAL_OUT）；Judge 超时透传（AGENTEVAL_JUDGE_TIMEOUT 秒，默认 120）。
# 前置：①设置页配被评智能体（A=eino-adk 默认后端；B=外部后端如 deepseek-harness-acp——多步集
#       要求其 work_dir 与 A 同为 backend/internal/agenteval/data/agenteval-workdir，或用
#       AGENTEVAL_WORKDIR 指向同一目录）
#      ②backend 运行中（默认 :8080）；③模型凭证可用；④外部后端凭据经 backend 环境继承
#        （MISSING_CREDENTIAL 时 run.error 透出）
# 用法：
#   AGENT_A=<id>                          bash tools/agenteval/t1-ab.sh              # 单臂基线
#   AGENT_A=<id> AGENT_B=<id>             bash tools/agenteval/t1-ab.sh              # A/B 对照
#   AGENT_A=<id> AGENTEVAL_SET=multistep  bash tools/agenteval/t1-ab.sh              # 只跑多步集
#   AGENTEVAL_SET=all|seed|multistep  AGENTEVAL_OUT=<dir>  REPORT=<文件路径前缀> 可选
#  2026-10-29 真机修正沿革：eval_test.go 有 //go:build agenteval tag（真机手动跑不进 CI）、
#  -run 名 TestAgentEval、变量名契约 AGENTEVAL_AGENT/AGENTEVAL_AGENT_B——三处已对齐。
set -euo pipefail
: "${AGENT_A:?需设置 A 智能体 id（eino-adk 后端）}"
cd "$(dirname "$0")/../../backend"
# 变量名对齐 eval_test.go 契约：A 路=AGENTEVAL_AGENT、B 路=AGENTEVAL_AGENT_B（可选）
export AGENTEVAL_AGENT="$AGENT_A"
if [ "${AGENT_B:-}" != "" ]; then export AGENTEVAL_AGENT_B="$AGENT_B"; fi
export AGENTEVAL_SET="${AGENTEVAL_SET:-seed}"
REPORT="${REPORT:-/tmp/t1-ab-report-$AGENTEVAL_SET.log}"
echo "=== agenteval A/B（SET=$AGENTEVAL_SET A=$AGENT_A B=${AGENT_B:-<单臂>} Judge超时=${AGENTEVAL_JUDGE_TIMEOUT:-120}s） ==="
go test -tags agenteval -timeout 30m ./internal/agenteval/ -run TestAgentEval -v -count=1 2>&1 | tee "$REPORT"
echo "=== 报告已存 $REPORT（JSON 报告另落 AGENTEVAL_OUT，默认 smoke/agenteval/）——据数据拍板（123 号 §4.8：REQ-634 需 A 批全交付后三臂复测，本脚本单/双臂均可作过程观测） ==="
