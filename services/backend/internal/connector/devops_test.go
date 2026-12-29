package connector

// REQ-554/M361 研发数据源 devops 插件单测：工具清单映射/测试报告解析（go test -json + junit XML）/
// SHA 白名单/git 连接器端到端（真 git init 临时仓——只读五工具注册+调用出料）/testreport 组端到端。

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	einotool "github.com/cloudwego/eino/components/tool"

	"github.com/ontoagents/ontoagents/backend/internal/store"
	"github.com/ontoagents/ontoagents/backend/internal/tool"
)

func TestDevopsToolNames_Req554(t *testing.T) {
	if got := DevopsToolNames("git", false); len(got) != 5 || got[0] != "git_status" {
		t.Fatalf("git 工具清单失真: %v", got)
	}
	if got := DevopsToolNames("issues", false); len(got) != 2 || got[0] != "gh_issue_list" {
		t.Fatalf("issues 工具清单失真: %v", got)
	}
	if got := DevopsToolNames("ci", false); len(got) != 2 || got[0] != "gh_run_list" {
		t.Fatalf("ci 工具清单失真: %v", got)
	}
	if got := DevopsToolNames("testreport", false); len(got) != 1 || got[0] != "test_report_parse" {
		t.Fatalf("testreport 工具清单失真: %v", got)
	}
	if got := DevopsToolNames("bogus", false); got != nil {
		t.Fatalf("非法 datasource 应空: %v", got)
	}
}

// REQ-658：工具清单随写开关如实返回（issues＋2、ci＋1；git/testreport 无写工具不受开关影响）。
func TestDevopsToolNames_Write_Req658(t *testing.T) {
	if got := DevopsToolNames("issues", true); len(got) != 4 || got[2] != "gh_issue_create" || got[3] != "gh_issue_comment" {
		t.Fatalf("issues 开写清单失真: %v", got)
	}
	if got := DevopsToolNames("ci", true); len(got) != 3 || got[2] != "gh_run_dispatch" {
		t.Fatalf("ci 开写清单失真: %v", got)
	}
	if got := DevopsToolNames("git", true); len(got) != 5 {
		t.Fatalf("git 组不受写开关影响: %v", got)
	}
	if got := DevopsToolNames("testreport", true); len(got) != 1 {
		t.Fatalf("testreport 组不受写开关影响: %v", got)
	}
}

// REQ-658：写参数白名单构造——合法构造与注入面（- 开头/控制字符/超长/非法编号）在构造处拒绝；凭据不进参数。
func TestBuildGhWriteArgs_Req658(t *testing.T) {
	args, err := buildIssueCreateArgs(map[string]any{"title": "bug: fix", "body": "steps", "labels": "a,b"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"issue", "create", "--title", "bug: fix", "--body", "steps", "--label", "a", "--label", "b"}
	if strings.Join(args, " ") != strings.Join(want, " ") {
		t.Fatalf("构造失真: %v", args)
	}
	// 正文省略=不带 --body；标签空=不带 --label
	if args, err := buildIssueCreateArgs(map[string]any{"title": "t"}); err != nil || len(args) != 4 {
		t.Fatalf("最小构造失真: %v %v", args, err)
	}
	for name, bad := range map[string]map[string]any{
		"title-flag-inject": {"title": "-x"},
		"label-flag-inject": {"title": "t", "labels": "-e"},
		"control-char":      {"title": "a	b"},
		"too-long":          {"title": strings.Repeat("x", 300)},
		"blank":             {"title": "  "},
	} {
		if _, err := buildIssueCreateArgs(bad); err == nil {
			t.Fatalf("%s 应拒绝", name)
		}
	}
	if _, err := buildIssueCommentArgs(map[string]any{"number": float64(0), "body": "x"}); err == nil {
		t.Fatal("编号 0 应拒绝")
	}
	if args, err := buildIssueCommentArgs(map[string]any{"number": float64(7), "body": "done"}); err != nil ||
		strings.Join(args, " ") != "issue comment 7 --body done" {
		t.Fatalf("评论构造失真: %v %v", args, err)
	}
	if _, err := buildRunDispatchArgs(map[string]any{"workflow": "--ref=evil"}); err == nil {
		t.Fatal("工作流名旗标注入应拒绝")
	}
	if args, err := buildRunDispatchArgs(map[string]any{"workflow": "ci.yml", "ref": "release"}); err != nil ||
		strings.Join(args, " ") != "workflow run ci.yml --ref release" {
		t.Fatalf("dispatch 构造失真: %v %v", args, err)
	}
	// 凭据不进参数：构造面只拼白名单字段（gh_token 走子进程 env——ghRunner.run）
	args, _ = buildIssueCreateArgs(map[string]any{"title": "t", "body": "secret-goes-here"})
	for _, a := range args {
		if strings.Contains(a, "gh_token") || strings.HasPrefix(a, "GH_") {
			t.Fatalf("参数面出现凭据形参数: %v", args)
		}
	}
}

// newDevopsServer 起一个 devops 连接器的托管插件 HTTP 服务（工具经真 MCP 握手列出）。
func newDevopsServer(t *testing.T, name string, cfg map[string]any) (*store.Connector, *httptest.Server) {
	t.Helper()
	p, st, _ := newPluginFixture(t)
	c, err := st.CreateConnector(&store.Connector{Kind: store.ConnectorKindDevops, Name: name, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(p.Handler())
	t.Cleanup(srv.Close)
	return c, srv
}

// REQ-658：readOnlyHint 官方标注经真 MCP 握手登记后，危险档审批判定随之变化——
// 只读组免审（此前无标注被保守全审）；无标注的前缀工具维持保守全审。
func TestPluginDevopsAnnotationsApproval_Req658(t *testing.T) {
	repo := initTempRepo(t)
	c, srv := newDevopsServer(t, "ann-ro", map[string]any{"datasource": "git", "repo_dir": repo})
	tool.ResetMCPToolsCacheForTest(0)
	tool.ResetMCPReadOnlyHintsForTest()
	if _, err := tool.FetchMCPTools(context.Background(), c.Name, srv.URL+"/connectors/"+c.ID+"/mcp", 10e9); err != nil {
		t.Fatalf("fetch tools: %v", err)
	}
	for _, w := range DevopsToolNames("git", false) {
		full := c.Name + "__" + w
		if !tool.HasMCPReadOnlyAnnotation(full) {
			t.Fatalf("%s 应有官方只读标注", full)
		}
		if !tool.MCPReadOnlyHint(full) || tool.IsDangerousTool(full) {
			t.Fatalf("%s 应免审（readOnlyHint=true）", full)
		}
	}
	if !tool.IsDangerousTool("other__anything") {
		t.Fatal("无标注前缀工具应保守全审")
	}
}

// REQ-658：写开关注册面——默认关=只注册只读组；开=追加写工具且审批判定为危险（readOnlyHint=false）。
func TestPluginDevopsWriteToolsRegistered_Req658(t *testing.T) {
	tool.ResetMCPToolsCacheForTest(0)
	tool.ResetMCPReadOnlyHintsForTest()
	cOff, srvOff := newDevopsServer(t, "wr-off", map[string]any{"datasource": "issues", "repo": "o/r"})
	off, err := tool.FetchMCPTools(context.Background(), cOff.Name, srvOff.URL+"/connectors/"+cOff.ID+"/mcp", 10e9)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(off) != 2 {
		t.Fatalf("开关关闭应只有 2 个只读工具: %d", len(off))
	}
	cOn, srvOn := newDevopsServer(t, "wr-on", map[string]any{"datasource": "issues", "repo": "o/r", "write": true})
	on, err := tool.FetchMCPTools(context.Background(), cOn.Name, srvOn.URL+"/connectors/"+cOn.ID+"/mcp", 10e9)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(on) != 4 {
		t.Fatalf("开关开启应有 4 个工具: %d", len(on))
	}
	for _, w := range []string{"gh_issue_create", "gh_issue_comment"} {
		full := cOn.Name + "__" + w
		if tool.MCPReadOnlyHint(full) || !tool.IsDangerousTool(full) {
			t.Fatalf("%s 应为非只读（危险档全审）", full)
		}
	}
}

func TestParseTestReport_Req554(t *testing.T) {
	// go test -json：2 过 1 败 1 跳（失败输出收同 test 名下 output 行）
	goJSON := strings.Join([]string{
		`{"Action":"run","Package":"pkg/a","Test":"TestOk"}`,
		`{"Action":"output","Package":"pkg/a","Test":"TestOk","Output":"--- PASS: ok\n"}`,
		`{"Action":"pass","Package":"pkg/a","Test":"TestOk"}`,
		`{"Action":"run","Package":"pkg/a","Test":"TestBad"}`,
		`{"Action":"output","Package":"pkg/a","Test":"TestBad","Output":"expected 1 got 2\n"}`,
		`{"Action":"fail","Package":"pkg/a","Test":"TestBad"}`,
		`{"Action":"run","Package":"pkg/a","Test":"TestSkip"}`,
		`{"Action":"skip","Package":"pkg/a","Test":"TestSkip"}`,
		`{"Action":"pass","Package":"pkg/a"}`,
	}, "\n")
	rep, err := ParseTestReport(goJSON)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Format != "go-test-json" || rep.Total != 3 || rep.Passed != 1 || rep.Failed != 1 || rep.Skipped != 1 {
		t.Fatalf("go json 计数失真: %+v", rep)
	}
	if len(rep.Failures) != 1 || rep.Failures[0].Name != "pkg/a/TestBad" || !strings.Contains(rep.Failures[0].Output, "expected 1 got 2") {
		t.Fatalf("失败条目失真: %+v", rep.Failures)
	}
	// junit XML（testsuites 包裹）
	junit := `<testsuites><testsuite tests="2" failures="1" skipped="0">
<testcase classname="pkg.B" name="TestX"></testcase>
<testcase classname="pkg.B" name="TestY"><failure message="boom"/></testcase>
</testsuite></testsuites>`
	rep2, err := ParseTestReport(junit)
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Format != "junit-xml" || rep2.Total != 2 || rep2.Passed != 1 || rep2.Failed != 1 {
		t.Fatalf("junit 计数失真: %+v", rep2)
	}
	if len(rep2.Failures) != 1 || rep2.Failures[0].Name != "pkg.B/TestY" {
		t.Fatalf("junit 失败条目失真: %+v", rep2.Failures)
	}
	// 单 testsuite 根 + 未知格式 + 空
	if _, err := ParseTestReport(`<testsuite tests="1"><testcase name="a"/></testsuite>`); err != nil {
		t.Fatalf("单 suite 根应可解析: %v", err)
	}
	if _, err := ParseTestReport("random text"); err == nil {
		t.Fatal("未知格式应报错")
	}
	if _, err := ParseTestReport("   "); err == nil {
		t.Fatal("空内容应报错")
	}
}

func TestIsSafeSha_Req554(t *testing.T) {
	for _, ok := range []string{"abcdef12", "ABCDEF0123456789abcdef0123456789abcdef01", "1234"} {
		if !isSafeSha(ok) {
			t.Fatalf("%q 应合法", ok)
		}
	}
	for _, bad := range []string{"", "abc", "abc;rm", "a b", "abcdefg!", "../../etc"} {
		if isSafeSha(bad) {
			t.Fatalf("%q 应拒绝", bad)
		}
	}
}

// initTempRepo 真 git 临时仓（init+config+commit——git CLI 随开发环境在 PATH）。
func initTempRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "t@example.com")
	run("config", "user.name", "tester")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello req554\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-q", "-m", "init commit req554")
	return dir
}

func TestPluginDevopsGitEndToEnd_Req554(t *testing.T) {
	p, st, _ := newPluginFixture(t)
	repo := initTempRepo(t)
	c, err := st.CreateConnector(&store.Connector{
		Kind: store.ConnectorKindDevops, Name: "repo-main",
		Config: map[string]any{"datasource": "git", "repo_dir": repo},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	bts, err := tool.FetchMCPTools(context.Background(), c.Name, srv.URL+"/connectors/"+c.ID+"/mcp", 10e9)
	if err != nil {
		t.Fatalf("fetch tools: %v", err)
	}
	got := map[string]einotool.BaseTool{}
	for _, bt := range bts {
		ti, _ := bt.Info(context.Background())
		got[ti.Name] = bt
	}
	for _, w := range DevopsToolNames("git", false) {
		if _, ok := got[c.Name+"__"+w]; !ok {
			t.Fatalf("缺工具 %s，实际 %v", w, keysOf(got))
		}
	}
	// git_log 调用出料：含本次提交信息
	inv, ok := got[c.Name+"__git_log"].(einotool.InvokableTool)
	if !ok {
		t.Fatal("git_log 应为 InvokableTool")
	}
	out, err := inv.InvokableRun(context.Background(), marshalArgs(map[string]any{"limit": 5}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "init commit req554") {
		t.Fatalf("git_log 出料应含提交信息: %s", out)
	}
	// git_status 调用（干净仓=空输出不报错）
	stInv, _ := got[c.Name+"__git_status"].(einotool.InvokableTool)
	if _, err := stInv.InvokableRun(context.Background(), marshalArgs(map[string]any{})); err != nil {
		t.Fatalf("git_status: %v", err)
	}
	// 非法 datasource 注册被拒（诚实报错不静默空表）
	c2, _ := st.CreateConnector(&store.Connector{
		Kind: store.ConnectorKindDevops, Name: "repo-bad",
		Config: map[string]any{"datasource": "bogus", "repo_dir": repo},
	})
	if _, herr := p.handlerOf(c2.ID); herr == nil {
		t.Fatal("非法 datasource 应注册失败")
	}
}

func TestPluginDevopsTestReportEndToEnd_Req554(t *testing.T) {
	p, st, _ := newPluginFixture(t)
	c, err := st.CreateConnector(&store.Connector{
		Kind: store.ConnectorKindDevops, Name: "tr",
		Config: map[string]any{"datasource": "testreport"},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()
	bts, err := tool.FetchMCPTools(context.Background(), c.Name, srv.URL+"/connectors/"+c.ID+"/mcp", 10e9)
	if err != nil {
		t.Fatalf("fetch tools: %v", err)
	}
	if len(bts) != 1 {
		t.Fatalf("testreport 组应 1 工具: %d", len(bts))
	}
	inv, ok := bts[0].(einotool.InvokableTool)
	if !ok {
		t.Fatal("test_report_parse 应为 InvokableTool")
	}
	sample := fmt.Sprintf("%s\n%s\n%s", `{"Action":"run","Package":"p","Test":"T1"}`, `{"Action":"output","Package":"p","Test":"T1","Output":"boom\n"}`, `{"Action":"fail","Package":"p","Test":"T1"}`)
	out, err := inv.InvokableRun(context.Background(), marshalArgs(map[string]any{"report": sample}))
	if err != nil {
		t.Fatal(err)
	}
	// 出料为 JSON-in-JSON（MCP text 帧转义）——按关键词断言计数与失败输出
	if !strings.Contains(out, "failed") || !strings.Contains(out, "boom") || !strings.Contains(out, "go-test-json") {
		t.Fatalf("解析出料失真: %s", out)
	}
}
