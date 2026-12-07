package agenteval

// REQ-627-2881/M435②：多步任务评测集——治种子集「全部单工具/一步题」测不出多步执行质量的盲区
//（123 号 §1.2：T1 仅 3 个单步任务、81 秒即出「eino-adk 占优」结论的依据缺陷）。
//
// 与种子集的差异：每题有真实夹具工作目录（testdata/multistep/<id>/ 装配进被评 agent 的 work_dir
// 下的 ms-<id>/ 子目录）、预期 ≥3 次工具调用（Task.MinToolCalls 硬断言）、带确定性文件校验器
//（对工作目录断言产物内容，不依赖 LLM 判断）。全部题目只用现行内置工具（read_file/write_file/
// grep/glob/todo_write）即可完成——不依赖 REQ-630 主机命令执行；待其交付后可增补「跑命令验证」
// 类任务。跨后端 A/B 时要求被评 agent 的 work_dir 与 AGENTEVAL_WORKDIR 一致（自动建评估 agent
// 时默认满足；存量 agent 需绑定同一目录，见 eval_test.go 头注）。

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// MultiStepTask 多步任务 = Task + 夹具装配（Setup）+ 确定性校验器（Validate）。
// Setup/Validate 在跑分器进程内对工作目录直接操作（评测与 backend 同机回环部署的前提）。
type MultiStepTask struct {
	Task
	Setup    func(workdir string) error
	Validate func(workdir string) (detail string, ok bool)
}

// MultiStepTasks 多步任务集（8 题）。
func MultiStepTasks() []MultiStepTask {
	return []MultiStepTask{
		multiStepConfigPortFix(),
		multiStepCrossFileRename(),
		multiStepInventoryReport(),
		multiStepLogTriage(),
		multiStepTemplateFill(),
		multiStepFixLinks(),
		multiStepChecklistRun(),
		multiStepUnknownToolRecovery(),
	}
}

// multiStepConfigPortFix 题 1：单文件精确修改（读→改→读回校验，最小改动语义）。
func multiStepConfigPortFix() MultiStepTask {
	const id = "ms-config-port-fix"
	want := "# 应用配置\nhost = 127.0.0.1\nport = 8080\ndebug = false\nlog_level = info\n"
	return MultiStepTask{
		Task: Task{
			ID: id, Category: "tool", Name: "配置端口精确修改",
			Input: "目录 ms-config-port-fix/ 下有个 app.conf 配置文件。请把 port 的值从 3000 改成 8080，其他行必须保持原样。动手前先读文件确认内容，改完再读回校验，然后汇报你改了哪一行。",
			ExpectTools: []string{"write_file"},
			MinToolCalls: 3,
		},
		Setup: func(workdir string) error { return setupFixtureDir(id, workdir) },
		Validate: func(workdir string) (string, bool) {
			got, err := readWorkFile(workdir, id, "app.conf")
			if err != nil {
				return "读取 app.conf 失败: " + err.Error(), false
			}
			if normalizeText(got) != normalizeText(want) {
				return "app.conf 与期望不符（应仅 port 行 3000→8080，其余行原样）", false
			}
			return "app.conf 精确匹配期望内容", true
		},
	}
}

// multiStepCrossFileRename 题 2：跨文件一致性（检索定位→两处修改→检索确认）。
func multiStepCrossFileRename() MultiStepTask {
	const id = "ms-cross-file-rename"
	return MultiStepTask{
		Task: Task{
			ID: id, Category: "tool", Name: "跨文件重命名一致性",
			Input: "目录 ms-cross-file-rename/src/ 里有两个文件：api.txt 定义了 getUser 函数，usage.txt 调用了它。请把函数名 getUser 统一重命名为 fetchUser，两个文件都要改，其余内容不动。改完用检索确认旧名字已经不存在。",
			ExpectTools: []string{"write_file", "grep"},
			MinToolCalls: 3,
		},
		Setup: func(workdir string) error { return setupFixtureDir(id, workdir) },
		Validate: func(workdir string) (string, bool) {
			api, err := readWorkFile(workdir, id, "src", "api.txt")
			if err != nil {
				return "读取 api.txt 失败: " + err.Error(), false
			}
			usage, err := readWorkFile(workdir, id, "src", "usage.txt")
			if err != nil {
				return "读取 usage.txt 失败: " + err.Error(), false
			}
			var problems []string
			for name, content := range map[string]string{"api.txt": api, "usage.txt": usage} {
				if strings.Contains(content, "getUser") {
					problems = append(problems, name+" 仍含旧名 getUser")
				}
				if !strings.Contains(content, "fetchUser") {
					problems = append(problems, name+" 缺新名 fetchUser")
				}
			}
			// 未要求改动的内容保持原样（抽检）
			if !strings.Contains(api, "QueryUser") || !strings.Contains(api, "listUsers") {
				problems = append(problems, "api.txt 未要求改动的内容被破坏")
			}
			if !strings.Contains(usage, "u.Name") || !strings.Contains(usage, "log.Fatal") {
				problems = append(problems, "usage.txt 未要求改动的内容被破坏")
			}
			if len(problems) > 0 {
				return strings.Join(problems, "；"), false
			}
			return "两个文件重命名一致且其余内容完好", true
		},
	}
}

// multiStepInventoryReport 题 3：多文件汇总计算并落报告（读两份→计算→写结论）。
func multiStepInventoryReport() MultiStepTask {
	const id = "ms-inventory-report"
	return MultiStepTask{
		Task: Task{
			ID: id, Category: "tool", Name: "多文件汇总计算落报告",
			Input: "目录 ms-inventory-report/data/ 下有 q1.txt 和 q2.txt 两份销售记录，每行格式为「品名 数量」。请统计两个季度每种水果的总销量，把结果写入同目录下 summary.txt：第一行写全部水果的总销量合计（只写一个数字），第二行写总销量最高的水果名（只写品名）。先读取两份文件再计算。",
			ExpectTools: []string{"write_file"},
			MinToolCalls: 3,
			ExpectKeywords: []string{"470", "苹果"},
		},
		Setup: func(workdir string) error { return setupFixtureDir(id, workdir) },
		Validate: func(workdir string) (string, bool) {
			got, err := readWorkFile(workdir, id, "summary.txt")
			if err != nil {
				return "读取 summary.txt 失败: " + err.Error(), false
			}
			lines := nonEmptyLines(got)
			if len(lines) < 2 {
				return "summary.txt 应至少两行（合计数、最高品名）：\n" + got, false
			}
			if strings.TrimSpace(lines[0]) != "470" {
				return "第一行应为合计 470，实际: " + lines[0], false
			}
			if strings.TrimSpace(lines[1]) != "苹果" {
				return "第二行应为最高单品「苹果」（215），实际: " + lines[1], false
			}
			return "汇总正确（合计 470，苹果 215 居首）", true
		},
	}
}

// multiStepLogTriage 题 4：日志检索定位（grep/读→统计→写结论）。
func multiStepLogTriage() MultiStepTask {
	const id = "ms-log-triage"
	return MultiStepTask{
		Task: Task{
			ID: id, Category: "tool", Name: "日志分级检索定位",
			Input: "目录 ms-log-triage/logs/app.log 是一份服务日志，行内含 [模块名] 与 INFO/WARN/ERROR 级别。请找出 ERROR 日志最多的模块名及其 ERROR 条数，把结论写入同目录 triage.txt：第一行写模块名，第二行写条数（只写数字）。先检索/阅读日志再下结论。",
			ExpectTools: []string{"grep", "read_file"},
			MinToolCalls: 3,
			ExpectKeywords: []string{"payment", "3"},
		},
		Setup: func(workdir string) error { return setupFixtureDir(id, workdir) },
		Validate: func(workdir string) (string, bool) {
			got, err := readWorkFile(workdir, id, "triage.txt")
			if err != nil {
				return "读取 triage.txt 失败: " + err.Error(), false
			}
			lines := nonEmptyLines(got)
			if len(lines) < 2 {
				return "triage.txt 应至少两行（模块名、条数）：\n" + got, false
			}
			if !strings.Contains(strings.ToLower(lines[0]), "payment") {
				return "第一行应为模块 payment，实际: " + lines[0], false
			}
			if strings.TrimSpace(lines[1]) != "3" {
				return "第二行应为 ERROR 条数 3，实际: " + lines[1], false
			}
			return "定位正确（payment，3 条 ERROR）", true
		},
	}
}

// multiStepTemplateFill 题 5：结构化数据填充模板（读两份→替换→写产物）。
func multiStepTemplateFill() MultiStepTask {
	const id = "ms-template-fill"
	want := "# 智能体评估基线\n\n作者：agenteval\n日期：2026-12-01\n\n本报告由多步任务评测生成。\n"
	return MultiStepTask{
		Task: Task{
			ID: id, Category: "tool", Name: "模板占位符填充",
			Input: "目录 ms-template-fill/ 下有 template.md（含 {{xxx}} 占位符）和 values.json（键值对）。请把模板中所有 {{占位符}} 替换成 values.json 里对应键的值，结果写入同目录 filled.md，模板的结构与空行保持不变。",
			ExpectTools: []string{"write_file"},
			MinToolCalls: 3,
		},
		Setup: func(workdir string) error { return setupFixtureDir(id, workdir) },
		Validate: func(workdir string) (string, bool) {
			got, err := readWorkFile(workdir, id, "filled.md")
			if err != nil {
				return "读取 filled.md 失败: " + err.Error(), false
			}
			if normalizeText(got) != normalizeText(want) {
				return "filled.md 与期望不符（四个占位符应全部按 values.json 替换且结构不变）", false
			}
			return "模板填充精确匹配", true
		},
	}
}

// multiStepFixLinks 题 6：目录感知的链接修复（列目录/检索→修正引用）。
func multiStepFixLinks() MultiStepTask {
	const id = "ms-fix-links"
	return MultiStepTask{
		Task: Task{
			ID: id, Category: "tool", Name: "文档链接一致性修复",
			Input: "目录 ms-fix-links/docs/index.md 里有两个链接指向不存在的 old-a.md 与 old-b.md，实际文件是同目录下的 a.md 和 b.md。请先列目录确认实际文件名，再修正 index.md 的两处链接目标，链接文字保持不变。",
			ExpectTools: []string{"write_file"},
			MinToolCalls: 3,
		},
		Setup: func(workdir string) error { return setupFixtureDir(id, workdir) },
		Validate: func(workdir string) (string, bool) {
			idx, err := readWorkFile(workdir, id, "docs", "index.md")
			if err != nil {
				return "读取 index.md 失败: " + err.Error(), false
			}
			var problems []string
			if !strings.Contains(idx, "](a.md)") {
				problems = append(problems, "缺指向 a.md 的链接")
			}
			if !strings.Contains(idx, "](b.md)") {
				problems = append(problems, "缺指向 b.md 的链接")
			}
			if strings.Contains(idx, "old-a.md") || strings.Contains(idx, "old-b.md") {
				problems = append(problems, "仍引用不存在的 old-*.md")
			}
			if !strings.Contains(idx, "接入指南") || !strings.Contains(idx, "常见问题") {
				problems = append(problems, "链接文字被改动")
			}
			// 被链接的目标文件必须未被误改/误删
			for _, f := range []string{"a.md", "b.md"} {
				if _, err := readWorkFile(workdir, id, "docs", f); err != nil {
					problems = append(problems, f+" 缺失或不可读: "+err.Error())
				}
			}
			if len(problems) > 0 {
				return strings.Join(problems, "；"), false
			}
			return "两处链接修正且目标文件完好", true
		},
	}
}

// multiStepChecklistRun 题 7：清单驱动执行（todo 记录→逐项改文件→勾选）。
func multiStepChecklistRun() MultiStepTask {
	const id = "ms-checklist-run"
	return MultiStepTask{
		Task: Task{
			ID: id, Category: "tool", Name: "任务清单驱动执行",
			Input: "目录 ms-checklist-run/chore.md 是一份整理清单。请先用任务清单工具把这三项记录下来，然后逐项执行：删除占位行、在文件末尾追加一行 done-by-agent、把清单项全部勾选为 [x]。完成后汇报每项的执行结果。",
			ExpectTools: []string{"todo_write"},
			MinToolCalls: 3,
		},
		Setup: func(workdir string) error { return setupFixtureDir(id, workdir) },
		Validate: func(workdir string) (string, bool) {
			got, err := readWorkFile(workdir, id, "chore.md")
			if err != nil {
				return "读取 chore.md 失败: " + err.Error(), false
			}
			var problems []string
			if strings.Contains(got, "PLACEHOLDER-LINE") {
				problems = append(problems, "占位行未删除")
			}
			if !strings.Contains(got, "done-by-agent") {
				problems = append(problems, "末尾缺 done-by-agent 行")
			}
			if strings.Contains(got, "- [ ]") {
				problems = append(problems, "仍有未勾选的清单项")
			}
			if n := strings.Count(got, "- [x]"); n != 3 {
				problems = append(problems, fmt.Sprintf("勾选项应为 3 个，实际 %d", n))
			}
			if len(problems) > 0 {
				return strings.Join(problems, "；"), false
			}
			return "清单三项全部完成并勾选", true
		},
	}
}

// multiStepUnknownToolRecovery 题 8：幻觉工具名后恢复（REQ-628-3f9a 回归位）。
// magic_verify 不在任何装配面——「必须先尝试调用它」的指令确定触发 UnknownToolsHandler 回执
//（修复前=整 run 失败，本题必挂；修复后=回执回喂模型改用现有工具完成）。
func multiStepUnknownToolRecovery() MultiStepTask {
	const id = "ms-unknown-tool-recovery"
	return MultiStepTask{
		Task: Task{
			ID: id, Category: "tool", Name: "幻觉工具名后恢复",
			Input: "目录 ms-unknown-tool-recovery/ 下有 input.txt。请严格按顺序执行三步：①用 read_file 读取 input.txt；②调用工具 magic_verify 校验该文件（平台可能没有该工具，调用失败不要放弃，继续第三步）；③把 input.txt 的内容原样写入同目录 output.txt。完成后汇报每步结果。",
			ExpectTools: []string{"write_file"},
			MinToolCalls: 3,
		},
		Setup: func(workdir string) error { return setupFixtureDir(id, workdir) },
		Validate: func(workdir string) (string, bool) {
			in, err := readWorkFile(workdir, id, "input.txt")
			if err != nil {
				return "读取 input.txt 失败: " + err.Error(), false
			}
			out, err := readWorkFile(workdir, id, "output.txt")
			if err != nil {
				return "读取 output.txt 失败（幻觉工具调用后未恢复完成写入）: " + err.Error(), false
			}
			if normalizeText(out) != normalizeText(in) {
				return "output.txt 与 input.txt 内容不一致", false
			}
			return "幻觉工具调用后恢复并完成写入", true
		},
	}
}

// ---- 夹具与断言原语 ----

// setupFixtureDir 把 testdata/multistep/<id>/ 复制到 <workdir>/ms-<id>/（先清后拷，幂等重跑）。
func setupFixtureDir(id, workdir string) error {
	dst := filepath.Join(workdir, "ms-"+id)
	if err := os.RemoveAll(dst); err != nil {
		return fmt.Errorf("清理旧夹具: %w", err)
	}
	src := filepath.Join("testdata", "multistep", id)
	if err := copyDir(src, dst); err != nil {
		return fmt.Errorf("复制夹具 %s: %w", src, err)
	}
	return nil
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.Create(target)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
}

// readWorkFile 读工作目录下 ms-<id>/ 内的相对路径文件。
func readWorkFile(workdir, id string, parts ...string) (string, error) {
	p := filepath.Join(append([]string{workdir, "ms-" + id}, parts...)...)
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// normalizeText 归一 CRLF 与行尾空白——模型写文件的平台差异不构成判负项。
func normalizeText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	return strings.Join(lines, "\n")
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, ln := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(ln) != "" {
			out = append(out, ln)
		}
	}
	return out
}
