package oxigraph

// REQ-626-6059/M434-6059 EnsureImage 镜像就绪预检单测：假 DOCKER_BIN 三态——
// ①本地在位（image inspect 0）→ 就绪不再拉取；②本地缺失但拉取成功（inspect 1 → pull 0）→
// 就绪（fresh 环境首次取货路径）；③本地缺失且拉取失败（镜像源 403）→ 快速失败交调用方降级。
// 沿 docker_stop_test.go 假 docker CLI 先例；windows 走 .cmd 批处理（os/exec 经 cmd /c 包装，
// CRLF 必须——LF 批处理解析碎裂），其余走 sh 脚本，零外部 docker 依赖。

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func writeFakeDocker(t *testing.T, inspectCode, pullCode int, pullErr string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "docker")
	if runtime.GOOS == "windows" {
		// info 成功（DockerAvailable 探测形态）/image inspect 按 inspectCode/pull 按 pullCode
		script := strings.Join([]string{
			"@echo off",
			"if /i \"%~1\"==\"image\" exit /b " + strconv.Itoa(inspectCode),
			"if /i \"%~1\"==\"pull\" echo " + pullErr + " 1>&2",
			"if /i \"%~1\"==\"pull\" exit /b " + strconv.Itoa(pullCode),
			"echo v27.0.0",
			"exit /b 0",
		}, "\r\n") + "\r\n"
		if err := os.WriteFile(bin+".cmd", []byte(script), 0o644); err != nil {
			t.Fatal(err)
		}
		return bin + ".cmd"
	}
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"image\" ]; then exit " + strconv.Itoa(inspectCode) + "; fi\n" +
		"if [ \"$1\" = \"pull\" ]; then echo \"" + pullErr + "\" >&2; exit " + strconv.Itoa(pullCode) + "; fi\n" +
		"echo v27.0.0\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestEnsureImage(t *testing.T) {
	cases := []struct {
		name        string
		inspectCode int
		pullCode    int
		wantErr     string
	}{
		{"本地在位即就绪", 0, 1, ""},
		{"缺失但拉取成功", 1, 0, ""},
		{"缺失且拉取失败", 1, 1, "403 Forbidden"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bin := writeFakeDocker(t, c.inspectCode, c.pullCode, "unexpected status from HEAD request: 403 Forbidden")
			t.Setenv("DOCKER_BIN", bin)
			err := EnsureImage(context.Background())
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("期望就绪，实际 %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("期望拉取失败错误")
			}
			for _, want := range []string{"拉取失败", c.wantErr} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("错误应含 %q，实际 %q", want, err.Error())
				}
			}
		})
	}
}
