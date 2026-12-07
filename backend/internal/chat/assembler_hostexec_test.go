// REQ-630-041f/M438 单测（chat 装配层）：主机命令执行闸——host_exec 开关三前置（开关/绑定目录/
// 审批档）+ job 三工具随装配 + 沙箱世界口径不受开关影响（既有 TestAssemblerRunCommandGate 回归）。
package chat

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

func TestAssemblerHostExecGate(t *testing.T) {
	// 世界外（平台主进程形态）——沙箱世界口径单独由 TestAssemblerRunCommandGate 承载
	t.Setenv("SANDBOX_EXEC_WORLD", "")
	asm, st, _ := newAssemblerFixture(t)
	workDir := "/tmp/hx-root"
	if runtime.GOOS == "windows" {
		workDir = filepath.Join(t.TempDir(), "hx-root")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// 开关开+目录+审批 → run_command + job 三工具装配 + 主机形态诚实 warning
	ag, err := st.CreateAgent(&store.Agent{Name: "hx-agent", ToolApproval: "all", WorkDir: workDir, HostExec: true})
	if err != nil {
		t.Fatal(err)
	}
	tb := asm.assembleOnly(context.Background(), t, ag)
	for _, name := range []string{"run_command", "job_output", "job_status", "job_kill"} {
		if _, ok := tb.SourceOf[name]; !ok {
			t.Fatalf("主机形态应装配 %s（warnings=%s）", name, strings.Join(tb.Warnings, "\n"))
		}
	}
	if !strings.Contains(strings.Join(tb.Warnings, "\n"), "宿主机直接执行") {
		t.Fatalf("主机形态应发非沙箱诚实 warning: %s", strings.Join(tb.Warnings, "\n"))
	}
	// 开关关（存量缺省）→ 恒不装配（既有行为零变化）
	ag2, _ := st.CreateAgent(&store.Agent{Name: "hx-off", ToolApproval: "all", WorkDir: workDir})
	tb2 := asm.assembleOnly(context.Background(), t, ag2)
	if _, ok := tb2.SourceOf["run_command"]; ok {
		t.Fatal("host_exec 关不应装配 run_command（世界外）")
	}
	// 开关开但审批缺失 → warning
	ag3, _ := st.CreateAgent(&store.Agent{Name: "hx-noappr", WorkDir: workDir, HostExec: true})
	tb3 := asm.assembleOnly(context.Background(), t, ag3)
	if _, ok := tb3.SourceOf["run_command"]; ok {
		t.Fatal("审批档缺失不应装配 run_command（主机形态同三前置）")
	}
	if !strings.Contains(strings.Join(tb3.Warnings, "\n"), "审批档未启用") {
		t.Fatalf("缺审批应如实 warning: %s", strings.Join(tb3.Warnings, "\n"))
	}
	// 开关开但目录缺失 → warning
	ag4, _ := st.CreateAgent(&store.Agent{Name: "hx-noworkdir", ToolApproval: "all", HostExec: true})
	tb4 := asm.assembleOnly(context.Background(), t, ag4)
	if _, ok := tb4.SourceOf["run_command"]; ok {
		t.Fatal("无 work_dir 不应装配 run_command（主机形态）")
	}
	if !strings.Contains(strings.Join(tb4.Warnings, "\n"), "绑定目录") {
		t.Fatalf("缺目录应如实 warning: %s", strings.Join(tb4.Warnings, "\n"))
	}
	// 沙箱世界内 host_exec 开关不改变沙箱形态（世界内不看本开关——口径不变）
	t.Setenv("SANDBOX_EXEC_WORLD", "1")
	ag5, _ := st.CreateAgent(&store.Agent{Name: "hx-sandbox", ToolApproval: "all", WorkDir: workDir, HostExec: true})
	tb5 := asm.assembleOnly(context.Background(), t, ag5)
	if _, ok := tb5.SourceOf["run_command"]; !ok {
		t.Fatal("沙箱世界内应装配 run_command")
	}
	for _, jt := range []string{"job_output", "job_status", "job_kill"} {
		if _, ok := tb5.SourceOf[jt]; ok {
			t.Fatalf("沙箱世界不应装配 job 工具（%s）", jt)
		}
	}
	if strings.Contains(strings.Join(tb5.Warnings, "\n"), "宿主机直接执行") {
		t.Fatal("沙箱世界内不应发主机形态 warning")
	}
}
