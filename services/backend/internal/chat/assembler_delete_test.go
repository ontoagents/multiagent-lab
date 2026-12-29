// REQ-666-9ef5/M476-9ef5 delete_file 装配闸单测：默认档不装配（含诚实 run.warning）、danger/all 档
// 装配进名册且属危险清单（danger 档逐调用审批）、对话级覆盖 off 回落默认、无授权根缺席且无专属告警。
// 工具行为（路径/递归/逃逸）见 tool/filetools_delete_test.go。
package chat

import (
	"context"
	"strings"
	"testing"

	"github.com/ontoagents/ontoagents/backend/internal/store"
	"github.com/ontoagents/ontoagents/backend/internal/tool"
)

func TestAssembleDeleteFileGate(t *testing.T) {
	asm, _, _ := newAssemblerFixture(t)
	root := t.TempDir()

	// 默认档（""=off）：不装配 + 诚实告警
	ag := &store.Agent{Name: "plain", WorkDir: root}
	tb := asm.assembleOnly(context.Background(), t, ag)
	if _, ok := tb.SourceOf["delete_file"]; ok {
		t.Fatalf("默认档不应装配 delete_file")
	}
	if !strings.Contains(warningsJoined(tb), "delete_file 未装配") {
		t.Fatalf("默认档应带诚实告警: %v", tb.Warnings)
	}

	// danger 档：装配 + 属危险清单（danger 档逐调用审批，豁免清单可免审）
	ag.ToolApproval = "danger"
	tb = asm.assembleOnly(context.Background(), t, ag)
	if _, ok := tb.SourceOf["delete_file"]; !ok {
		t.Fatalf("danger 档应装配 delete_file: %v", tb.SourceOf)
	}
	if !tool.IsDangerousTool("delete_file") {
		t.Fatalf("delete_file 应属危险清单")
	}

	// all 档：装配
	ag.ToolApproval = "all"
	tb = asm.assembleOnly(context.Background(), t, ag)
	if _, ok := tb.SourceOf["delete_file"]; !ok {
		t.Fatalf("all 档应装配 delete_file")
	}

	// 对话级覆盖 off：agent 为 danger 也回落默认（不装配）
	overridden := &store.Agent{Name: "plain", WorkDir: root, ToolApproval: "danger"}
	tb, err := asm.assembleTools(context.Background(), overridden, assembleScope{ToolApprovalOverride: "off"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tb.SourceOf["delete_file"]; ok {
		t.Fatalf("对话级覆盖 off 不应装配 delete_file")
	}

	// 无授权根：不装配也不产生 delete_file 专属告警（原语家族整体缺席）
	noRoot := &store.Agent{Name: "no-root", ToolApproval: "all"}
	tb = asm.assembleOnly(context.Background(), t, noRoot)
	if _, ok := tb.SourceOf["delete_file"]; ok {
		t.Fatalf("无授权根不应装配 delete_file")
	}
	if strings.Contains(warningsJoined(tb), "delete_file") {
		t.Fatalf("无授权根时不应有 delete_file 专属告警: %v", tb.Warnings)
	}
}
