// REQ-666-9ef5/M476-9ef5 delete_file 删除原语单测：文件/空目录/递归目录/非空目录人话拒绝/
// 路径越界/授权根本身/符号链接逃逸——双闸（词法 SafeJoin + 符号链接实路径校验）逐闸覆盖。
// 夹具复用 filetools_req629_test 的 lg629Root/lg629Invoke（同包同族）。
package tool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	einotool "github.com/cloudwego/eino/components/tool"
)

func newDelete665(t *testing.T) (einotool.BaseTool, string) {
	t.Helper()
	root, deps := lg629Root(t)
	dt, err := NewDeleteFileTool(deps)
	if err != nil {
		t.Fatal(err)
	}
	return dt, root
}

func TestDeleteFilePrimitive(t *testing.T) {
	dt, root := newDelete665(t)
	lg629Write(t, DirToolDeps{Root: root}, `{"path":"a.txt","content":"hello"}`)
	lg629Write(t, DirToolDeps{Root: root}, `{"path":"d/keep.txt","content":"keep"}`)
	lg629Write(t, DirToolDeps{Root: root}, `{"path":"d/inner/x.txt","content":"x"}`)

	// 删文件
	if out := lg629Invoke(t, dt, `{"path":"a.txt"}`); !strings.Contains(out, `"deleted":true`) || strings.Contains(out, `"error"`) {
		t.Fatalf("删文件应成功: %s", out)
	}
	if _, err := os.Stat(filepath.Join(root, "a.txt")); !os.IsNotExist(err) {
		t.Fatalf("文件应已删除: %v", err)
	}
	// 删空目录（无需 recursive）
	if err := os.Mkdir(filepath.Join(root, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out := lg629Invoke(t, dt, `{"path":"empty"}`); !strings.Contains(out, `"deleted":true`) {
		t.Fatalf("删空目录应成功: %s", out)
	}
	// 非空目录未带 recursive → 人话拒绝且零删除
	if out := lg629Invoke(t, dt, `{"path":"d"}`); !strings.Contains(out, "目录非空") || !strings.Contains(out, "recursive") {
		t.Fatalf("非空目录应拒绝并给指引: %s", out)
	}
	if _, err := os.Stat(filepath.Join(root, "d", "keep.txt")); err != nil {
		t.Fatalf("拒绝时不应删除: %v", err)
	}
	// 递归删除
	if out := lg629Invoke(t, dt, `{"path":"d","recursive":true}`); !strings.Contains(out, `"deleted":true`) {
		t.Fatalf("递归删除应成功: %s", out)
	}
	if _, err := os.Stat(filepath.Join(root, "d")); !os.IsNotExist(err) {
		t.Fatalf("目录应已删除: %v", err)
	}
	// 目标不存在：不报删除成功
	if out := lg629Invoke(t, dt, `{"path":"nope.txt"}`); strings.Contains(out, `"deleted":true`) {
		t.Fatalf("不存在目标不应报删除成功: %s", out)
	}
}

func TestDeleteFileGuards(t *testing.T) {
	dt, root := newDelete665(t)
	lg629Write(t, DirToolDeps{Root: root}, `{"path":"in.txt","content":"in"}`)
	// 词法越界
	if out := lg629Invoke(t, dt, `{"path":"../outside.txt"}`); !strings.Contains(out, "不合法") && !strings.Contains(out, "越界") {
		t.Fatalf(".. 越界应拒绝: %s", out)
	}
	// 授权根本身
	if out := lg629Invoke(t, dt, `{"path":"."}`); !strings.Contains(out, "授权根") {
		t.Fatalf("删除授权根应拒绝: %s", out)
	}
	// 符号链接逃逸：根外目标经链接不可删、链接删除拒绝后原文件仍在
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "evil")); err != nil {
		t.Skip("符号链接不可用（Windows 无特权）：", err)
	}
	if out := lg629Invoke(t, dt, `{"path":"evil"}`); !strings.Contains(out, "授权根之外") {
		t.Fatalf("符号链接逃逸应拒绝: %s", out)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("根外目标不应被删除: %v", err)
	}
}
