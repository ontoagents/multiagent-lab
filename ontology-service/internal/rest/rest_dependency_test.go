package rest

// REQ-651/M459（126 号 §3④ 检查层）：悬空引用解析链扩展（绑定命中剔样零误报/外部登记态降级 info）
// ＋dependency_reachable 正式检查项（refs 逐条 AnnotateDangling 合成：missing_ontology/missing_concept）。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontoagents/ontoagents/ontology-service/internal/repo"
)

func dependencyFixture(t *testing.T) (*httptest.Server, *repo.Store) {
	t.Helper()
	st, err := repo.Open(filepath.Join(t.TempDir(), "dep651.db"), "../../migrations")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	mux := http.NewServeMux()
	New(st, nil, nil).Mount(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, st
}

func runQuality(t *testing.T, srv *httptest.Server, ontoID string) (int, map[string]any) {
	t.Helper()
	resp, err := http.Post(srv.URL+"/api/ontology/quality/check", "application/json",
		strings.NewReader(`{"ontology_id":"`+ontoID+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, out
}

func findingsOf(out map[string]any) map[string]map[string]any {
	rep := out["report"].(map[string]any)
	out2 := map[string]map[string]any{}
	for _, f := range rep["findings"].([]any) {
		fm := f.(map[string]any)
		out2[fm["check_id"].(string)] = fm
	}
	return out2
}

// 三面同源场景：main.缺陷 subClassOf 数据集（reuse 绑定 target，target 在→跨本体可达零误报）；
// main.记录 subClassOf 孤立（reuse 绑定 ghost，本体已删→dependency_reachable missing_ontology）；
// main.工具 imports 远端 obi IRI（外部 IRI 登记态→dangling 降级 info）。
func TestDependencyAwareQuality_Req651(t *testing.T) {
	srv, st := dependencyFixture(t)
	putSpec(t, st, "main", "主本体", `{"name":"主本体","concepts":[
		{"name":"缺陷","parents":["数据集"]},
		{"name":"记录","parents":["孤立"]},
		{"name":"工具"}]}`)
	putSpec(t, st, "target", "数据集本体", `{"name":"数据集本体","concepts":[{"name":"数据集"}]}`)
	if _, err := st.CreateExternalRef(&repo.ExternalRef{FromOntoID: "main", FromConcept: "缺陷",
		ToOntoID: "target", ToConcept: "数据集", RefKind: "reuse"}); err != nil {
		t.Fatal(err)
	}
	// 绑定已删本体（登记后删）——missing_ontology
	if _, err := st.CreateOntology("ghost", "幽灵", ""); err != nil {
		t.Fatal(err)
	}
	if err := st.PutArtifact("ghost", "spec_json", `{"name":"幽灵","concepts":[{"name":"孤立"}]}`, true); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateExternalRef(&repo.ExternalRef{FromOntoID: "main", FromConcept: "记录",
		ToOntoID: "ghost", ToConcept: "孤立", RefKind: "reuse"}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteOntology("ghost"); err != nil {
		t.Fatal(err)
	}
	// 外部 IRI 登记态（imports 哨兵形态——本体级）
	if _, err := st.CreateExternalRef(&repo.ExternalRef{FromOntoID: "main", FromConcept: "(ontology)",
		ToConcept: "http://purl.obolibrary.org/obo/obi", RefKind: "import", Justification: "import_statement"}); err != nil {
		t.Fatal(err)
	}
	code, out := runQuality(t, srv, "main")
	if code != http.StatusOK {
		t.Fatalf("质量检查应 200: %d", code)
	}
	fm := findingsOf(out)
	// ① 绑定命中——dangling_parent 中「数据集」剔样（缺陷 仅剩 孤立 一处本地悬空）
	dp := fm["dangling_parent"]
	if dp == nil {
		t.Fatal("dangling_parent 应仍在（孤立为本地悬空）")
	}
	if dp["severity"].(string) != "error" {
		t.Fatalf("本地悬空应维持 error: %v", dp["severity"])
	}
	for _, s := range dp["samples"].([]any) {
		if strings.Contains(s.(string), "数据集") {
			t.Fatalf("绑定命中应剔样（零误报）: %v", dp["samples"])
		}
	}
	// ② 外部 IRI 登记态——imports 哨兵走 imports 语义（本体级不参与 dangling_parent/降级面）
	// ③ dependency_reachable 合成：missing_ontology 命中（ghost 已删）
	dr := fm["dependency_reachable"]
	if dr == nil {
		t.Fatalf("dependency_reachable 应合成: %v", map[string]any{"keys": "see findings"})
	}
	if dr["severity"].(string) != "warning" {
		t.Fatalf("dependency_reachable 缺省 warning: %v", dr["severity"])
	}
	found := false
	for _, s := range dr["samples"].([]any) {
		if strings.Contains(s.(string), "本体已删除") {
			found = true
		}
	}
	if !found {
		t.Fatalf("应含 missing_ontology 人话样例: %v", dr["samples"])
	}
}

// 绑定全部命中时 dangling_parent 整项移除（合法跨文件引用零误报——§2.80 验收）。
func TestDanglingResolvedByBinding_Req651(t *testing.T) {
	srv, st := dependencyFixture(t)
	putSpec(t, st, "m2", "主二", `{"name":"主二","concepts":[{"name":"缺陷","parents":["数据集"]}]}`)
	putSpec(t, st, "t2", "目标二", `{"name":"目标二","concepts":[{"name":"数据集"}]}`)
	if _, err := st.CreateExternalRef(&repo.ExternalRef{FromOntoID: "m2", FromConcept: "缺陷",
		ToOntoID: "t2", ToConcept: "数据集", RefKind: "reuse"}); err != nil {
		t.Fatal(err)
	}
	_, out := runQuality(t, srv, "m2")
	fm := findingsOf(out)
	if _, hit := fm["dangling_parent"]; hit {
		t.Fatalf("绑定命中后 dangling_parent 应整项移除: %v", fm["dangling_parent"])
	}
}
