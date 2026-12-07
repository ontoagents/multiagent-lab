//go:build !windows

// REQ-630-041f/M438：主机命令进程组助手（unix 侧）——沿 companion/procgroup_unix 同构在
// tool 包内复刻（companion 依赖 chat，tool 不能反向引入）：子进程独立进程组，终止=组信号。
package tool

import (
	"os/exec"
	"syscall"
)

// setHostProcGroup 子进程置独立进程组（组信号终止前提）。
func setHostProcGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// killHostProcTree 组信号终止（SIGKILL——job_kill 为硬终止语义，无宽限态）。
func killHostProcTree(pid int) error {
	return syscall.Kill(-pid, syscall.SIGKILL)
}
