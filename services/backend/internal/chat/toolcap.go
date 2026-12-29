package chat

// REQ-631-2cea/M439④：通用工具结果封顶——任何进入模型前的工具结果按 ~12500 tokens（粗估）
// 封顶：保留首尾两半 + 中省略标注与取回指引；自封顶/分页类工具跳过（123 号 §4.5④）。
// 治「工具输出进模型前不封顶」（read_file 曾可回 1MB、MCP 无上限——run 内上下文洪泛主源）。
// 与 REQ-629 read_file 分页（源头封顶）互补：本层兜住 MCP/连接器等不守约工具。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	einotool "github.com/cloudwego/eino/components/tool"

	"github.com/ontoagents/ontoagents/backend/internal/fsutil"
)

// toolResultCapTokens 单工具结果进入模型的 tokens 上限（dsh spill maxInlineTokens 同量级）。
const toolResultCapTokens = 12500

// toolCapSkip 自封顶/结构化类工具——已有分页、上限或语义敏感，不二次封顶。
var toolCapSkip = map[string]bool{
	"read_file": true, "doc_read": true, "doc_list": true, "doc_grep": true,
	"list_files": true, "glob": true, "grep": true, "load_skill": true,
	"todo_write": true, "job_output": true, "job_status": true,
	"ask_human": true, "submit_review": true, "current_time": true,
}

// capToolIfNeeded 包装单工具：非跳过类结果超 12500 tokens 时首尾保留+中省略，完整输出
// 落盘 spillDir（空=不落盘仅标注）。经 InvokableTool 断言；非 Invokable 形态原样返回。
func capToolIfNeeded(bt einotool.BaseTool, spillDir string) einotool.BaseTool {
	it, ok := bt.(einotool.InvokableTool)
	if !ok {
		return bt
	}
	return &cappedTool{InvokableTool: it, spillDir: spillDir}
}

type cappedTool struct {
	einotool.InvokableTool
	spillDir string
}

func (t *cappedTool) InvokableRun(ctx context.Context, argsInJSON string, opts ...einotool.Option) (string, error) {
	out, err := t.InvokableTool.InvokableRun(ctx, argsInJSON, opts...)
	if err != nil {
		return out, err
	}
	name := baseToolName(ctx, t.InvokableTool)
	if toolCapSkip[name] {
		return out, nil
	}
	return capToolText(name, out, t.spillDir), nil
}

// capToolText 纯函数：超 12500 tokens（粗估同 EstimateTokens 口径）→ 首尾两半 +
// 「中省略 N 字符」标注；spillDir 非空时完整输出落盘并在标注中给路径。
func capToolText(name, out, spillDir string) string {
	if EstimateTokens(out) <= toolResultCapTokens {
		return out
	}
	rn := []rune(out)
	halfBudget := toolResultCapTokens / 2
	acc := 0
	headEnd := 0
	for i, r := range rn {
		acc += charTokenWeight(r)
		if acc >= halfBudget {
			headEnd = i
			break
		}
	}
	acc = 0
	tailStart := len(rn)
	for i := len(rn) - 1; i >= 0; i-- {
		acc += charTokenWeight(rn[i])
		if acc >= halfBudget {
			tailStart = i + 1
			break
		}
	}
	if tailStart <= headEnd { // 防御：极端超长行——退化为仅保尾
		headEnd, tailStart = 0, len(rn)-halfBudget*4
		if tailStart < 0 {
			tailStart = 0
		}
	}
	omit := len(rn) - headEnd - (len(rn) - tailStart)
	note := fmt.Sprintf("\n…[中间省略 %d 字符（工具 %s 结果超 ~%d tokens 上限）", omit, name, toolResultCapTokens)
	if spillDir != "" {
		if p, perr := spillToolResult(spillDir, name, out); perr == nil && p != "" {
			note += fmt.Sprintf("——完整结果已存 %s（可 read_file 分页读取）", p)
		} else {
			note += "——如需更多内容请用 grep 检索原文件或分页读取"
		}
	} else {
		note += "——如需更多内容请用 grep 检索原文件或分页读取"
	}
	note += "]"
	return string(rn[:headEnd]) + note + "\n" + string(rn[tailStart:])
}

// charTokenWeight 单字符 token 权重（EstimateTokens 口径：CJK≈2，ASCII≈1/4 字符每 token）。
func charTokenWeight(r rune) int {
	if r > 0x2E80 {
		return 2
	}
	return 1
}

// spillToolResult 完整输出落盘（spillDir/.ontoagents/caps/<name>-<ts>.txt；失败返回空串诚实降级）。
func spillToolResult(spillDir, name string, out string) (string, error) {
	if spillDir == "" {
		return "", nil
	}
	dir := filepath.Join(spillDir, ".ontoagents", "caps")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, fmt.Sprintf("%s-%d.txt", name, time.Now().UnixNano()))
	if err := os.WriteFile(p, []byte(out), 0o644); err != nil {
		return "", err
	}
	if !fsutil.Within(spillDir, p) { // 防御（目录已受控，理论不可达）
		return "", nil
	}
	return p, nil
}
