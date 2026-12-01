package tool

// REQ-629-178f/M437：文件编辑与读取基础件单测——
//   edit_file：唯一替换/未命中/多命中带行号零写入/replace_all/越界/新建拒绝/审批归类；
//   read_file 分页：offset/limit 边界+续读提示；
//   grep/glob 增强：跳过 dist、命中与路径上限提升。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	einotool "github.com/cloudwego/eino/components/tool"
)

func lg629Root(t *testing.T) (string, DirToolDeps) {
	t.Helper()
	root := t.TempDir()
	return root, DirToolDeps{Root: root}
}

func lg629Invoke(t *testing.T, bt einotool.BaseTool, args string) string {
	t.Helper()
	it, ok := bt.(einotool.InvokableTool)
	if !ok {
		t.Fatal("工具未实现 InvokableTool")
	}
	out, err := it.InvokableRun(context.Background(), args)
	if err != nil {
		t.Fatalf("InvokableRun: %v", err)
	}
	return out
}

func lg629Write(t *testing.T, deps DirToolDeps, args string) {
	t.Helper()
	wt, err := NewWriteFileTool(deps)
	if err != nil {
		t.Fatal(err)
	}
	it, ok := wt.(einotool.InvokableTool)
	if !ok {
		t.Fatal("write_file 未实现 InvokableTool")
	}
	if _, err := it.InvokableRun(context.Background(), args); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// TestEditFileUniqueReplace 唯一命中替换成功。
func TestEditFileUniqueReplace(t *testing.T) {
	_, deps := lg629Root(t)
	et, err := NewEditFileTool(deps)
	if err != nil {
		t.Fatal(err)
	}
	lg629Write(t, deps, `{"path":"a.txt","content":"line1\nport = 3000\nline3\n"}`)
	out := lg629Invoke(t, et, `{"path":"a.txt","old_string":"port = 3000","new_string":"port = 8080"}`)
	if !strings.Contains(out, `"replaced":1`) || strings.Contains(out, `"error"`) {
		t.Fatalf("唯一替换应成功: %s", out)
	}
	b, _ := os.ReadFile(filepath.Join(deps.Root, "a.txt"))
	if !strings.Contains(string(b), "port = 8080") || strings.Contains(string(b), "port = 3000") {
		t.Fatalf("替换未生效: %s", b)
	}
}

// TestEditFileMiss 命中零处：回执未命中提示、零写入。
func TestEditFileMiss(t *testing.T) {
	_, deps := lg629Root(t)
	et, _ := NewEditFileTool(deps)
	lg629Write(t, deps, `{"path":"a.txt","content":"hello"}`)
	out := lg629Invoke(t, et, `{"path":"a.txt","old_string":"world","new_string":"x"}`)
	if !strings.Contains(out, "未命中") {
		t.Fatalf("未命中应回执提示: %s", out)
	}
	b, _ := os.ReadFile(filepath.Join(deps.Root, "a.txt"))
	if string(b) != "hello" {
		t.Fatalf("未命中不得写入: %s", b)
	}
}

// TestEditFileAmbiguous 多命中：回执命中行号（line_hint）且零写入；replace_all 全替。
func TestEditFileAmbiguous(t *testing.T) {
	_, deps := lg629Root(t)
	et, _ := NewEditFileTool(deps)
	lg629Write(t, deps, `{"path":"m.txt","content":"use x here\nkeep x\nand x again\n"}`)
	out := lg629Invoke(t, et, `{"path":"m.txt","old_string":"x","new_string":"y"}`)
	if !strings.Contains(out, "命中 3 处") || !strings.Contains(out, "line_hint") {
		t.Fatalf("多命中应回执处数+行号: %s", out)
	}
	if strings.Contains(out, `"replaced"`) {
		t.Fatalf("多命中不得写入: %s", out)
	}
	b, _ := os.ReadFile(filepath.Join(deps.Root, "m.txt"))
	if !strings.Contains(string(b), "use x here") {
		t.Fatalf("多命中零写入被破坏: %s", b)
	}
	out2 := lg629Invoke(t, et, `{"path":"m.txt","old_string":"x","new_string":"y","replace_all":true}`)
	if !strings.Contains(out2, `"replaced":3`) {
		t.Fatalf("replace_all 应替换 3 处: %s", out2)
	}
}

// TestEditFileGuardrails 新建拒绝/相同串拒绝/空 old_string/越界。
func TestEditFileGuardrails(t *testing.T) {
	_, deps := lg629Root(t)
	et, _ := NewEditFileTool(deps)
	if out := lg629Invoke(t, et, `{"path":"new.txt","old_string":"a","new_string":"b"}`); !strings.Contains(out, "文件不存在") {
		t.Fatalf("新建应拒绝并指路 write_file: %s", out)
	}
	lg629Write(t, deps, `{"path":"a.txt","content":"abc"}`)
	if out := lg629Invoke(t, et, `{"path":"a.txt","old_string":"abc","new_string":"abc"}`); !strings.Contains(out, "相同") {
		t.Fatalf("相同串应拒绝: %s", out)
	}
	if out := lg629Invoke(t, et, `{"path":"a.txt","old_string":"","new_string":"b"}`); !strings.Contains(out, "old_string") {
		t.Fatalf("空 old_string 应拒绝: %s", out)
	}
	if out := lg629Invoke(t, et, `{"path":"../escape.txt","old_string":"a","new_string":"b"}`); !strings.Contains(out, "不合法") && !strings.Contains(out, "越界") {
		t.Fatalf("越界路径应拒绝: %s", out)
	}
}

// TestEditFileDangerClass edit_file 归写类 danger 档（审批对齐 write_file）。
func TestEditFileDangerClass(t *testing.T) {
	if !IsDangerousTool("edit_file") {
		t.Fatal("edit_file 应入 danger 档危险清单")
	}
	for _, ro := range []string{"grep", "glob", "read_file"} {
		if IsDangerousTool(ro) {
			t.Fatalf("只读工具 %s 不应入 danger 档", ro)
		}
	}
}

// TestReadFilePagination 分页：默认整读/offset 中段/limit 超上限回落。
func TestReadFilePagination(t *testing.T) {
	_, deps := lg629Root(t)
	rt, err := NewDirReadFileTool(deps)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for i := 1; i <= 50; i++ {
		lines = append(lines, "row-"+strings.Repeat("0", 3)+string(rune('a'+i%26)))
	}
	content := strings.Join(lines, "\n") + "\n"
	escaped := strings.ReplaceAll(content, "\n", "\\n")
	lg629Write(t, deps, `{"path":"big.txt","content":"`+escaped+`"}`)
	// 默认整读（≤上限）
	out := lg629Invoke(t, rt, `{"path":"big.txt"}`)
	if strings.Contains(out, "offset=") {
		t.Fatalf("50 行整读不应分页: %.200s", out)
	}
	// offset 中段
	out = lg629Invoke(t, rt, `{"path":"big.txt","offset":20,"limit":5}`)
	if !strings.Contains(out, "offset=25") || !strings.Contains(out, "第 20-24 行") {
		t.Fatalf("offset 分页提示不符: %.400s", out)
	}
	// limit 超上限回落 2000
	out = lg629Invoke(t, rt, `{"path":"big.txt","limit":99999}`)
	if strings.Contains(out, "offset=") {
		t.Fatalf("limit 回落 2000 后 50 行应整读: %.200s", out)
	}
}

// TestGrepGlobEnhanced grep 跳过 dist；上限常量对齐 REQ-629。
func TestGrepGlobEnhanced(t *testing.T) {
	_, deps := lg629Root(t)
	if err := os.MkdirAll(filepath.Join(deps.Root, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deps.Root, "dist", "bundle.js"), []byte("needle in dist"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deps.Root, "src.txt"), []byte("needle in src"), 0o644); err != nil {
		t.Fatal(err)
	}
	gt, _ := NewGrepTool(deps)
	out := lg629Invoke(t, gt, `{"pattern":"needle"}`)
	if !strings.Contains(out, "src.txt") || strings.Contains(out, "bundle.js") {
		t.Fatalf("grep 应跳过 dist: %s", out)
	}
	if grepMaxHits != 250 || globMaxPaths != 1000 {
		t.Fatalf("上限常量应对齐 REQ-629: hits=%d paths=%d", grepMaxHits, globMaxPaths)
	}
}
