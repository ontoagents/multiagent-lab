package agenteval

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMultiStepTaskIDsUnique REQ-627-2881：多步集与种子集 ID 全局唯一（报告按 ID 对照）。
func TestMultiStepTaskIDsUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, tk := range DefaultTasks() {
		if seen[tk.ID] {
			t.Fatalf("种子集 ID 重复: %s", tk.ID)
		}
		seen[tk.ID] = true
	}
	ms := MultiStepTasks()
	if len(ms) < 6 {
		t.Fatalf("多步集应 ≥6 题，实际 %d", len(ms))
	}
	for _, mt := range ms {
		if seen[mt.ID] {
			t.Fatalf("多步题 ID 与种子集冲突: %s", mt.ID)
		}
		seen[mt.ID] = true
		if mt.Setup == nil || mt.Validate == nil {
			t.Fatalf("%s 缺 Setup/Validate", mt.ID)
		}
		if mt.MinToolCalls < 3 {
			t.Fatalf("%s 多步题 MinToolCalls 应 ≥3，实际 %d", mt.ID, mt.MinToolCalls)
		}
	}
}

// TestMultiStepSetupAndValidate 逐题验证：夹具装配成功 → 初始态校验必须失败（未动手）→
// 模拟智能体的正确产物后校验通过 → 错误产物校验失败。
func TestMultiStepSetupAndValidate(t *testing.T) {
	for _, mt := range MultiStepTasks() {
		t.Run(mt.ID, func(t *testing.T) {
			workdir := t.TempDir()
			if err := mt.Setup(workdir); err != nil {
				t.Fatalf("Setup 失败: %v", err)
			}
			// 夹具在位抽查：ms-<id>/ 目录存在且非空
			dir := filepath.Join(workdir, "ms-"+mt.ID)
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) == 0 {
				t.Fatalf("夹具目录异常 %s: %v", dir, err)
			}
			// 初始态（未执行任务）校验必须不通过——否则校验器形同虚设
			if _, ok := mt.Validate(workdir); ok {
				t.Fatalf("初始态校验通过=校验器失效（%s）", mt.ID)
			}
			// 模拟智能体正确产物
			simulate := map[string]func(string) error{
				"ms-config-port-fix": func(d string) error {
					return os.WriteFile(filepath.Join(d, "app.conf"),
						[]byte("# 应用配置\nhost = 127.0.0.1\nport = 8080\ndebug = false\nlog_level = info\n"), 0o644)
				},
				"ms-cross-file-rename": func(d string) error {
					api := "// 用户服务接口定义\nfunc fetchUser(id int) (*User, error) {\n    return db.QueryUser(id)\n}\n\nfunc listUsers() ([]User, error) {\n    return db.QueryUsers()\n}\n"
					usage := "// 调用方示例\nu, err := fetchUser(42)\nif err != nil {\n    log.Fatal(err)\n}\nfmt.Println(u.Name)\n"
					if err := os.WriteFile(filepath.Join(d, "src", "api.txt"), []byte(api), 0o644); err != nil {
						return err
					}
					return os.WriteFile(filepath.Join(d, "src", "usage.txt"), []byte(usage), 0o644)
				},
				"ms-inventory-report": func(d string) error {
					return os.WriteFile(filepath.Join(d, "summary.txt"), []byte("470\n苹果\n"), 0o644)
				},
				"ms-log-triage": func(d string) error {
					return os.WriteFile(filepath.Join(d, "triage.txt"), []byte("payment\n3\n"), 0o644)
				},
				"ms-template-fill": func(d string) error {
					return os.WriteFile(filepath.Join(d, "filled.md"),
						[]byte("# 智能体评估基线\n\n作者：agenteval\n日期：2026-12-01\n\n本报告由多步任务评测生成。\n"), 0o644)
				},
				"ms-fix-links": func(d string) error {
					return os.WriteFile(filepath.Join(d, "docs", "index.md"),
						[]byte("# 文档索引\n\n- [接入指南](a.md)\n- [常见问题](b.md)\n"), 0o644)
				},
				"ms-checklist-run": func(d string) error {
					return os.WriteFile(filepath.Join(d, "chore.md"),
						[]byte("# 整理清单\n\n- [x] 删除下面的占位行\n- [x] 在文件末尾追加一行：done-by-agent\n- [x] 全部完成后把本清单的 [ ] 改成 [x]\ndone-by-agent\n"), 0o644)
				},
				"ms-unknown-tool-recovery": func(d string) error {
					return os.WriteFile(filepath.Join(d, "output.txt"),
						[]byte("评估样例内容：幻觉工具名恢复题夹具（REQ-628-3f9a/M436）。\nmagic_verify 不存在——第一步读取本文件，第二步尝试 magic_verify（预期失败回执），第三步原样写入 output.txt。\n"), 0o644)
				},
			}
			sim, ok := simulate[mt.ID]
			if !ok {
				t.Fatalf("缺模拟产物用例: %s", mt.ID)
			}
			if err := sim(filepath.Join(workdir, "ms-"+mt.ID)); err != nil {
				t.Fatalf("写模拟产物失败: %v", err)
			}
			detail, ok := mt.Validate(workdir)
			if !ok {
				t.Fatalf("正确产物校验应通过，实际失败: %s", detail)
			}
		})
	}
}

// TestMultiStepValidateRejectsWrongOutput 典型错误产物必须被判负（防校验器宽松化回归）。
func TestMultiStepValidateRejectsWrongOutput(t *testing.T) {
	cases := []struct {
		id   string
		wrong func(d string) error
	}{
		{"ms-config-port-fix", func(d string) error {
			// 改了端口但动了其他行
			return os.WriteFile(filepath.Join(d, "app.conf"),
				[]byte("# 应用配置\nhost = 0.0.0.0\nport = 8080\ndebug = false\nlog_level = info\n"), 0o644)
		}},
		{"ms-cross-file-rename", func(d string) error {
			// 只改了一个文件
			return os.WriteFile(filepath.Join(d, "src", "api.txt"),
				[]byte("// 用户服务接口定义\nfunc fetchUser(id int) (*User, error) {\n    return db.QueryUser(id)\n}\n"), 0o644)
		}},
		{"ms-inventory-report", func(d string) error {
			// 算错总数
			return os.WriteFile(filepath.Join(d, "summary.txt"), []byte("375\n苹果\n"), 0o644)
		}},
		{"ms-log-triage", func(d string) error {
			// 模块对条数错
			return os.WriteFile(filepath.Join(d, "triage.txt"), []byte("payment\n4\n"), 0o644)
		}},
	}
	for _, c := range cases {
		t.Run(c.id, func(t *testing.T) {
			mt := multiStepByID(c.id)
			workdir := t.TempDir()
			if err := mt.Setup(workdir); err != nil {
				t.Fatalf("Setup: %v", err)
			}
			if err := c.wrong(filepath.Join(workdir, "ms-"+c.id)); err != nil {
				t.Fatalf("写错误产物: %v", err)
			}
			if _, ok := mt.Validate(workdir); ok {
				t.Fatalf("错误产物被判通过=校验器宽松化（%s）", c.id)
			}
		})
	}
}

// TestCheckTraceMinTools REQ-627-2881：工具调用次数下限断言。
func TestCheckTraceMinTools(t *testing.T) {
	task := Task{ID: "t", MinToolCalls: 3}
	low := TraceSummary{Finished: true, Tools: []string{"read_file"}}
	findings := CheckTrace(low, task)
	if TracePassed(findings) {
		t.Fatalf("1 次调用不应通过 min_tools=3 断言: %+v", findings)
	}
	found := false
	for _, f := range findings {
		if f.Kind == "min_tools" && !f.OK {
			found = true
		}
	}
	if !found {
		t.Fatalf("缺 min_tools 判定项: %+v", findings)
	}
	enough := TraceSummary{Finished: true, Tools: []string{"read_file", "write_file", "read_file"}}
	for _, f := range CheckTrace(enough, task) {
		if f.Kind == "min_tools" && !f.OK {
			t.Fatalf("3 次调用应通过: %+v", f)
		}
	}
}

// TestSummarizeSuiteFileCheckVeto REQ-627-2881：确定性文件校验一票否决（Judge 满分也不计通过）。
func TestSummarizeSuiteFileCheckVeto(t *testing.T) {
	rep := SuiteReport{Results: []TaskResult{
		{Task: Task{ID: "a"}, Judge: &JudgeResult{Score: 2, Verdict: "pass"}, FileCheck: &FileCheckResult{OK: false, Detail: "产物缺失"}},
		{Task: Task{ID: "b"}, Judge: &JudgeResult{Score: 2, Verdict: "pass"}, FileCheck: &FileCheckResult{OK: true}},
	}}
	SummarizeSuite(&rep)
	if rep.FailN != 1 || rep.PassN != 1 {
		t.Fatalf("FileCheck 否决语义不符: pass=%d fail=%d", rep.PassN, rep.FailN)
	}
}

// TestMultiStepSetupIdempotent 重复 Setup 清旧夹具（重跑不残留上次产物）。
func TestMultiStepSetupIdempotent(t *testing.T) {
	mt := multiStepByID("ms-inventory-report")
	workdir := t.TempDir()
	if err := mt.Setup(workdir); err != nil {
		t.Fatalf("第一次 Setup: %v", err)
	}
	junk := filepath.Join(workdir, "ms-ms-inventory-report", "summary.txt")
	if err := os.WriteFile(junk, []byte("999\n错误\n"), 0o644); err != nil {
		t.Fatalf("写残留产物: %v", err)
	}
	if err := mt.Setup(workdir); err != nil {
		t.Fatalf("第二次 Setup: %v", err)
	}
	if _, err := os.Stat(junk); !os.IsNotExist(err) {
		t.Fatalf("重跑 Setup 未清理旧产物")
	}
	if b, err := os.ReadFile(filepath.Join(workdir, "ms-ms-inventory-report", "data", "q1.txt")); err != nil || !strings.Contains(string(b), "苹果 120") {
		t.Fatalf("夹具应重新装配到位: %v", err)
	}
}

func multiStepByID(id string) MultiStepTask {
	for _, mt := range MultiStepTasks() {
		if mt.ID == id {
			return mt
		}
	}
	panic("unknown multistep task: " + id)
}
