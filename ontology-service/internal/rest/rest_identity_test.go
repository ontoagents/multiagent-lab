package rest

// REQ-649/M457（126 号 §3① 身份层）：默认声明 IRI（本地构建）、导入捕获（命名空间/概念级映射）、
// per-本体 export_iri_mode 灰度（source=源 IRI 重建；默认空=canonical 现状字节不变）、identity 端点。

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontoagents/ontoagents/ontology-service/internal/repo"
)

func identityFixture(t *testing.T) (*httptest.Server, *repo.Store) {
	t.Helper()
	st, err := repo.Open(filepath.Join(t.TempDir(), "identity.db"), "../../migrations")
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

// 本地构建默认声明 IRI：urn:o:{id}: 兼容现状（动线 D 被引用的对称面）。
func TestDefaultOntologyIRI(t *testing.T) {
	srv, st := identityFixture(t)
	r, err := http.Post(srv.URL+"/api/ontologies/seed-sample", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	o, err := st.GetOntology("onto_k8s_ops")
	if err != nil {
		t.Fatal(err)
	}
	if o.OntologyIRI != "urn:o:onto_k8s_ops:" {
		t.Fatalf("本地构建默认声明 IRI 失真: %q", o.OntologyIRI)
	}
}

// 导入捕获：base_namespace（类 IRI 主导前缀）+ concept-iris 工件；export_iri_mode=source 时
// 导出按源 IRI 重建；默认空=canonical 现状（urn:o:）不变。
func TestIdentityCaptureAndSourceExport(t *testing.T) {
	srv, st := identityFixture(t)
	ttl := "@prefix ex: <http://ex.org/ns#> .\n" +
		"@prefix other: <http://other.example/v/> .\n" +
		"@prefix owl: <http://www.w3.org/2002/07/owl#> .\n" +
		"@prefix rdfs: <http://www.w3.org/2000/01/rdf-schema#> .\n" +
		"<http://ex.org/ns#dataset> a owl:Ontology .\n" +
		"ex:Dataset a owl:Class ; rdfs:label \"Dataset\" .\n" +
		"ex:Record a owl:Class ; rdfs:label \"Record\" .\n" +
		"other:Mixin a owl:Class ; rdfs:label \"Mixin\" .\n"
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("files", "dataset-l3.ttl")
	_, _ = fw.Write([]byte(ttl))
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(srv.URL+"/api/ontologies/import-batch", mw.FormDataContentType(), &body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("导入应 201: %d", resp.StatusCode)
	}
	o := ontByName(t, st, "dataset-l3")
	if o.BaseNamespace != "http://ex.org/ns#" {
		t.Fatalf("概念命名空间应取主导前缀: %q", o.BaseNamespace)
	}
	if o.ExportIRIMode != "" {
		t.Fatalf("导出开关缺省应为空: %q", o.ExportIRIMode)
	}
	// 概念级映射工件
	cb, _, err := st.GetArtifact(o.ID, "concept-iris")
	if err != nil || !strings.Contains(cb, "http://ex.org/ns#Dataset") {
		t.Fatalf("concept-iris 工件缺失或失真: %q %v", cb, err)
	}
	// 默认导出＝canonical 现状（urn:o:）
	ttlOut := exportTTL(t, srv, o.ID)
	if !strings.Contains(ttlOut, "urn:o:"+o.ID+":concept:Dataset") {
		t.Fatalf("默认导出应维持 canonical: %s", ttlOut[:400])
	}
	// identity 端点开 source → 源 IRI 重建（映射命中；无映射概念按命名空间拼接）
	if code := postIdentity(t, srv, o.ID, `{"export_iri_mode":"source"}`); code != 200 {
		t.Fatalf("identity source 应 200: %d", code)
	}
	ttlOut = exportTTL(t, srv, o.ID)
	if !strings.Contains(ttlOut, "<http://ex.org/ns#Dataset>") {
		t.Fatalf("source 导出应按映射重建概念 IRI: %s", ttlOut[:400])
	}
	if !strings.Contains(ttlOut, "<http://other.example/v/Mixin>") {
		t.Fatalf("source 导出应按概念级映射重建（其他命名空间的类用原 IRI）: %s", ttlOut[:400])
	}
	if strings.Contains(ttlOut, "urn:o:"+o.ID+":concept:Dataset") {
		t.Fatalf("source 导出不应再对该概念用 canonical: %s", ttlOut[:400])
	}
	// 灰度回拨 canonical：字节回到现状形态
	if code := postIdentity(t, srv, o.ID, `{"export_iri_mode":"canonical"}`); code != 200 {
		t.Fatalf("identity canonical 应 200: %d", code)
	}
	ttlOut = exportTTL(t, srv, o.ID)
	if !strings.Contains(ttlOut, "urn:o:"+o.ID+":concept:Dataset") {
		t.Fatalf("canonical 锁定后应回 canonical: %s", ttlOut[:400])
	}
	// 非法开关值 400
	if code := postIdentity(t, srv, o.ID, `{"export_iri_mode":"bogus"}`); code != http.StatusBadRequest {
		t.Fatalf("非法 mode 应 400: %d", code)
	}
}

func exportTTL(t *testing.T, srv *httptest.Server, id string) string {
	t.Helper()
	r, err := http.Get(srv.URL + "/api/ontologies/" + id + "/export?format=turtle")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("导出应 200: %d", r.StatusCode)
	}
	var sb strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := r.Body.Read(buf)
		sb.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return sb.String()
}

func postIdentity(t *testing.T, srv *httptest.Server, id, payload string) int {
	t.Helper()
	resp, err := http.Post(srv.URL+"/api/ontologies/"+id+"/identity", "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}
