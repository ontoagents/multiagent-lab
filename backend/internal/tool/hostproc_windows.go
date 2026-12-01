//go:build windows

// REQ-630-041f/M438：主机命令进程组助手（Windows 侧）——沿 companion/procgroup_windows 同构
// 在 tool 包内复刻（companion 依赖 chat，tool 不能反向引入）。Windows 无进程组概念：
// setHostProcGroup 空、CREATE_NO_WINDOW 防闪窗；整树终止=taskkill /F /T。
package tool

import (
	"os/exec"
	"strconv"
	"syscall"
)

// killNoWindow CREATE_NO_WINDOW：服务进程派生 taskkill 不闪控制台窗（沿 companion 先例）。
const killNoWindow = 0x08000000

// setHostProcGroup Windows 无进程组——空操作（整树终止由 killHostProcTree 的 taskkill /T 承载）
// + 隐藏控制台窗（后台 job 不闪窗）。
func setHostProcGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: killNoWindow}
}

// killHostProcTree taskkill /F /T 整树终止（job_kill/超时收尾）。
func killHostProcTree(pid int) error {
	cmd := exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(pid))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: killNoWindow}
	return cmd.Run()
}
