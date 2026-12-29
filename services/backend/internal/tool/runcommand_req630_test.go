package tool

// REQ-630-041f/M438 单测（tool 层）：主机 run_command 形态——构造闸/退出码数据化/保尾/
// 超时转后台/后台 job 三工具；keepTail/hostExitNote 纯函数。跨平台：shell 经 hostShell()
// 自适应（sh -c / cmd /C），sleep 类时序用例在非 sh 语义下如实 skip（不留假绿）。

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"
	"time"

	einotool "github.com/cloudwego/eino/components/tool"
)

func hx630ShellCmd(shVer, cmdVer string) (string, bool) {
	if _, arg, label := hostShell(); label == "sh -c" {
		_ = arg
		return shVer, true
	}
	_ = runtime.GOOS
	return cmdVer, true
}

// TestHostRunCommandGate 构造双保险：无世界无开关拒绝；HostExec 开关即过。
func TestHostRunCommandGate(t *testing.T) {
	t.Setenv("SANDBOX_EXEC_WORLD", "")
	if _, err := NewRunCommandTool(RunCommandDeps{}); err == nil {
		t.Fatal("无世界无开关应拒绝")
	}
	bt, err := NewRunCommandTool(RunCommandDeps{HostExec: true})
	if err != nil {
		t.Fatalf("host_exec 开关应可实例化: %v", err)
	}
	if _, ok := bt.(einotool.InvokableTool); !ok {
		t.Fatal("应为 Invokable 形态")
	}
}

// TestHostRunCommandExec 执行/退出码数据化/workdir。
func TestHostRunCommandExec(t *testing.T) {
	t.Setenv("SANDBOX_EXEC_WORLD", "")
	wd := t.TempDir()
	bt, err := NewRunCommandTool(RunCommandDeps{WorkDir: wd, HostExec: true})
	if err != nil {
		t.Fatal(err)
	}
	it := bt.(einotool.InvokableTool)
	args, _ := json.Marshal(map[string]any{"command": "echo hx-ok"})
	out, err := it.InvokableRun(context.Background(), string(args))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "hx-ok") || !strings.Contains(out, `"exit_code":0`) {
		t.Fatalf("echo 应成功: %s", out)
	}
	cmdStr, ok := hx630ShellCmd("exit 3", "cmd /c exit 3")
	if !ok {
		t.Skip("无可用 shell 语义")
	}
	if _, arg, _ := hostShell(); arg == "-c" {
		args, _ = json.Marshal(map[string]any{"command": cmdStr})
	} else { // 已是 cmd /C 完整命令形态
		args, _ = json.Marshal(map[string]any{"command": strings.TrimPrefix(cmdStr, "cmd ")})
	}
	out = lg629Invoke(t, bt, string(args))
	if !strings.Contains(out, `"exit_code":3`) || !strings.Contains(out, "[exit code: 3]") {
		t.Fatalf("非零退出码应数据化回喂: %s", out)
	}
}

// TestHostRunCommandTimeoutPromotes 超时→124+转后台 job（产物不丢）。
func TestHostRunCommandTimeoutPromotes(t *testing.T) {
	t.Setenv("SANDBOX_EXEC_WORLD", "")
	if _, _, label := hostShell(); label != "sh -c" {
		t.Skip("时序用例依赖 sh 语义（sleep）；cmd 形态不跑假绿")
	}
	wd := t.TempDir()
	bt, _ := NewRunCommandTool(RunCommandDeps{WorkDir: wd, HostExec: true})
	it := bt.(einotool.InvokableTool)
	args, _ := json.Marshal(map[string]any{"command": "sleep 5", "timeout_sec": 1})
	out, err := it.InvokableRun(context.Background(), string(args))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"exit_code":124`) || !strings.Contains(out, "job_id") {
		t.Fatalf("超时应 124+转后台: %s", out)
	}
	var m map[string]any
	_ = json.Unmarshal([]byte(out), &m)
	jid, _ := m["job_id"].(string)
	jot, _ := NewJobOutputTool()
	jo := jot.(einotool.InvokableTool)
	waitArgs, _ := json.Marshal(map[string]any{"job_id": jid, "wait_sec": 3})
	res := lg629Invoke(t, jo, string(waitArgs))
	if !strings.Contains(res, `"status":"done"`) {
		t.Fatalf("job_output 应等到 done: %s", res)
	}
}

// TestHostBackgroundJobs 后台启动→job_output 等待→job_status→job_kill。
func TestHostBackgroundJobs(t *testing.T) {
	t.Setenv("SANDBOX_EXEC_WORLD", "")
	if _, _, label := hostShell(); label != "sh -c" {
		t.Skip("时序用例依赖 sh 语义；cmd 形态不跑假绿")
	}
	wd := t.TempDir()
	bt, _ := NewRunCommandTool(RunCommandDeps{WorkDir: wd, HostExec: true})
	args, _ := json.Marshal(map[string]any{"command": "echo bg-done", "run_in_background": true})
	out := lg629Invoke(t, bt, string(args))
	var m map[string]any
	_ = json.Unmarshal([]byte(out), &m)
	jid, _ := m["job_id"].(string)
	if jid == "" {
		t.Fatalf("后台应返回 job_id: %s", out)
	}
	jot, _ := NewJobOutputTool()
	jo := jot.(einotool.InvokableTool)
	waitArgs, _ := json.Marshal(map[string]any{"job_id": jid, "wait_sec": 10})
	res := lg629Invoke(t, jo, string(waitArgs))
	if !strings.Contains(res, "bg-done") || !strings.Contains(res, `"exit_code":0`) {
		t.Fatalf("job_output 应取回输出: %s", res)
	}
	jst, _ := NewJobStatusTool()
	js := jst.(einotool.InvokableTool)
	res = lg629Invoke(t, js, `{"job_id":"`+jid+`"}`)
	if !strings.Contains(res, `"status":"done"`) {
		t.Fatalf("job_status 应 done: %s", res)
	}
	// lost 语义（未知 id）
	res = lg629Invoke(t, js, `{"job_id":"hostj-nonexistent"}`)
	if !strings.Contains(res, `"status":"lost"`) {
		t.Fatalf("未知 id 应如实 lost: %s", res)
	}
	// kill：长任务启动后终止
	args, _ = json.Marshal(map[string]any{"command": "sleep 30", "run_in_background": true})
	out = lg629Invoke(t, bt, string(args))
	_ = json.Unmarshal([]byte(out), &m)
	jid2, _ := m["job_id"].(string)
	jk, _ := NewJobKillTool()
	jkill := jk.(einotool.InvokableTool)
	res = lg629Invoke(t, jkill, `{"job_id":"`+jid2+`"}`)
	if !strings.Contains(res, "killing") {
		t.Fatalf("job_kill 应发终止信号: %s", res)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		res = lg629Invoke(t, js, `{"job_id":"`+jid2+`"}`)
		if strings.Contains(res, `"status":"killed"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job 应被终止为 killed: %s", res)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestHostKeepTail 保尾纯函数。
func TestHostKeepTail(t *testing.T) {
	long := strings.Repeat("a", 70000)
	got := keepTail(long, 64000)
	if len([]rune(got)) > 64000+40 || !strings.Contains(got, "头部截断") {
		t.Fatalf("keepTail 应保尾并标注: len=%d", len([]rune(got)))
	}
	if keepTail("short", 100) != "short" {
		t.Fatal("短文本应原样")
	}
	if !strings.Contains(hostExitNote(2), "[exit code: 2]") || hostExitNote(0) != "" {
		t.Fatal("hostExitNote 语义不符")
	}
}
