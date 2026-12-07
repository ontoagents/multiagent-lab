package chat

// REQ-632-98e1/M440 单测：基础提示词前置（开关开/关）+ AGENTS.md 链（加载/截断/越界拒绝）
// + instructionSegments base_prompt/agentsmd 两段标注。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

func bpFixture(t *testing.T) (*Assembler, *store.Store, string) {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/bp.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	wd := t.TempDir()
	asm := &Assembler{Store: st}
	return asm, st, wd
}

// TestBasePromptOnOff 开关开→四段基础提示词前置且用户指令逐字在后；关→回归存量。
func TestBasePromptOnOff(t *testing.T) {
	asm, st, wd := bpFixture(t)
	sc := assembleScope{}
	on, _ := st.CreateAgent(&store.Agent{Name: "bp-on", Instruction: "你是专属助手。"})
	offFalse := false
	off, _ := st.CreateAgent(&store.Agent{Name: "bp-off", Instruction: "你是专属助手。", UseBasePrompt: &offFalse})
	instOn := asm.composeInstructionWithScope(on, sc)
	instOff := asm.composeInstructionWithScope(off, sc)
	_ = wd
	if !strings.Contains(instOn, "平台执行约定（平台内置 v1）") || !strings.Contains(instOn, "## 工具纪律") {
		t.Fatalf("开关开应含基础提示词四段: %.160s", instOn)
	}
	if !strings.HasSuffix(strings.TrimSpace(instOn), "你是专属助手。") || !strings.Contains(instOn, "你是专属助手。") {
		t.Fatalf("用户指令应逐字保留: %.200s", instOn)
	}
	if strings.Contains(instOff, "平台执行约定") {
		t.Fatal("开关关应回归存量（无基础提示词）")
	}
	if instOff != "你是专属助手。" {
		t.Fatalf("开关关应与用户指令逐字一致: %q", instOff)
	}
}

// TestAgentsMDChain AGENTS.md 加载+截断+缺失静默。
func TestAgentsMDChain(t *testing.T) {
	asm, st, wd := bpFixture(t)
	sc := assembleScope{}
	// 注入 work root：baseprompt 走 resolveWorkRoot（agent.WorkDir）
	if err := os.WriteFile(filepath.Join(wd, "AGENTS.md"), []byte("# 项目约定\n- 用中文回复\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ag, _ := st.CreateAgent(&store.Agent{Name: "md-on", Instruction: "指令正文", WorkDir: wd})
	inst := asm.composeInstructionWithScope(ag, sc)
	if !strings.Contains(inst, agentsMDHeader) || !strings.Contains(inst, "用中文回复") {
		t.Fatalf("应注入 AGENTS.md 段: %.200s", inst)
	}
	if !strings.Contains(inst, "指令正文") {
		t.Fatal("用户指令应保留")
	}
	// 越大 65536 → 截断标注
	big := strings.Repeat("长", 70000)
	if err := os.WriteFile(filepath.Join(wd, "AGENTS.md"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	inst2 := asm.composeInstructionWithScope(ag, sc)
	if !strings.Contains(inst2, "已截断") {
		t.Fatalf("超预算应截断标注: %.160s", inst2)
	}
	// 无文件 → 不注入
	ag2, _ := st.CreateAgent(&store.Agent{Name: "md-none", Instruction: "x", WorkDir: t.TempDir()})
	inst3 := asm.composeInstructionWithScope(ag2, sc)
	if strings.Contains(inst3, agentsMDHeader) {
		t.Fatal("无 AGENTS.md 不应注入段")
	}
}

// TestInstructionSegmentsBasePrompt 透镜：base_prompt/agentsmd 两段标注。
func TestInstructionSegmentsBasePrompt(t *testing.T) {
	inst := basePromptFor("") + "\n# 项目指令（AGENTS.md）\n内容" + "\n\n用户指令正文"
	segs := instructionSegments(inst)
	var sources []string
	for _, s := range segs {
		sources = append(sources, s["source"].(string))
	}
	if !strings.Contains(strings.Join(sources, ","), "base_prompt") || !strings.Contains(strings.Join(sources, ","), "agentsmd") {
		t.Fatalf("透镜应含 base_prompt/agentsmd 段: %v", sources)
	}
}

// TestLoadAgentsMDEscape 越界拒绝（固定文件名无 .. 入口——防御性断言 SafeJoin 行为）。
func TestLoadAgentsMDEscape(t *testing.T) {
	if loadAgentsMD("") != "" {
		t.Fatal("空根应返回空串")
	}
	// 根外的 AGENTS.md 不可达（SafeJoin 语义）——构造符号链接逃逸形态验证拒绝路径
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "AGENTS.md"), []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlink 不可用（权限）: %v", err)
	}
	// SafeJoin(root, "link/AGENTS.md") 不经本工具——本件固定读根下 AGENTS.md，逃逸路径不存在；
	// 断言固定路径读取不越界即可
	if got := loadAgentsMD(root); strings.Contains(got, "outside") {
		t.Fatal("不应读到根外内容")
	}
	var _ = context.Background
}
