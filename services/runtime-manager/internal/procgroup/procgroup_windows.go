//go:build windows

// Package procgroup 子进程组启停的跨平台最小封装（REQ-321 Windows 移植）。
// Windows 无进程组信号：graceful 用 taskkill /PID（投递 WM_CLOSE，控制台程序通常忽略），
// 非优雅用 taskkill /F /T（等价 unix 负 PID 组杀的整树终止）。引擎停止语义由调用方的
// 「宽限等待 + 超时强杀」阶梯承载，与 unix 行为对齐。
package procgroup

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

// CREATE_NO_WINDOW：服务进程派生 taskkill 不闪控制台窗。
const createNoWindow = 0x08000000

// SetPgid Windows 无进程组概念，空操作（整树终止由 Kill 的 taskkill /T 承载）。
func SetPgid(cmd *exec.Cmd) {}

// taskkillCmd 解析 taskkill 可执行文件：System32 绝对路径优先（不依赖运行时 PATH——
// 桌面捆绑/精简环境 PATH 变形时 PATH 查找会整级失败，REQ-481 整合轮实证），缺失回落
// PATH 查找（非标准 Windows 目录布局兜底）。
func taskkillCmd() string {
	if root := os.Getenv("SystemRoot"); root != "" {
		abs := filepath.Join(root, "System32", "taskkill.exe")
		if _, err := os.Stat(abs); err == nil {
			return abs
		}
	}
	return "taskkill"
}

// Kill 终止进程树：graceful=true 试 taskkill（WM_CLOSE），false 直接 taskkill /F /T。
// taskkill 整体不可用（绝对路径与 PATH 双双落空）时回退 os.Process.Kill 单进程终止——
// 零外部命令依赖（Windows 无真优雅信号，graceful 档语义由 stop.go 宽限阶梯承载；引擎
// 进程无孙辈，单杀好于不杀——回退前进程完全不会被终止，LOCK/数据文件句柄残留）。
func Kill(pid int, graceful bool) error {
	args := []string{"/PID", strconv.Itoa(pid)}
	if !graceful {
		args = append([]string{"/F", "/T"}, args...)
	}
	cmd := exec.Command(taskkillCmd(), args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	if err := cmd.Run(); err == nil {
		return nil
	}
	p, perr := os.FindProcess(pid)
	if perr != nil {
		return perr
	}
	return p.Kill()
}
