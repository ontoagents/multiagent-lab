package main

// REQ-660/REQ-637 售后（场景方案 §5.8）：任务上下文在请求级 Agent 副本上生效——共享的 a.agent
// 不被改动（并发请求互不可见）；生效目录作容器内文件工具根，简报追加进系统提示词。

import (
	"strings"
	"testing"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

func TestApplyTaskContext_Req660(t *testing.T) {
	orig := &store.Agent{Name: "dev", Instruction: "你是开发。", WorkDir: "C:/orig"}
	cp := applyTaskContext(orig, "\n\n# 当前任务\n标题：x\n", "D:/repo")
	if cp == orig {
		t.Fatal("应返回请求级副本")
	}
	if cp.WorkDir != "D:/repo" {
		t.Fatalf("生效目录未生效: %q", cp.WorkDir)
	}
	if !strings.HasPrefix(cp.Instruction, "你是开发。") || !strings.Contains(cp.Instruction, "# 当前任务") {
		t.Fatalf("简报应追加进指令: %q", cp.Instruction)
	}
	// 共享对象不被改动（并发请求互不可见）
	if orig.WorkDir != "C:/orig" || strings.Contains(orig.Instruction, "# 当前任务") {
		t.Fatalf("共享 Agent 被改动: %+v", orig)
	}
	// 空上下文＝原对象零开销（非任务运行）
	if applyTaskContext(orig, "", "") != orig {
		t.Fatal("空上下文应返回原对象")
	}
	if applyTaskContext(nil, "b", "d") != nil {
		t.Fatal("nil Agent 应安全返回")
	}
}
