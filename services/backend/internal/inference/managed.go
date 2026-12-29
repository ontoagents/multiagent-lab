package inference

// REQ-670：外部推理后端托管安装——托管目录与探测序扩展。
//
// 演进 REQ-450「引导安装非代为安装」：单二进制形态（官方 release 分平台单资产＋官方
// 校验和可验）升级为一键托管安装；npm/pip 等复杂形态维持引导（installHints 不变）。
// 托管目录落 <DB 同级>/bin/（web dev=backend/data/bin/），沿 companion/legacy.go 与
// runtime-manager 引擎侧 data/bin 先例。探测序=托管目录优先→PATH 兜底：平台 pin 的
// 已验证版本优先于用户 PATH 任意版本（服务部署 PATH 缺失是托管安装主收益场景；与
// 引擎侧「PATH 优先」序刻意不同，差异理由见 01 §3.43）。

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/ontoagents/ontoagents/backend/internal/fsutil"
)

// managedBinDir 托管安装目录（进程启动注入；空=未启用，探测纯走 PATH）。
var managedBinDir string

// SetManagedBinDir 注入托管安装目录（main 启动调用：<DB 同级>/bin）。
func SetManagedBinDir(dir string) { managedBinDir = dir }

// ManagedBinDir 托管安装目录读取（空=未启用托管安装）。
func ManagedBinDir() string { return managedBinDir }

// exeSuffix Windows 可执行后缀（runtime.GOOS 判定——托管二进制落盘名解析）。
func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// managedBinaryPath 托管目录内可执行文件解析：存在且为可执行文件才命中
//（未启用/未安装返回空串——调用方回落 PATH）。
func managedBinaryPath(fileBase string) string {
	if managedBinDir == "" {
		return ""
	}
	p := filepath.Join(managedBinDir, fileBase+exeSuffix())
	if st, err := os.Stat(p); err == nil && fsutil.IsExecutableFile(st) {
		return p
	}
	return ""
}

// resolveBinary CLI 适配器可执行解析：托管目录优先（REQ-670）→ PATH 候选名依次兜底。
// 三处消费口径统一（Probe/Run/LookPath——顺修 Run 原只试 bin[0] 与 Probe 候选序的休眠差异）。
func (c *cliAdapter) resolveBinary() (string, error) {
	if p := managedBinaryPath(c.bin[0]); p != "" {
		return p, nil
	}
	for _, b := range c.bin {
		if p, err := exec.LookPath(b); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("未找到 %q（未安装或未加入 PATH）", c.bin[0])
}
