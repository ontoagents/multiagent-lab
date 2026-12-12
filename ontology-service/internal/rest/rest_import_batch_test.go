package rest

// REQ-648/M456（126 号 §3② 动线 A）：批量导入两阶段——全文件建资产（文件名命名/声明 IRI 捕获/imports
// 装载侧登记）＋imports IRI ∩ 资产声明 IRI 自动建仓内绑定（未命中=外部 IRI 态；zip 整包）；
// 断点 5 修订：单文件导入命名文件名优先＋装载侧自动登记。

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontoagents/ontoagents/ontology-service/internal/repo"
)

func batchFixture(t *testing.T) (*httptest.Server, *repo.Store) {
	t.Helper()
	st, err := repo.Open(filepath.Join(t.TempDir(), "batch.db"), "../../migrations")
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

func batchPost(t *testing.T, srv *httptest.Server, files map[string]string) (*http.Response, map[string]any) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for name, content := range files {
		fw, err := mw.CreateFormFile("files", name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(srv.URL+"/api/ontologies/import-batch", mw.FormDataContentType(), &body)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		var raw bytes.Buffer
		_, _ = raw.ReadFrom(resp.Body)
		t.Fatalf("批量导入应 201: %d %s", resp.StatusCode, raw.String())
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return resp, out
}

func ontByName(t *testing.T, st *repo.Store, name string) *repo.Ontology {
	t.Helper()
	all, err := st.ListOntologies()
	if err != nil {
		t.Fatal(err)
	}
	for i := range all {
		if all[i].Name == name {
			return &all[i]
		}
	}
	t.Fatalf("缺本体 %s", name)
	return nil
}

const ttlA = `@prefix ex: <http://ex.org/> .
@prefix owl: <http://www.w3.org/2002/07/owl#> .
@prefix rdfs: <http://www.w3.org/2000/01/rdf-schema#> .
<http://ex.org/dataset> a owl:Ontology ;
    owl:imports <http://ex.org/material> .
ex:Dataset a owl:Class ; rdfs:label "Dataset" .`

const ttlB = `@prefix ex: <http://ex.org/> .
@prefix owl: <http://www.w3.org/2002/07/owl#> .
@prefix rdfs: <http://www.w3.org/2000/01/rdf-schema#> .
<http://ex.org/material> a owl:Ontology .
ex:Material a owl:Class ; rdfs:label "Material" .`

const ttlC = `@prefix ex: <http://ex.org/> .
@prefix owl: <http://www.w3.org/2002/07/owl#> .
@prefix rdfs: <http://www.w3.org/2000/01/rdf-schema#> .
<http://ex.org/tool> a owl:Ontology ;
    owl:imports <http://example.org/remote/obi> .
ex:Tool a owl:Class ; rdfs:label "Tool" .`

// 动线 A 主路径：A imports B（声明 IRI 命中）→ 仓内绑定；C imports 远端 → 外部 IRI 态；
// 互引环（A imports B、B imports A）直接建边。
func TestImportBatchBindings(t *testing.T) {
	srv, st := batchFixture(t)
	_, out := batchPost(t, srv, map[string]string{
		"dataset-l3.ttl":  ttlA,
		"material-l2.ttl": ttlB,
		"tool-l1.ttl":     ttlC,
	})
	if got := int(out["created"].(float64)); got != 3 {
		t.Fatalf("应新建 3 个本体: %v | items=%v", out["created"], out["items"])
	}
	if got := int(out["bound"].(float64)); got != 1 {
		t.Fatalf("应绑定 1 条: %v", out["bound"])
	}
	bindings := out["bindings"].([]any)
	var resolved bool
	for _, b := range bindings {
		bm := b.(map[string]any)
		if bm["resolved"].(bool) {
			resolved = true
			if bm["iri"].(string) != "http://ex.org/material" {
				t.Fatalf("绑定 IRI 失真: %v", bm)
			}
		}
	}
	if !resolved {
		t.Fatalf("应有仓内绑定: %v", bindings)
	}
	// 绑定落 external_refs（to_onto_id 非空）
	a := ontByName(t, st, "dataset-l3")
	if a.OntologyIRI != "http://ex.org/dataset" {
		t.Fatalf("声明 IRI 应捕获: %q", a.OntologyIRI)
	}
	refs, err := st.ListExternalRefs(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	bound := false
	for _, r := range refs {
		if r.RefKind == "import" && r.ToOntoID != "" {
			bound = true
		}
	}
	if !bound {
		t.Fatalf("应有仓内绑定 ref: %+v", refs)
	}
	// 远端 IRI＝外部 IRI 态（to_onto_id 空）
	c := ontByName(t, st, "tool-l1")
	refsC, _ := st.ListExternalRefs(c.ID)
	ext := false
	for _, r := range refsC {
		if r.RefKind == "import" && r.ToOntoID == "" && r.ToConcept == "http://example.org/remote/obi" {
			ext = true
		}
	}
	if !ext {
		t.Fatalf("远端 imports 应为外部 IRI 态: %+v", refsC)
	}
	// 命名口径：文件名优先（断点 5 修订）
	if a.Name != "dataset-l3" {
		t.Fatalf("命名应取文件名: %q", a.Name)
	}
}

// 互引环直接建边（闭包并集装载已容忍——126 号 §3②）。
func TestImportBatchCycle(t *testing.T) {
	srv, st := batchFixture(t)
	cycleB := strings.Replace(ttlB, "<http://ex.org/material> a owl:Ontology .",
		"<http://ex.org/material> a owl:Ontology ;\n    owl:imports <http://ex.org/dataset> .", 1)
	_, out := batchPost(t, srv, map[string]string{"dataset.ttl": ttlA, "material.ttl": cycleB})
	if got := int(out["created"].(float64)); got != 2 || int(out["bound"].(float64)) != 2 {
		t.Fatalf("互引环应双向绑定: created=%v bound=%v", out["created"], out["bound"])
	}
	_ = st
}

// zip 整包解包导入。
func TestImportBatchZip(t *testing.T) {
	srv, _ := batchFixture(t)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range map[string]string{"pkg/material.ttl": ttlB, "pkg/tool.ttl": ttlC} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "bundle.zip")
	if _, err := fw.Write(buf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(srv.URL+"/api/ontologies/import-batch", mw.FormDataContentType(), &body)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("zip 批量应 201: %d", resp.StatusCode)
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if got := int(out["created"].(float64)); got != 2 {
		t.Fatalf("zip 内应建 2 个本体: %v", out)
	}
}

// 断点 5 修订：单文件导入命名文件名优先＋装载侧自动登记（此前 sp.Name 优先且不登记）。
func TestSingleImportNamingAndAutoRegister(t *testing.T) {
	srv, st := batchFixture(t)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "tool-l1.ttl")
	if _, err := fw.Write([]byte(ttlC)); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(srv.URL+"/api/ontologies/import", mw.FormDataContentType(), &body)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("单文件导入应 201: %d", resp.StatusCode)
	}
	m := ontByName(t, st, "tool-l1")
	if m.OntologyIRI != "http://ex.org/tool" {
		t.Fatalf("声明 IRI 应捕获: %q", m.OntologyIRI)
	}
	refs, _ := st.ListExternalRefs(m.ID)
	reg := false
	for _, r := range refs {
		if r.RefKind == "import" && r.ToOntoID == "" && r.ToConcept == "http://example.org/remote/obi" {
			reg = true
		}
	}
	if !reg {
		t.Fatalf("装载侧应自动登记外部 IRI 态: %+v", refs)
	}
}
