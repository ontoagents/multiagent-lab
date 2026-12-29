package importer

import "testing"

// REQ-648/M456：owl:Ontology 声明主体提取（文本级，同 detectExternalImports 口径）。
func TestDetectOntologyIRI(t *testing.T) {
	ttl := `@prefix ex: <http://ex.org/> .
<http://ex.org/dataset-l3> a owl:Ontology ;
    owl:imports <http://ex.org/material> .
ex:A a owl:Class .`
	if got := DetectOntologyIRI(ttl); got != "http://ex.org/dataset-l3" {
		t.Fatalf("TTL 绝对主体应命中: %q", got)
	}
	// rdf:type 形态 + imports 列表同行不干扰
	ttl2 := `@prefix owl: <http://www.w3.org/2002/07/owl#> .
<http://ex.org/m> rdf:type owl:Ontology ;
    owl:imports <http://ex.org/x>, <http://ex.org/y> .`
	if got := DetectOntologyIRI(ttl2); got != "http://ex.org/m" {
		t.Fatalf("rdf:type 形态应命中: %q", got)
	}
	// 相对主体 `<>` 不可解析 → 空
	if got := DetectOntologyIRI("<> a owl:Ontology .\nex:A a owl:Class ."); got != "" {
		t.Fatalf("相对主体应留空: %q", got)
	}
	// RDF/XML rdf:about
	xml := `<?xml version="1.0"?>
<rdf:RDF xmlns:owl="http://www.w3.org/2002/07/owl#">
  <owl:Ontology rdf:about="http://ex.org/obi"/>
</rdf:RDF>`
	if got := DetectOntologyIRI(xml); got != "http://ex.org/obi" {
		t.Fatalf("RDF/XML about 应命中: %q", got)
	}
	if got := DetectOntologyIRI("ex:A a owl:Class ."); got != "" {
		t.Fatalf("无声明应留空: %q", got)
	}
}
