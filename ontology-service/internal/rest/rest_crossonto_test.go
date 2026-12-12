package rest

// REQ-650/M458（126 号 §3②③ 动线 B）：概念候选端点（本 spec＋已绑定本体概念，标注来源）与
// TTL 导出 refs 感知（跨本体父/端点按目标本体 canonical IRI 解析——断点 4 修订）。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/ontoagents/ontoagents/ontology-service/internal/repo"
)

func crossFixture(t *testing.T) (*httptest.Server, *repo.Store) {
	t.Helper()
	st, err := repo.Open(filepath.Join(t.TempDir(), "cross.db"), "../../migrations")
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

func putSpec(t *testing.T, st *repo.Store, id, name, specJSON string) {
	t.Helper()
	if _, err := st.CreateOntology(id, name, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.PutArtifact(id, "spec_json", specJSON, true); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveVersion(id, 1, specJSON, "", ""); err != nil {
		t.Fatal(err)
	}
}

// 候选端点：local=本 spec；external=已绑定本体概念（去重、同名跳过、标注来源）；未绑定本体不入。
func TestConceptCandidates(t *testing.T) {
	srv, st := crossFixture(t)
	putSpec(t, st, "main", "主本体", `{"name":"主本体","concepts":[{"name":"缺陷"}]}`)
	putSpec(t, st, "target", "数据集本体", `{"name":"数据集本体","concepts":[{"name":"数据集"},{"name":"记录"}]}`)
	putSpec(t, st, "unbound", "未绑定", `{"name":"未绑定","concepts":[{"name":"孤立概念"}]}`)
	if _, err := st.CreateExternalRef(&repo.ExternalRef{
		FromOntoID: "main", FromConcept: "缺陷", ToOntoID: "target", ToConcept: "数据集", RefKind: "reuse",
	}); err != nil {
		t.Fatal(err)
	}
	r, err := http.Get(srv.URL + "/api/ontologies/main/concept-candidates")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("候选端点应 200: %d", r.StatusCode)
	}
	var out struct {
		Local    []string `json:"local"`
		External []struct {
			Name    string `json:"name"`
			OntoID  string `json:"onto_id"`
			OntoNam string `json:"onto_name"`
		} `json:"external"`
	}
	if err := json.NewDecoder(r.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if len(out.Local) != 1 || out.Local[0] != "缺陷" {
		t.Fatalf("local 失真: %v", out.Local)
	}
	names := map[string]string{}
	for _, e := range out.External {
		names[e.Name] = e.OntoNam
	}
	if names["数据集"] != "数据集本体" || names["记录"] != "数据集本体" {
		t.Fatalf("external 候选失真（应来自已绑定 target 并标注来源）: %+v", out.External)
	}
	if _, hit := names["孤立概念"]; hit {
		t.Fatalf("未绑定本体概念不应入候选: %+v", out.External)
	}
	if _, hit := names["缺陷"]; hit {
		t.Fatalf("同名概念命中本 spec 不应重复出候选: %+v", out.External)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
