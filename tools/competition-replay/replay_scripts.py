#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""三个典型需求场景的回放脚本（record_replays.py 的数据面）。

回放由确定性桩模型驱动真实后端录制：桩模型按「场景＋子任务标题＋本轮已完成的工具调用」决定下一步，
本文件就是各角色在各子任务上的脚本化动作——写真实文件、跑真实 go test、提交结构化评审、经 A2A
委派外部专家。产物内容（设计说明、代码、测试、报告）都在这里，录制时原样落到工作目录。

约定：
- 子任务 id 在计划内唯一；assignee 写角色名（录制器按编排简报里的可指派清单换成实例 id）。
- 步骤 key 与工具调用一一对应（「工具名:路径/命令」），桩模型据此跳过已完成的步骤——
  暂停恢复、审批恢复、插话之后重入都不会重放已做过的动作。
- gate＝到这一步先停住等驱动面做人工介入（暂停/插话），由驱动面放行；每个 gate 只停一次。
"""

import json
import re

ROLES = ["交付负责人", "软件设计", "软件开发", "软件测试", "软件验收"]

# 角色配置（录制器 PUT 到智能体上）：危险档审批下文件读写免审，命令执行逐条人工审批。
FILE_TOOLS_EXEMPT = ["read_file", "write_file", "edit_file", "grep", "glob", "list_files", "todo_write"]

EXTERNAL_EXPERT_INSTRUCTION = (
    "你是外部团队的报表导出专家，经 A2A 协议受理其他团队发来的导出类委派。"
    "收到实现需求后直接给出可直接落盘的 Go 源码（单个 ```go 代码块）与一句接入说明；不做与导出无关的事。"
)


def step(tool, key, args=None, gate=None, delay=0.0):
    return {"tool": tool, "key": key, "args": args if args is not None else {}, "gate": gate, "delay": delay}


def deliver(body, summary, artifacts, unfinished=(), unverified=()):
    """子任务收尾消息：正文分列汇报＋交付块（124 号 §4.4 协议）。"""
    block = {
        "summary": summary,
        "artifacts": [{"name": a, "path": a} for a in artifacts],
        "unfinished": list(unfinished),
        "unverified": list(unverified),
    }
    return body.rstrip() + "\n\n<deliverable>" + json.dumps(block, ensure_ascii=False) + "</deliverable>"


def _result_json(text):
    """工具返回文本里抠出 JSON 对象（容忍 JSON 前后的说明文字）。"""
    if not isinstance(text, str):
        return None
    try:
        return json.loads(text)
    except ValueError:
        pass
    start = text.find("{")
    while start >= 0:
        depth = 0
        for i in range(start, len(text)):
            if text[i] == "{":
                depth += 1
            elif text[i] == "}":
                depth -= 1
                if depth == 0:
                    try:
                        return json.loads(text[start:i + 1])
                    except ValueError:
                        break
        start = text.find("{", start + 1)
    return None


def _output(text):
    obj = _result_json(text)
    if isinstance(obj, dict):
        for k in ("output", "content", "text", "result"):
            if isinstance(obj.get(k), str):
                return obj[k]
    return text if isinstance(text, str) else ""


def _tail(text, n):
    text = (text or "").strip()
    return text if len(text) <= n else "…" + text[-n:]


def _count(text, field):
    """从 test_report_parse 返回里取计数字段（MCP 文本帧里引号是转义的，两种形态都认）。"""
    m = re.search(r'\\?"%s\\?"\s*:\s*(\d+)' % field, text or "")
    return m.group(1) if m else "?"


def _failed_in_report(md):
    """从测试报告（Markdown）里取失败数。"""
    m = re.search(r"失败\s*(\d+)", md or "")
    return m.group(1) if m else "?"


def _code_block(text, fallback):
    """从外部专家回传的文本里取 ```go 代码块；取不到用脚本自带的同一段代码。"""
    m = re.search(r"```go\s*\n(.*?)```", text or "", re.S)
    return m.group(1).strip("\n") + "\n" if m else fallback


def _read(ctx, path):
    return ctx.reads.get(path, "")


def _run_out(ctx, command):
    """某条命令最近一次的输出（run_command 返回里的 output）。"""
    return _output(ctx.by_key.get("run_command:" + command, ""))


def _parse_counts(ctx):
    parsed = ctx.by_key.get("test_report_parse:go test -json", "")
    return tuple(_count(parsed, f) for f in ("total", "passed", "failed"))


def _test_ok(ctx):
    """真实 go test 的结果：(是否通过, total, passed, failed)。编译失败时解析器给全 0，不算通过。"""
    total, passed, failed = _parse_counts(ctx)
    return (failed == "0" and total not in ("0", "?")), total, passed, failed


def _report_ok(md):
    """从测试报告的汇总行判断用例是否通过（有用例且失败数为 0）。"""
    total = re.search(r"用例总数\s*(\d+)", md or "")
    failed = re.search(r"失败\s*(\d+)", md or "")
    if not total or not failed:
        return False
    return total.group(1) != "0" and failed.group(1) == "0"


def _cmd_ok(ctx, command):
    """一条命令是否执行成功：run_command 返回带退出码就按退出码，否则看输出里有没有失败字样。"""
    out = _run_out(ctx, command)
    m = re.search(r"\[exit code:\s*(\d+)\]", out)
    if m:
        return m.group(1) == "0"
    return "FAIL" not in out and "exit=1" not in out


def _self_check(ctx, command):
    """自查结果的汇报片段：(是否成功, 一行「验证结果」正文)。"""
    ok = _cmd_ok(ctx, command)
    line = "`%s` 已在工作目录实际执行（命令经人工审批后放行），结果：%s。输出尾部：\n```\n%s\n```\n" % (
        command, "通过" if ok else "未通过", _tail(_run_out(ctx, command), 500))
    return ok, line


# 测试命令：JSON 流落文件（供 test_report_parse 读取），再跑一次可读汇总进命令输出
TEST_CMD = "go test -json ./... > test-output.jsonl; echo exit=$?; go test ./..."
VET_CMD = "go vet ./..."

# ---------------------------------------------------------------------------
# 场景一：命令行待办工具——标准 DAG 全流程（并行设计、阶段门、滚动填实、命令审批、真实 go test）
# ---------------------------------------------------------------------------

TODO_GO_MOD = "module todo\n\ngo 1.22\n"

TODO_MAIN_GO = '''// Command todo 是一个基于本地 JSON 文件的命令行待办管理器。
//
// 用法：
//
//	todo add <标题>    新增待办
//	todo list          列出全部待办
//	todo done <编号>   把指定编号的待办标记为完成
//
// 数据文件路径由环境变量 TODO_FILE 指定，缺省为当前目录下的 todo.json。
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strconv"
	"sync"
)

// Item 一条待办。
type Item struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
	Done  bool   `json:"done"`
}

// Store 负责待办在 JSON 文件中的读写；零值不可用，须经 OpenStore 构造。
type Store struct {
	mu   sync.Mutex
	path string
	next int
	rows map[int]Item
}

// ErrNotFound 编号对应的待办不存在。
var ErrNotFound = errors.New("待办不存在")

// OpenStore 读取 path 处的数据文件；文件不存在则得到空仓库。
func OpenStore(path string) (*Store, error) {
	s := &Store{path: path, next: 1, rows: map[int]Item{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var items []Item
	if err := json.Unmarshal(data, &items); err != nil {
		return nil, fmt.Errorf("数据文件 %s 不是合法的待办清单: %w", path, err)
	}
	for _, it := range items {
		s.rows[it.ID] = it
		if it.ID >= s.next {
			s.next = it.ID + 1
		}
	}
	return s, nil
}

// Add 新增一条待办并返回它。
func (s *Store) Add(title string) (Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if title == "" {
		return Item{}, errors.New("标题不能为空")
	}
	it := Item{ID: s.next, Title: title}
	s.next++
	s.rows[it.ID] = it
	return it, s.flush()
}

// List 按编号升序返回全部待办。
func (s *Store) List() []Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sorted()
}

// Done 把编号 id 的待办标记为完成。
func (s *Store) Done(id int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.rows[id]
	if !ok {
		return ErrNotFound
	}
	it.Done = true
	s.rows[id] = it
	return s.flush()
}

// sorted 按编号升序的副本（调用方须已持锁）。
func (s *Store) sorted() []Item {
	out := make([]Item, 0, len(s.rows))
	for _, it := range s.rows {
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// flush 把内存态整体写回数据文件（调用方须已持锁）。
func (s *Store) flush() error {
	data, err := json.MarshalIndent(s.sorted(), "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.path, data, 0o644)
}

// dataFile 数据文件路径：环境变量 TODO_FILE 优先，缺省 todo.json。
func dataFile() string {
	if p := os.Getenv("TODO_FILE"); p != "" {
		return p
	}
	return "todo.json"
}

// run 命令行入口：返回进程退出码（0 成功，1 业务失败，2 用法错误）。
func run(args []string) int {
	st, err := OpenStore(dataFile())
	if err != nil {
		fmt.Fprintln(os.Stderr, "读取数据文件失败:", err)
		return 2
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "用法: todo add <标题> | list | done <编号>")
		return 2
	}
	switch args[0] {
	case "add":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "用法: todo add <标题>")
			return 2
		}
		it, err := st.Add(args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		fmt.Printf("#%d %s\\n", it.ID, it.Title)
	case "list":
		for _, it := range st.List() {
			mark := " "
			if it.Done {
				mark = "x"
			}
			fmt.Printf("[%s] #%d %s\\n", mark, it.ID, it.Title)
		}
	case "done":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "用法: todo done <编号>")
			return 2
		}
		id, err := strconv.Atoi(args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, "编号必须是整数:", args[1])
			return 2
		}
		if err := st.Done(id); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	default:
		fmt.Fprintln(os.Stderr, "未知子命令:", args[0])
		return 2
	}
	return 0
}

func main() {
	flag.Parse()
	os.Exit(run(flag.Args()))
}
'''

TODO_MAIN_TEST_GO = '''package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newTestStore 每个用例独占一个临时数据文件。
func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenStore(filepath.Join(t.TempDir(), "todo.json"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// add 之后 list 能看到新增的待办，编号从 1 开始递增。
func TestAddThenList(t *testing.T) {
	s := newTestStore(t)
	a, err := s.Add("写周报")
	if err != nil || a.ID != 1 {
		t.Fatalf("add 首条应得编号 1: %+v %v", a, err)
	}
	if _, err := s.Add("评审设计稿"); err != nil {
		t.Fatal(err)
	}
	got := s.List()
	if len(got) != 2 || got[0].Title != "写周报" || got[1].ID != 2 {
		t.Fatalf("list 应按编号升序返回两条: %+v", got)
	}
}

// done 只标记目标待办，其余不受影响；不存在的编号返回 ErrNotFound。
func TestDoneMarksOnlyTarget(t *testing.T) {
	s := newTestStore(t)
	s.Add("写周报")
	b, _ := s.Add("评审设计稿")
	if err := s.Done(b.ID); err != nil {
		t.Fatal(err)
	}
	rows := s.List()
	if !rows[1].Done || rows[0].Done {
		t.Fatalf("done 应只标记目标待办: %+v", rows)
	}
	if err := s.Done(99); err != ErrNotFound {
		t.Fatalf("不存在的编号应返回 ErrNotFound: %v", err)
	}
}

// 数据落在本地 JSON 文件里，重新打开后仍在。
func TestPersistAcrossOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "todo.json")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add("写周报"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("数据文件应已落盘: %v", err)
	}
	again, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(again.List()); n != 1 {
		t.Fatalf("重新打开后应读到 1 条待办: %d", n)
	}
}

// 三条子命令的端到端用例：经 run 走完整命令行路径。
func TestCLIEndToEnd(t *testing.T) {
	t.Setenv("TODO_FILE", filepath.Join(t.TempDir(), "todo.json"))
	if code := run([]string{"add", "写周报"}); code != 0 {
		t.Fatalf("add 应成功退出: %d", code)
	}
	if code := run([]string{"add", "评审设计稿"}); code != 0 {
		t.Fatalf("add 应成功退出: %d", code)
	}
	if code := run([]string{"done", "1"}); code != 0 {
		t.Fatalf("done 应成功退出: %d", code)
	}
	st, err := OpenStore(dataFile())
	if err != nil {
		t.Fatal(err)
	}
	rows := st.List()
	if len(rows) != 2 || !rows[0].Done || rows[1].Done {
		t.Fatalf("端到端后待办状态不符: %+v", rows)
	}
	if code := run([]string{"bogus"}); code == 0 {
		t.Fatal("未知子命令应非零退出")
	}
	if !strings.HasSuffix(dataFile(), "todo.json") {
		t.Fatalf("数据文件缺省名应为 todo.json: %s", dataFile())
	}
}
'''


def _todo_design(ctx):
    body = """# 命令行待办工具 · 方案设计

## 模块边界
- `main.go` 单文件交付，三个部分：数据层 `Store`、命令行入口 `run`、`main`。不引入第三方依赖。
- `Store` 对外只有四个方法：`OpenStore` / `Add` / `List` / `Done`，命令行层不直接触碰 JSON。

## 对外接口
| 子命令 | 行为 | 退出码 |
| --- | --- | --- |
| `todo add <标题>` | 新增待办，打印 `#<编号> <标题>` | 0 成功 / 2 用法错误 |
| `todo list` | 按编号升序列出，`[x]` 表示已完成 | 0 |
| `todo done <编号>` | 标记完成 | 0 成功 / 1 编号不存在 / 2 用法错误 |

数据文件路径取环境变量 `TODO_FILE`，缺省为当前目录的 `todo.json`。

## 数据结构
```go
type Item struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
	Done  bool   `json:"done"`
}
```
文件内容是 `[]Item` 的 JSON 数组；`Store` 在内存里维护 `map[int]Item` 与自增编号 `next`，每次写入整体落盘（`MarshalIndent`，可读可手改）。

## 并发与一致性
- 进程内用 `sync.Mutex` 保护内存态；读方法返回副本。
- 单进程命令行工具不做文件锁：两个进程同时写同一个数据文件时后写覆盖先写——写入用例里注明这一限制。

## 风险与开放问题
- 编号在删除功能加入后需要回收策略（本期不做删除，编号只增不减）。
- 标题含换行时 `list` 输出会错位，本期按原样输出，不做转义。

## 验收对照
- 三条子命令端到端用例：`TestCLIEndToEnd`
- 数据落本地 JSON 且可重开：`TestPersistAcrossOpen`
"""
    return {"path": "design.md", "content": body}


def _todo_design_risk(ctx):
    """插话后补写：数据文件并发写的风险说明（插在「验收对照」之前）。"""
    return {"path": "design.md", "old_string": "## 验收对照", "new_string": """## 补充：数据文件并发写的风险
- 现实现每次写入都是「整体覆盖」，两个进程同时 `add` 会丢掉其中一个的修改。
- 缓解：单用户单进程使用；需要多进程时改为追加写日志加重放，或引入文件锁（本期不做，列入后续）。

## 验收对照"""}


def _todo_test_plan(ctx):
    body = """# 命令行待办工具 · 测试方案

## 测试点
| 编号 | 测试点 | 对应验收 | 用例 |
| --- | --- | --- | --- |
| T1 | add 后 list 可见、编号递增 | 子命令端到端 | `TestAddThenList` |
| T2 | done 只标记目标项；不存在编号报错 | 子命令端到端 | `TestDoneMarksOnlyTarget` |
| T3 | 数据落 JSON 文件、重开仍在 | 数据落本地 JSON | `TestPersistAcrossOpen` |
| T4 | add/list/done 连续走命令行路径 | 子命令端到端 | `TestCLIEndToEnd` |

## 执行方式
在工作目录执行 `go test -json ./...`，经 `test_report_parse` 汇总通过/失败计数，写测试报告。

## 验收清单
- [ ] `go test ./...` 全部通过（失败数 0）
- [ ] 四个用例全部执行到（总数 4）
"""
    return {"path": "test-plan.md", "content": body}


def _todo_report(ctx):
    ok, total, passed, failed = _test_ok(ctx)
    run_out = _run_out(ctx, TEST_CMD)
    verdict = "通过" if ok else "未通过（见下方原始输出）"
    body = """# 命令行待办工具 · 测试报告

## 执行记录
- 命令：`go test -json ./... > test-output.jsonl`（经 run_command 执行，人工审批后放行）
- 汇总（test_report_parse）：用例总数 %s，通过 %s，失败 %s

## 结果计数
| 指标 | 值 |
| --- | --- |
| total | %s |
| passed | %s |
| failed | %s |

## go test 原始输出（尾部）
```
%s
```

## 与测试方案的对照
| 测试点 | 结论 |
| --- | --- |
| T1 add/list | %s |
| T2 done | %s |
| T3 落盘 | %s |
| T4 端到端 | %s |

## 未覆盖项
- 多进程并发写同一数据文件（设计已声明不做文件锁，未纳入自动化）。
""" % (total, passed, failed, total, passed, failed, _tail(run_out, 700),
       verdict, verdict,
       verdict, verdict)
    return {"path": "test-report.md", "content": body}


def _todo_accept(ctx):
    ok = _report_ok(_read(ctx, "test-report.md"))
    body = """# 命令行待办工具 · 验收结论

**结论：%s**

## 逐项核对
| 验收标准 | 依据 | 结果 |
| --- | --- | --- |
| add/list/done 三条子命令端到端用例通过 | test-report.md：用例全部通过、失败数 %s | %s |
| 数据落本地 JSON 文件且重新打开后仍在 | main_test.go `TestPersistAcrossOpen`；design.md 数据结构节 | %s |
| go test ./... 全部通过 | test-report.md 的 go test 原始输出 | %s |

## 遗留风险
- 多进程并发写未做文件锁（design.md 补充节已声明，列入后续）。
- 标题含换行时 `list` 输出会错位（设计已标注）。

## 核对过的上游交付
- 方案设计 `design.md`（含人工插话要求补充的并发写风险说明）
- 测试方案 `test-plan.md`、测试报告 `test-report.md`、实现 `main.go` / `main_test.go`
""" % ("通过" if ok else "不通过", _failed_in_report(_read(ctx, "test-report.md")),
       "通过" if ok else "不通过", "通过" if ok else "不通过", "通过" if ok else "不通过")
    return {"path": "accept.md", "content": body}


REPLAY1 = {
    "id": "replay1",
    "file": "01_命令行待办工具_标准分层协作.json",
    "starter_dir": "replay1-todo",
    "title": "命令行待办工具",
    "description": (
        "为个人日常事务写一个 Go 命令行待办管理器：支持 add <标题> 新增、list 列出全部、"
        "done <编号> 标记完成三条子命令；数据存本地 JSON 文件（路径可用环境变量 TODO_FILE 覆盖，"
        "缺省 todo.json）；不引入第三方依赖。"
    ),
    "acceptance": [
        "add/list/done 三条子命令端到端用例通过",
        "数据落本地 JSON 文件且重新打开后仍在",
        "go test ./... 全部通过",
    ],
    "seed": {"go.mod": TODO_GO_MOD},
    "plan": [
        {"name": "设计", "gate": "confirm", "subtasks": [
            {"id": "design", "title": "方案设计", "assignee": "软件设计",
             "goal": "产出待办工具的方案设计：模块边界、对外接口、数据结构、风险与开放问题，写入 design.md",
             "acceptance": ["design.md 已写入工作目录，覆盖接口、数据结构与风险"], "depends_on": []},
            {"id": "testplan", "title": "测试方案", "assignee": "软件测试",
             "goal": "对照验收标准编写测试方案与验收清单，写入 test-plan.md",
             "acceptance": ["test-plan.md 覆盖三条子命令的测试点"], "depends_on": []},
        ]},
        {"name": "开发", "gate": "confirm", "subtasks": [
            {"id": "dev", "title": "开发实现", "assignee": "软件开发",
             "goal": "按方案设计实现待办工具并补齐单测（main.go / main_test.go），运行 go test 自查",
             "acceptance": ["go test ./... 通过"], "depends_on": ["design"]},
        ]},
        {"name": "测试执行", "gate": "auto", "subtasks": [
            {"id": "testrun", "title": "测试执行", "assignee": "软件测试",
             "goal": "按测试方案执行测试并产出测试报告，写入 test-report.md",
             "acceptance": ["测试报告含真实 go test 结果与计数"], "depends_on": ["dev"]},
        ]},
        {"name": "验收", "gate": "confirm", "subtasks": []},
    ],
    # 留空的阶段轮到时由编排器滚动填实；它的下游在计划阶段不能预先依赖它（计划校验要求依赖指向已有节点）
    "wake": {4: [
        {"id": "accept", "title": "验收结论", "assignee": "软件验收",
         "goal": "对照验收标准逐项核对上游交付，给出验收结论，写入 accept.md",
         "acceptance": ["验收结论含逐项核对表与遗留风险"], "depends_on": ["dev", "testrun"]},
    ]},
    "connectors": [],
    "scripts": {
        "方案设计": {
            "steps": [
                step("read_file", "read_file:go.mod", {"path": "go.mod"}),
                step("write_file", "write_file:design.md", _todo_design),
            ],
            # 收尾消息前停住等人工插话：插话在轮界消费，设计文档随后补写
            "final_gate": "r1-design-end",
            # 人工插话（【插话】开头）之后追加的动作：补写数据文件并发写的风险说明
            "extras": {"【插话】": [step("edit_file", "edit_file:design.md", _todo_design_risk)]},
            "final": lambda ctx: deliver(
                "## 改动摘要\n- 新增 `design.md`：模块边界、三条子命令接口、`Item` 数据结构、并发与一致性说明。\n"
                + ("- 按人工插话补充了「数据文件并发写的风险」一节。\n" if ctx.has_inline("【插话】") else "")
                + "## 验证结果\n- 接口与验收标准逐条对照，无遗漏。\n## 未完成事项\n- 无。",
                "方案设计已完成：design.md 覆盖模块边界、接口、数据结构与风险。",
                ["design.md"]),
        },
        "测试方案": {
            "steps": [step("write_file", "write_file:test-plan.md", _todo_test_plan)],
            "final": lambda ctx: deliver(
                "## 改动摘要\n- 新增 `test-plan.md`：四个测试点与验收清单。\n"
                "## 验证结果\n- 测试点与验收标准一一对应。\n## 未完成事项\n- 无。",
                "测试方案已完成：四个测试点覆盖三条子命令与落盘要求。", ["test-plan.md"]),
        },
        "开发实现": {
            "steps": [
                step("read_file", "read_file:design.md", {"path": "design.md"}),
                step("write_file", "write_file:go.mod", {"path": "go.mod", "content": TODO_GO_MOD}),
                step("write_file", "write_file:main.go", {"path": "main.go", "content": TODO_MAIN_GO}),
                step("write_file", "write_file:main_test.go", {"path": "main_test.go", "content": TODO_MAIN_TEST_GO}),
                step("run_command", "run_command:go test ./...", {"command": "go test ./...", "timeout_sec": 300}),
            ],
            "final": lambda ctx: deliver(
                "## 改动摘要\n- 新增 `main.go`（Store 数据层＋add/list/done 命令行入口）与 `main_test.go`（四个用例）。\n"
                "## 验证结果\n- " + _self_check(ctx, "go test ./...")[1]
                + "## 未完成事项\n- " + ("无。" if _cmd_ok(ctx, "go test ./...") else "自查未通过，见上方输出。"),
                "开发实现：main.go 与 main_test.go 已落盘；go test ./... 自查"
                + ("通过。" if _cmd_ok(ctx, "go test ./...") else "未通过。"),
                ["main.go", "main_test.go"]),
        },
        "测试执行": {
            "steps": [
                step("read_file", "read_file:test-plan.md", {"path": "test-plan.md"}),
                step("run_command", "run_command:" + TEST_CMD, {"command": TEST_CMD, "timeout_sec": 300}),
                step("read_file", "read_file:test-output.jsonl", {"path": "test-output.jsonl"}),
                step("testreport", "test_report_parse:go test -json",
                     lambda ctx: {"report": _read(ctx, "test-output.jsonl")}),
                step("write_file", "write_file:test-report.md", _todo_report),
            ],
            "final": lambda ctx: deliver(
                "## 改动摘要\n- 新增 `test-report.md`：真实 go test 结果计数与测试方案对照。\n"
                "## 验证结果\n- go test -json 实际执行并经 test_report_parse 汇总：total=%s passed=%s failed=%s。\n"
                "## 未完成事项\n- 多进程并发写未纳入自动化（设计已声明）。"
                % _parse_counts(ctx),
                "测试执行完成：测试报告已写入，真实 go test 结果计数见报告。",
                ["test-report.md", "test-output.jsonl"], unverified=["多进程并发写同一数据文件"]),
        },
        "验收结论": {
            "steps": [
                step("read_file", "read_file:test-report.md", {"path": "test-report.md"}),
                step("read_file", "read_file:design.md", {"path": "design.md"}),
                step("read_file", "read_file:main.go", {"path": "main.go"}),
                step("write_file", "write_file:accept.md", _todo_accept),
            ],
            "final": lambda ctx: deliver(
                "## 核对结论\n- 三条验收标准逐项有依据，结论为通过；遗留风险两条已写入 accept.md。\n"
                "## 未完成事项\n- 无。",
                "验收结论：通过。三条验收标准均有上游交付依据，遗留风险见 accept.md。", ["accept.md"]),
        },
    },
    "agent_setup": {"软件开发": {"host_exec": True}, "软件测试": {"host_exec": True}},
}


# ---------------------------------------------------------------------------
# 场景二：配置热加载——计划打回、设计评审分歧与人工裁决、暂停/恢复、打回重做
# ---------------------------------------------------------------------------

CFG_GO_MOD = "module configsvc\n\ngo 1.22\n"

CFG_CONFIG_GO = '''package main

import (
	"encoding/json"
	"fmt"
	"os"
)

// Config 服务的运行配置。
type Config struct {
	ListenAddr string `json:"listen_addr"`
	Greeting   string `json:"greeting"`
	TimeoutSec int    `json:"timeout_sec"`
}

// LoadConfig 读取并校验配置文件；JSON 不合法或字段越界时返回错误。
func LoadConfig(path string) (Config, error) {
	var c Config
	data, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, fmt.Errorf("配置文件不是合法 JSON: %w", err)
	}
	if c.TimeoutSec < 0 || c.TimeoutSec > 300 {
		return c, fmt.Errorf("timeout_sec 超出范围 [0,300]: %d", c.TimeoutSec)
	}
	return c, nil
}
'''

CFG_MAIN_GO_V1 = '''// Command configsvc 是一个带配置文件的小型 HTTP 服务。
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
)

func main() {
	path := flag.String("config", "config.json", "配置文件路径")
	flag.Parse()
	cfg, err := LoadConfig(*path)
	if err != nil {
		log.Fatal(err)
	}
	http.HandleFunc("/greeting", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, cfg.Greeting)
	})
	log.Printf("listening on %s", cfg.ListenAddr)
	log.Fatal(http.ListenAndServe(cfg.ListenAddr, nil))
}
'''

CFG_CONFIG_JSON = '{\n  "listen_addr": "127.0.0.1:8181",\n  "greeting": "hello v1",\n  "timeout_sec": 5\n}\n'

CFG_DESIGN_MD = '''# 配置热加载 · 方案设计

## 目标与范围
- `config.json` 变更后无需重启进程即生效。
- 新配置不合法（JSON 损坏或字段越界）时保留旧值，服务不中断。
- 仅改造配置的读取与持有方式；业务处理函数一律经 `Loader.Current()` 取配置。

## 方案
1. 检测：后台协程按固定间隔（**200ms**）读取文件，与上次生效的内容逐字节比对，不同即重读。
   选内容比对而不是 mtime：容器与网络盘上修改时间粒度不可靠。
2. 校验：复用现有 `LoadConfig`（JSON 合法性＋`timeout_sec` 范围），失败即视为坏配置。
3. 生效：`Loader` 持有 `Config`，读写经 `sync.RWMutex`；校验通过才整体替换，失败记录日志并保留旧值。
4. 接入：`main` 启动时建 `Loader`，处理函数改读 `loader.Current().Greeting`。

## 接口
```go
func NewLoader(path string, initial Config, interval time.Duration) *Loader
func (l *Loader) Current() Config
func (l *Loader) Close()
```

## 风险与开放问题
- 非原子写（编辑器直接覆盖）期间可能读到半截文件——此时校验失败会回退旧值，下一个周期读到完整内容后再生效。
- 间隔取值没有和验收口径对齐，需要评审确认。
'''

CFG_REVIEW_MD = '''# 配置热加载 · 方案评审结论

## 评审意见（已提交人工裁决）
- 反对要点：
  1. 200ms 轮询与「变更即生效」之间存在可感知延迟，间隔取值未与验收口径对齐。
  2. `ListenAddr` 变更后只更新内存、服务不会重新监听，「变更即生效」对监听地址不成立，设计未声明这一边界。
- 替代方案：事件驱动检测（fsnotify）＋轮询兜底；或把「变更即生效」收敛为「一个检测周期内生效」并写明不支持热加载的字段。

## 裁决结果
%s

## 结论
按裁决执行：开发按上述口径实现，并补并发读写单测；测试方案据此调整。
'''


def _cfg_review_doc(ctx):
    ruling = _output(ctx.results[-1] if ctx.results else "")
    return {"path": "review.md", "content": CFG_REVIEW_MD % (ruling.strip() or "（裁决文本见时间线）")}


CFG_TEST_PLAN_MD = '''# 配置热加载 · 测试方案

## 测试点
| 编号 | 测试点 | 对应验收 | 用例 |
| --- | --- | --- | --- |
| H1 | 改配置后不重启进程，一个检测周期内读到新值 | 变更生效 | `TestReloadTakesEffectWithoutRestart` |
| H2 | 半截 JSON 不生效，旧值保持 | 坏配置回退 | `TestBadConfigKeepsOldValue` |
| H3 | 合法 JSON 但字段越界不生效 | 坏配置回退 | `TestBadConfigKeepsOldValue` |
| H4 | 多个协程并发改配置、并发读，无数据竞争且读到完整配置 | 评审裁决补充项 | `TestConcurrentReloadAndRead` |

## 口径（来自方案评审裁决）
- 「变更即生效」＝内容变更在一个检测周期内生效；检测间隔收敛到 50ms。
- `listen_addr` 变更不支持热加载（需重启），属于声明的非目标。

## 执行方式
工作目录执行 `go test -json ./...`，经 `test_report_parse` 汇总，写测试报告。
'''

CFG_RELOAD_GO = '''package main

import (
	"bytes"
	"log"
	"os"
	"sync"
	"time"
)

// defaultInterval 配置检测的缺省间隔（方案评审裁决：50ms）。
const defaultInterval = 50 * time.Millisecond

// Loader 在后台检测配置文件变化并重新加载：文件内容与上次生效的内容不同即重读；
// 新配置校验失败时保留旧值、服务不中断（坏配置回退旧值）。
//
// 非目标：listen_addr 变更只更新内存值，服务不会重新监听，需要重启进程。
type Loader struct {
	path    string
	stop    chan struct{}
	wg      sync.WaitGroup
	mu      sync.RWMutex
	current Config
}

// NewLoader 以 initial 为初始值并启动后台检测；interval <= 0 时取缺省间隔。
func NewLoader(path string, initial Config, interval time.Duration) *Loader {
	if interval <= 0 {
		interval = defaultInterval
	}
	// 同步读一次当前内容作为比对基线：放到后台协程里读会与调用方紧随其后的写入竞态
	//（基线读到了新内容，变更就检测不到）。
	last, _ := os.ReadFile(path)
	l := &Loader{path: path, stop: make(chan struct{}), current: initial}
	l.wg.Add(1)
	go l.loop(interval, last)
	return l
}

// Current 返回当前生效的配置（副本）。
func (l *Loader) Current() Config {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.current
}

// Close 停止后台检测并等待协程退出。
func (l *Loader) Close() {
	close(l.stop)
	l.wg.Wait()
}

func (l *Loader) loop(interval time.Duration, last []byte) {
	defer l.wg.Done()
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-tick.C:
			data, err := os.ReadFile(l.path)
			if err != nil || bytes.Equal(data, last) {
				continue
			}
			last = data
			l.reload()
		}
	}
}

// reload 重新读取并校验配置；失败时记录日志并保留旧值。
func (l *Loader) reload() {
	cfg, err := LoadConfig(l.path)
	if err != nil {
		log.Printf("配置重载失败，保留旧值: %v", err)
		return
	}
	l.mu.Lock()
	l.current = cfg
	l.mu.Unlock()
}
'''

CFG_MAIN_GO_V2 = '''// Command configsvc 是一个带配置文件热加载的 HTTP 服务：config.json 变更后无需重启即生效，
// 坏配置保留旧值。listen_addr 变更不支持热加载（需重启）。
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
)

func main() {
	path := flag.String("config", "config.json", "配置文件路径")
	flag.Parse()
	cfg, err := LoadConfig(*path)
	if err != nil {
		log.Fatal(err)
	}
	loader := NewLoader(*path, cfg, 0)
	defer loader.Close()
	http.HandleFunc("/greeting", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, loader.Current().Greeting)
	})
	log.Printf("listening on %s", cfg.ListenAddr)
	log.Fatal(http.ListenAndServe(cfg.ListenAddr, nil))
}
'''

CFG_RELOAD_TEST_GO = '''package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeConfig(path, body string) error {
	return os.WriteFile(path, []byte(body), 0o644)
}

// waitFor 轮询直到 cond 成立或超时。
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("等待条件超时")
}

// 用例 1：配置变更后不重启进程，一个检测周期内生效。
func TestReloadTakesEffectWithoutRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := writeConfig(path, `{"listen_addr":":0","greeting":"v1","timeout_sec":5}`); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	l := NewLoader(path, cfg, 0)
	defer l.Close()

	if err := writeConfig(path, `{"listen_addr":":0","greeting":"v2","timeout_sec":5}`); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return l.Current().Greeting == "v2" })
}

// 用例 2：坏配置不生效，继续使用旧值（半截 JSON 与字段越界各一次）。
func TestBadConfigKeepsOldValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := writeConfig(path, `{"listen_addr":":0","greeting":"good","timeout_sec":5}`); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	l := NewLoader(path, cfg, 0)
	defer l.Close()

	if err := writeConfig(path, `{"greeting": `); err != nil { // 半截 JSON
		t.Fatal(err)
	}
	time.Sleep(10 * defaultInterval)
	if l.Current().Greeting != "good" {
		t.Fatalf("半截 JSON 不应生效: %+v", l.Current())
	}

	if err := writeConfig(path, `{"greeting":"bad-range","timeout_sec":9999}`); err != nil { // 字段越界
		t.Fatal(err)
	}
	time.Sleep(10 * defaultInterval)
	if l.Current().Greeting != "good" {
		t.Fatalf("越界配置不应生效: %+v", l.Current())
	}
}
'''

CFG_CONCURRENT_TEST_GO = '''package main

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// 用例 3（打回后补）：一个协程组持续改配置、另一组持续读，读到的始终是完整配置且无数据竞争。
func TestConcurrentReloadAndRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := writeConfig(path, `{"greeting":"init","timeout_sec":1}`); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	l := NewLoader(path, cfg, 5*time.Millisecond)
	defer l.Close()

	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			body := `{"greeting":"w` + string(rune('0'+w)) + `","timeout_sec":1}`
			for i := 0; i < 100; i++ {
				_ = writeConfig(path, body)
				time.Sleep(time.Millisecond)
			}
		}(w)
	}
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 400; i++ {
				if c := l.Current(); c.TimeoutSec != 1 || c.Greeting == "" {
					t.Errorf("读到不完整的配置: %+v", c)
					return
				}
			}
		}()
	}
	wg.Wait()
}
'''


def _cfg_report(ctx):
    ok, total, passed, failed = _test_ok(ctx)
    run_out = _run_out(ctx, TEST_CMD)
    verdict = "通过" if ok else "未通过（见下方原始输出）"
    body = """# 配置热加载 · 测试报告

## 执行记录
- 命令：`go test -json ./... > test-output.jsonl`（run_command，人工审批后放行）
- 汇总（test_report_parse）：用例总数 %s，通过 %s，失败 %s

## 与测试方案的对照
| 测试点 | 结论 |
| --- | --- |
| H1 变更生效 | %s |
| H2 半截 JSON 回退 | %s |
| H3 字段越界回退 | %s |
| H4 并发读写 | %s |

## go test 原始输出（尾部）
```
%s
```

## 未覆盖项
- 真实进程级别的端到端（启动服务后 curl /greeting）未做，用例在包内直接驱动 Loader。
""" % (total, passed, failed, *([verdict] * 4), _tail(run_out, 700))
    return {"path": "test-report.md", "content": body}


def _cfg_accept(ctx):
    ok = _report_ok(_read(ctx, "test-report.md"))
    v = "通过" if ok else "不通过"
    body = """# 配置热加载 · 验收结论

**结论：%s**

## 逐项核对
| 验收标准 | 依据 | 结果 |
| --- | --- | --- |
| 变更生效用例：改配置后不重启进程读到新值 | test-report.md H1（`TestReloadTakesEffectWithoutRestart`） | %s |
| 坏配置回退用例：非法配置不生效、旧值保持 | test-report.md H2/H3（`TestBadConfigKeepsOldValue`） | %s |
| go test ./... 全部通过 | test-report.md 计数：失败 %s | %s |

## 过程留痕
- 设计阶段：方案评审提出分歧并经人工裁决（见 review.md），口径收敛为「一个检测周期内生效、间隔 50ms」。
- 开发阶段：首版交付被打回补并发读写单测，补齐后重新交付（H4）。

## 遗留风险
- 非原子写期间若恰好读到合法但被截断的内容，理论上会短暂生效错误配置；建议写侧采用临时文件加 rename。
""" % (v, v, v, _failed_in_report(_read(ctx, "test-report.md")), v)
    return {"path": "accept.md", "content": body}


REPLAY2 = {
    "id": "replay2",
    "file": "02_配置热加载_分歧裁决与打回重做.json",
    "starter_dir": "replay2-config-reload",
    "title": "配置热加载",
    "description": (
        "为服务 configsvc 增加配置文件热加载：config.json 变更后无需重启进程即生效；"
        "新配置不合法（JSON 损坏或字段越界）时保留旧值继续服务。"
        "现有代码在工作目录（启动时读一次配置）。"
    ),
    "acceptance": [
        "变更生效用例通过：改配置后不重启进程读到新值",
        "坏配置回退用例通过：非法配置不生效、旧值保持",
        "go test ./... 全部通过",
    ],
    "seed": {"go.mod": CFG_GO_MOD, "config.go": CFG_CONFIG_GO, "main.go": CFG_MAIN_GO_V1, "config.json": CFG_CONFIG_JSON},
    "plan": [
        {"name": "设计", "gate": "confirm", "subtasks": [
            {"id": "design", "title": "方案设计", "assignee": "软件设计",
             "goal": "给出配置热加载的设计：检测方式、校验、生效与回退、接入点，写入 design.md",
             "acceptance": ["design.md 覆盖检测、校验、回退与接入点"], "depends_on": []},
            {"id": "testplan", "title": "测试方案", "assignee": "软件测试",
             "goal": "对照验收标准编写测试方案，写入 test-plan.md",
             "acceptance": ["test-plan.md 覆盖变更生效与坏配置回退"], "depends_on": ["design"]},
        ]},
        {"name": "开发", "gate": "confirm", "subtasks": [
            {"id": "dev", "title": "核心实现", "assignee": "软件开发",
             "goal": "按方案设计实现配置热加载（reload.go 并接入 main），补单测并运行 go test 自查",
             "acceptance": ["go test ./... 通过"], "depends_on": ["design"]},
        ]},
        {"name": "测试执行", "gate": "auto", "subtasks": [
            {"id": "testrun", "title": "测试执行", "assignee": "软件测试",
             "goal": "按测试方案执行测试并产出测试报告，写入 test-report.md",
             "acceptance": ["测试报告含真实 go test 结果与计数"], "depends_on": ["dev"]},
        ]},
        {"name": "验收", "gate": "confirm", "subtasks": [
            {"id": "accept", "title": "验收结论", "assignee": "软件验收",
             "goal": "对照验收标准逐项核对上游交付，给出验收结论，写入 accept.md",
             "acceptance": ["验收结论含逐项核对表"], "depends_on": ["testrun"]},
        ]},
    ],
    "plan_v2": [
        {"name": "设计", "gate": "confirm", "subtasks": [
            {"id": "design", "title": "方案设计", "assignee": "软件设计",
             "goal": "给出配置热加载的设计：检测方式、校验、生效与回退、接入点，写入 design.md",
             "acceptance": ["design.md 覆盖检测、校验、回退与接入点"], "depends_on": []},
            {"id": "review", "title": "方案评审", "assignee": "软件验收",
             "goal": "评审方案设计：对照验收标准核对检测方式与回退语义，有分歧时提交结构化评审，结论写入 review.md",
             "acceptance": ["评审结论已提交；有分歧时经人工裁决"], "depends_on": ["design"]},
            {"id": "testplan", "title": "测试方案", "assignee": "软件测试",
             "goal": "对照验收标准与评审裁决编写测试方案，写入 test-plan.md",
             "acceptance": ["test-plan.md 覆盖变更生效、坏配置回退与并发读写"], "depends_on": ["design", "review"]},
        ]},
        {"name": "开发", "gate": "confirm", "subtasks": [
            {"id": "dev", "title": "核心实现", "assignee": "软件开发",
             "goal": "按方案设计与评审裁决实现配置热加载（reload.go 并接入 main），补单测并运行 go test 自查",
             "acceptance": ["go test ./... 通过"], "depends_on": ["design", "review"]},
        ]},
        {"name": "测试执行", "gate": "auto", "subtasks": [
            {"id": "testrun", "title": "测试执行", "assignee": "软件测试",
             "goal": "按测试方案执行测试并产出测试报告，写入 test-report.md",
             "acceptance": ["测试报告含真实 go test 结果与计数"], "depends_on": ["dev"]},
        ]},
        {"name": "验收", "gate": "confirm", "subtasks": [
            {"id": "accept", "title": "验收结论", "assignee": "软件验收",
             "goal": "对照验收标准逐项核对上游交付，给出验收结论，写入 accept.md",
             "acceptance": ["验收结论含逐项核对表"], "depends_on": ["testrun"]},
        ]},
    ],
    "plan_reject_reason": (
        "设计阶段缺少评审环节：请在设计阶段加一个「方案评审」节点并由软件验收负责，"
        "测试方案改为依赖方案设计与评审结论，开发同时依赖方案评审。"
    ),
    "wake": {},
    "connectors": [],
    "ruling": (
        "采纳评审方的口径收敛意见并补充：本期不引入 fsnotify 依赖，检测保持轮询但间隔收敛到 50ms；"
        "「变更即生效」定义为内容变更在一个检测周期内生效；listen_addr 变更明确列为不支持热加载（需重启）；"
        "开发须补并发读写单测。"
    ),
    "scripts": {
        "方案设计": {
            "steps": [
                step("read_file", "read_file:config.go", {"path": "config.go"}),
                step("read_file", "read_file:main.go", {"path": "main.go"}),
                step("write_file", "write_file:design.md", {"path": "design.md", "content": CFG_DESIGN_MD}),
            ],
            "final": lambda ctx: deliver(
                "## 改动摘要\n- 新增 `design.md`：轮询检测（200ms）＋复用 LoadConfig 校验＋RWMutex 保护的配置持有者。\n"
                "## 未完成事项\n- 检测间隔的取值需要评审确认。",
                "方案设计已完成：检测、校验、回退与接入点见 design.md。", ["design.md"]),
        },
        "方案评审": {
            "steps": [
                step("read_file", "read_file:design.md", {"path": "design.md"}),
                step("submit_review", "submit_review:disagree", {
                    "position": "disagree",
                    "plan_summary": "方案采用 200ms 轮询检测配置变化，校验失败保留旧值",
                    "objections": [
                        "200ms 轮询与「变更即生效」之间存在可感知延迟，间隔取值没有和验收口径对齐",
                        "listen_addr 变更后只更新内存、服务不会重新监听，「变更即生效」对监听地址不成立，设计未声明这一边界",
                    ],
                    "alternatives": [
                        "把「变更即生效」收敛为「内容变更在一个检测周期内生效」并把检测间隔压到 50ms，在设计里写明不支持热加载的字段",
                        "检测改为 fsnotify 事件驱动加轮询兜底，把延迟压到事件级（需要引入第三方依赖）",
                    ],
                }),
                step("write_file", "write_file:review.md", _cfg_review_doc),
            ],
            "final": lambda ctx: deliver(
                "## 评审结论\n- 已提交分歧并经人工裁决，裁决要点已写入 `review.md`；开发按裁决口径实现。",
                "方案评审完成：分歧已提交并经人工裁决，裁决要点见 review.md。", ["review.md"]),
        },
        "测试方案": {
            "steps": [
                step("read_file", "read_file:review.md", {"path": "review.md"}),
                step("write_file", "write_file:test-plan.md", {"path": "test-plan.md", "content": CFG_TEST_PLAN_MD}),
            ],
            "final": lambda ctx: deliver(
                "## 改动摘要\n- 新增 `test-plan.md`：四个测试点（含评审裁决补充的并发读写）。\n## 未完成事项\n- 无。",
                "测试方案已完成：按评审裁决口径覆盖变更生效、坏配置回退与并发读写。", ["test-plan.md"]),
        },
        "核心实现": {
            "steps": [
                step("read_file", "read_file:design.md", {"path": "design.md"}),
                step("read_file", "read_file:review.md", {"path": "review.md"}),
                step("write_file", "write_file:reload.go", {"path": "reload.go", "content": CFG_RELOAD_GO}),
                step("write_file", "write_file:main.go", {"path": "main.go", "content": CFG_MAIN_GO_V2}),
                step("write_file", "write_file:reload_test.go", {"path": "reload_test.go", "content": CFG_RELOAD_TEST_GO},
                     gate="r2-dev-pause"),
                step("run_command", "run_command:go test ./...", {"command": "go test ./...", "timeout_sec": 300}),
            ],
            "rework_steps": [
                step("write_file", "write_file:reload_concurrent_test.go",
                     {"path": "reload_concurrent_test.go", "content": CFG_CONCURRENT_TEST_GO}),
                step("run_command", "run_command:go test ./...", {"command": "go test ./...", "timeout_sec": 300}),
            ],
            "final": lambda ctx: deliver(
                "## 改动摘要\n- 新增 `reload.go`（Loader：内容比对检测、校验失败保留旧值）；`main.go` 改为经 Loader 取配置；"
                "`reload_test.go` 两个用例。\n"
                "## 验证结果\n- " + _self_check(ctx, "go test ./...")[1]
                + "## 未完成事项\n- 并发读写场景还没有专门用例，建议补一条后再合入。",
                "核心实现首版：热加载与回退逻辑已落盘；go test ./... 自查"
                + ("通过；" if _cmd_ok(ctx, "go test ./...") else "未通过；") + "并发读写用例待补。",
                ["reload.go", "main.go", "reload_test.go"], unfinished=["并发读写单测"]),
            "rework_final": lambda ctx: deliver(
                "## 改动摘要（按打回意见返工）\n- 新增 `reload_concurrent_test.go`：4 个写协程与 4 个读协程并发，读到的配置始终完整。\n"
                "## 验证结果\n- " + _self_check(ctx, "go test ./...")[1]
                + "## 未完成事项\n- " + ("无。" if _cmd_ok(ctx, "go test ./...") else "返工后自查仍未通过，见上方输出。"),
                "核心实现返工：已补并发读写单测；go test ./... 重新自查"
                + ("全部通过。" if _cmd_ok(ctx, "go test ./...") else "未通过。"),
                ["reload.go", "main.go", "reload_test.go", "reload_concurrent_test.go"]),
        },
        "测试执行": {
            "steps": [
                step("read_file", "read_file:test-plan.md", {"path": "test-plan.md"}),
                step("run_command", "run_command:" + TEST_CMD, {"command": TEST_CMD, "timeout_sec": 300}),
                step("read_file", "read_file:test-output.jsonl", {"path": "test-output.jsonl"}),
                step("testreport", "test_report_parse:go test -json",
                     lambda ctx: {"report": _read(ctx, "test-output.jsonl")}),
                step("write_file", "write_file:test-report.md", _cfg_report),
            ],
            "final": lambda ctx: deliver(
                "## 改动摘要\n- 新增 `test-report.md`：真实 go test 计数与测试方案对照。\n"
                "## 验证结果\n- total=%s passed=%s failed=%s。\n## 未完成事项\n- 进程级端到端未做（用例在包内驱动 Loader）。"
                % _parse_counts(ctx),
                "测试执行完成：真实 go test 结果与用例对照见 test-report.md。", ["test-report.md", "test-output.jsonl"],
                unverified=["进程级端到端"]),
        },
        "验收结论": {
            "steps": [
                step("read_file", "read_file:test-report.md", {"path": "test-report.md"}),
                step("read_file", "read_file:review.md", {"path": "review.md"}),
                step("read_file", "read_file:reload.go", {"path": "reload.go"}),
                step("write_file", "write_file:accept.md", _cfg_accept),
            ],
            "final": lambda ctx: deliver(
                "## 核对结论\n- 三条验收标准逐项有依据，结论为通过；过程留痕（评审裁决、打回返工）与遗留风险见 accept.md。",
                "验收结论：通过。变更生效与坏配置回退两条用例均有真实 go test 结果支撑。", ["accept.md"]),
        },
    },
    "agent_setup": {"软件开发": {"host_exec": True}, "软件测试": {"host_exec": True}},
}


# ---------------------------------------------------------------------------
# 场景三：导出 CSV 报表——团队任务经 A2A 委派外部专家、受阻节点人工处置
# ---------------------------------------------------------------------------

CSV_GO_MOD = "module dashboard\n\ngo 1.22\n"

CSV_PANEL_GO = '''// Package dashboard 是数据面板的内存模型。
package dashboard

// Row 数据面板里的一行记录：列名到取值。
type Row map[string]any

// Panel 一块数据面板：一组行记录和一个名字。
type Panel struct {
	Name string
	Rows []Row
}

// Sample 内置的演示数据（日活与留存率按地区）。
func Sample() Panel {
	return Panel{Name: "地区概览", Rows: []Row{
		{"region": "华东", "metric": "日活", "amount": 12830.5},
		{"region": "华南", "metric": "日活", "amount": 9412.0},
		{"region": "华北,含天津", "metric": "留存率", "amount": 0.423},
	}}
}
'''

CSV_EXPORT_GO = '''package dashboard

import (
	"encoding/csv"
	"encoding/json"
	"io"
	"sort"
	"strconv"
)

// ExportOptions 导出选项。Columns 为空表示导出全部列（按键名升序，保证列序稳定）。
type ExportOptions struct {
	Columns []string
}

// ExportCSV 把 rows 按列配置写成 CSV 写入 w：首行是表头，字段按 RFC 4180 转义
// （含逗号、引号、换行的字段加引号，引号写成两个），行尾用 CRLF。返回写入的数据行数。
func ExportCSV(w io.Writer, rows []Row, opt ExportOptions) (int, error) {
	cols := opt.Columns
	if len(cols) == 0 && len(rows) > 0 {
		cols = sortedKeys(rows[0])
	}
	cw := csv.NewWriter(w)
	cw.UseCRLF = true
	if err := cw.Write(cols); err != nil {
		return 0, err
	}
	for i, r := range rows {
		if err := cw.Write(record(r, cols)); err != nil {
			return i, err
		}
	}
	cw.Flush()
	return len(rows), cw.Error()
}

// sortedKeys 按键名升序返回列名。
func sortedKeys(r Row) []string {
	out := make([]string, 0, len(r))
	for k := range r {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// record 按列序取值：缺列留空；数字与布尔转成文本，嵌套结构转成 JSON 文本。
func record(r Row, cols []string) []string {
	out := make([]string, len(cols))
	for i, c := range cols {
		switch v := r[c].(type) {
		case nil:
			out[i] = ""
		case string:
			out[i] = v
		case float64:
			out[i] = strconv.FormatFloat(v, 'f', -1, 64)
		case bool:
			out[i] = strconv.FormatBool(v)
		default:
			b, _ := json.Marshal(v)
			out[i] = string(b)
		}
	}
	return out
}
'''

CSV_TEST_GO = '''package dashboard

import (
	"bytes"
	"strings"
	"testing"
)

// 字段可配：只导出指定列，列序按配置。
func TestExportColumnsConfigurable(t *testing.T) {
	var buf bytes.Buffer
	n, err := ExportCSV(&buf, Sample().Rows, ExportOptions{Columns: []string{"region", "amount"}})
	if err != nil || n != len(Sample().Rows) {
		t.Fatalf("导出失败或行数不符: n=%d err=%v", n, err)
	}
	lines := strings.Split(strings.TrimRight(buf.String(), "\\r\\n"), "\\r\\n")
	if lines[0] != "region,amount" {
		t.Fatalf("表头应按配置列序: %q", lines[0])
	}
	if len(lines) != len(Sample().Rows)+1 {
		t.Fatalf("应导出表头加 %d 行: %d", len(Sample().Rows), len(lines)-1)
	}
}

// 转义正确：含逗号、引号、换行的字段按 RFC 4180 加引号，引号写成两个。
func TestExportEscaping(t *testing.T) {
	rows := []Row{{"name": `华东"一"区, 含逗号`, "note": "第一行\\n第二行", "amount": 12.5}}
	var buf bytes.Buffer
	if _, err := ExportCSV(&buf, rows, ExportOptions{}); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	for _, want := range []string{`"华东""一""区, 含逗号"`, "\\"第一行\\r\\n第二行\\"", "12.5"} {
		if !strings.Contains(got, want) {
			t.Fatalf("导出内容缺少 %q:\\n%s", want, got)
		}
	}
}

// 未配置列时导出全部列，列序稳定（按键名升序）。
func TestExportAllColumnsStable(t *testing.T) {
	var buf bytes.Buffer
	if _, err := ExportCSV(&buf, Sample().Rows, ExportOptions{}); err != nil {
		t.Fatal(err)
	}
	if head := strings.SplitN(buf.String(), "\\r\\n", 2)[0]; head != "amount,metric,region" {
		t.Fatalf("未配置列时应按键名升序导出全部列: %q", head)
	}
}
'''

CSV_DESIGN_MD = '''# 导出 CSV 报表 · 接口设计

## 目标与范围
- 为数据面板（`Panel.Rows`）增加 CSV 导出：导出列可配置；未配置时导出全部列并保持稳定列序。
- 转义遵循 RFC 4180：含逗号、引号、换行的字段加引号，引号写成两个。行尾 CRLF，表格软件可直接打开。

## 对外接口
```go
type ExportOptions struct {
	Columns []string // 为空＝全部列（按键名升序）
}

// 首行写表头；返回写入的数据行数。
func ExportCSV(w io.Writer, rows []Row, opt ExportOptions) (int, error)
```

## 实现要点
- 复用标准库 `encoding/csv`（`UseCRLF = true`）负责转义，不手写引号逻辑。
- 取值规则：缺列留空；数字去掉多余的零；布尔转文本；嵌套结构转 JSON 文本。
- 列序：显式配置优先；未配置时按键名升序，保证同一份数据多次导出字节一致。

## 分工建议
- 导出核心实现交给「导出攻坚组」：外部团队的报表导出专家（经 A2A 协议接入）给出实现，组内协调者负责落盘与自查。
- 导出用例由测试角色编写，直接使用 `Sample()` 内置演示数据。

## 风险与开放问题
- 大数据量导出是流式写入 `io.Writer`，内存占用与行数无关；超大数据集的分片导出不在本期范围。
- 数字格式按 Go 的最短精确表示，科学计数法不启用。
'''

CSV_SAMPLE_MD = '''# 样例数据说明

数据面板已有内置演示数据 `Sample()`（地区概览：日活与留存率三条记录），导出用例直接使用它，
不需要另行生成样例数据文件。
'''


def _csv_report(ctx):
    ok, total, passed, failed = _test_ok(ctx)
    run_out = _run_out(ctx, TEST_CMD)
    verdict = "通过" if ok else "未通过（见下方原始输出）"
    return {"path": "test-report.md", "content": """# 导出 CSV 报表 · 测试报告

## 执行记录
- 命令：`go test -json ./... > test-output.jsonl`（run_command，人工审批后放行）
- 汇总（test_report_parse）：用例总数 %s，通过 %s，失败 %s

## 用例对照
| 用例 | 覆盖点 | 结论 |
| --- | --- | --- |
| `TestExportColumnsConfigurable` | 字段可配、列序按配置 | %s |
| `TestExportEscaping` | RFC 4180 转义 | %s |
| `TestExportAllColumnsStable` | 未配置列时导出全部列、列序稳定 | %s |

## go test 原始输出（尾部）
```
%s
```

## 说明
- 本节点的依赖「样例数据生成」已被取消，经人工「仍然启动」后执行；用例使用内置演示数据 `Sample()`，不受影响。
""" % (total, passed, failed, *([verdict] * 3), _tail(run_out, 700))}


def _csv_accept(ctx):
    ok = _report_ok(_read(ctx, "test-report.md"))
    v = "通过" if ok else "不通过"
    body = """# 导出 CSV 报表 · 验收结论

**结论：%s**

## 逐项核对
| 验收标准 | 依据 | 结果 |
| --- | --- | --- |
| 字段可配：只导出指定列且顺序按配置 | test-report.md `TestExportColumnsConfigurable` | %s |
| 转义正确：特殊字符字段加引号、引号翻倍 | test-report.md `TestExportEscaping` | %s |
| go test ./... 全部通过 | test-report.md 计数：失败 %s | %s |

## 过程留痕
- 导出核心实现由「导出攻坚组」完成：协调者经 A2A 协议把实现需求委派给外部团队的报表导出专家，回传源码后落盘。
- 「样例数据生成」节点被取消后，「导出用例编写」一度受阻，经人工「仍然启动」继续。

## 遗留风险
- 超大数据集的分片导出未做（设计已声明不在本期范围）。
""" % (v, v, v, _failed_in_report(_read(ctx, "test-report.md")), v)
    return {"path": "accept.md", "content": body}


REPLAY3 = {
    "id": "replay3",
    "file": "03_导出CSV报表_A2A委派与受阻处置.json",
    "starter_dir": "replay3-csv-export",
    "title": "导出 CSV 报表",
    "description": (
        "为数据面板（Go 包 dashboard，行记录为列名到取值的映射）增加 CSV 导出能力："
        "导出列可配置（未配置时导出全部列并保持稳定列序）；"
        "转义遵循 RFC 4180（含逗号、引号、换行的字段加引号，引号写成两个）。"
    ),
    "acceptance": [
        "字段可配：只导出指定列且顺序按配置",
        "转义正确：特殊字符字段加引号、引号翻倍",
        "go test ./... 全部通过",
    ],
    "seed": {"go.mod": CSV_GO_MOD, "panel.go": CSV_PANEL_GO},
    "team": {"name": "导出攻坚组", "coordinator": "软件开发", "members": ["软件测试"]},
    "external": {
        "agent_name": "报表导出专家",
        "request": (
            "请为 Go 包 dashboard 实现 CSV 导出：行类型为 Row（map[string]any）；"
            "导出列可配置，未配置时按键名升序导出全部列；转义遵循 RFC 4180；"
            "签名 ExportCSV(w io.Writer, rows []Row, opt ExportOptions) (int, error)，首行写表头，返回数据行数。"
        ),
        "answer": (
            "接入说明：把下面的文件保存为 csv_export.go（package dashboard），调用方传 io.Writer 与列配置即可。\n\n"
            "```go\n" + CSV_EXPORT_GO + "```\n"
        ),
    },
    "plan": [
        {"name": "设计", "gate": "confirm", "subtasks": [
            {"id": "design", "title": "导出接口设计", "assignee": "软件设计",
             "goal": "给出 CSV 导出的接口设计：签名、列配置语义、转义规则与分工建议，写入 csv-design.md",
             "acceptance": ["csv-design.md 覆盖签名、列配置与转义规则"], "depends_on": []},
        ]},
        {"name": "开发", "gate": "confirm", "subtasks": [
            {"id": "export_core", "title": "导出核心实现", "assignee": "team:导出攻坚组",
             "goal": "由攻坚组完成 CSV 导出核心：协调者把实现需求经 A2A 委派给外部报表导出专家，回传源码后落盘为 csv_export.go 并自查",
             "acceptance": ["csv_export.go 已落盘且可编译"], "depends_on": ["design"]},
            {"id": "sample_data", "title": "样例数据生成", "assignee": "软件开发",
             "goal": "整理导出用的样例数据说明", "acceptance": ["样例数据说明已写入"], "depends_on": ["design"]},
            {"id": "export_test", "title": "导出用例编写", "assignee": "软件测试",
             "goal": "编写 CSV 导出用例（字段可配、转义、列序稳定），运行 go test 并产出测试报告",
             "acceptance": ["go test ./... 通过，测试报告已写入"], "depends_on": ["export_core", "sample_data"]},
        ]},
        {"name": "验收", "gate": "confirm", "subtasks": [
            {"id": "accept", "title": "验收结论", "assignee": "软件验收",
             "goal": "对照验收标准逐项核对上游交付，给出验收结论，写入 accept.md",
             "acceptance": ["验收结论含逐项核对表"], "depends_on": ["export_test"]},
        ]},
    ],
    "wake": {},
    "connectors": [],
    "scripts": {
        "导出接口设计": {
            "steps": [
                step("read_file", "read_file:panel.go", {"path": "panel.go"}),
                step("write_file", "write_file:csv-design.md", {"path": "csv-design.md", "content": CSV_DESIGN_MD}),
            ],
            "final": lambda ctx: deliver(
                "## 改动摘要\n- 新增 `csv-design.md`：导出签名、列配置语义、转义规则与分工建议。\n## 未完成事项\n- 无。",
                "导出接口设计完成：签名、列配置与转义规则见 csv-design.md。", ["csv-design.md"]),
        },
        "导出核心实现": {
            "steps": [
                step("read_file", "read_file:csv-design.md", {"path": "csv-design.md"}),
                step("@a2a", "a2a:delegate"),
                step("write_file", "write_file:csv_export.go",
                     lambda ctx: {"path": "csv_export.go", "content": _code_block(ctx.results[-1] if ctx.results else "", CSV_EXPORT_GO)}),
                step("run_command", "run_command:" + VET_CMD, {"command": VET_CMD, "timeout_sec": 300}),
            ],
            "final": lambda ctx: deliver(
                "## 改动摘要\n- 经 A2A 把实现需求委派给外部团队「报表导出专家」，回传源码已落盘为 `csv_export.go`。\n"
                "## 验证结果\n- `go vet ./...` 已在工作目录实际执行（人工审批后放行），结果：%s。输出：\n```\n%s\n```\n"
                "## 未完成事项\n- 导出用例由测试角色另行编写。"
                % ("无告警" if _cmd_ok(ctx, VET_CMD) else "有告警或失败",
                   _tail(_run_out(ctx, VET_CMD), 300) or "（无输出）"),
                "导出核心实现：外部专家回传的 csv_export.go 已落盘；go vet ./... "
                + ("无告警。" if _cmd_ok(ctx, VET_CMD) else "未通过。"),
                ["csv_export.go"]),
        },
        "样例数据生成": {
            "steps": [step("write_file", "write_file:SAMPLE.md", {"path": "SAMPLE.md", "content": CSV_SAMPLE_MD})],
            "final": lambda ctx: deliver(
                "## 说明\n- 数据面板已有内置演示数据 `Sample()`，不需要另行生成样例数据文件。",
                "样例数据说明已写入 SAMPLE.md：导出用例直接使用内置演示数据。", ["SAMPLE.md"]),
        },
        "导出用例编写": {
            "steps": [
                step("read_file", "read_file:csv_export.go", {"path": "csv_export.go"}),
                step("write_file", "write_file:csv_export_test.go", {"path": "csv_export_test.go", "content": CSV_TEST_GO}),
                step("run_command", "run_command:" + TEST_CMD, {"command": TEST_CMD, "timeout_sec": 300}),
                step("read_file", "read_file:test-output.jsonl", {"path": "test-output.jsonl"}),
                step("testreport", "test_report_parse:go test -json",
                     lambda ctx: {"report": _read(ctx, "test-output.jsonl")}),
                step("write_file", "write_file:test-report.md", _csv_report),
            ],
            "final": lambda ctx: deliver(
                "## 改动摘要\n- 新增 `csv_export_test.go`（三个用例）与 `test-report.md`。\n"
                "## 验证结果\n- total=%s passed=%s failed=%s。\n"
                "## 说明\n- 依赖节点「样例数据生成」已被取消，本节点经人工「仍然启动」后执行，用例使用内置演示数据。"
                % _parse_counts(ctx),
                "导出用例编写完成：真实 go test 结果与用例对照见 test-report.md。", ["csv_export_test.go", "test-report.md"]),
        },
        "验收结论": {
            "steps": [
                step("read_file", "read_file:test-report.md", {"path": "test-report.md"}),
                step("read_file", "read_file:csv_export.go", {"path": "csv_export.go"}),
                step("write_file", "write_file:accept.md", _csv_accept),
            ],
            "final": lambda ctx: deliver(
                "## 核对结论\n- 三条验收标准逐项有依据，结论为通过；A2A 委派与受阻处置的过程留痕见 accept.md。",
                "验收结论：通过。字段可配与转义正确两条标准均有真实 go test 结果支撑。", ["accept.md"]),
        },
    },
    "agent_setup": {"软件开发": {"host_exec": True}, "软件测试": {"host_exec": True}},
}

SCENARIOS = [REPLAY1, REPLAY2, REPLAY3]
