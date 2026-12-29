package importer

// REQ-481/M281：sidecar materialize 实测（python+rdflib/owlrl 在场时真跑——依赖缺失自动 skip，
// 与对拍安全网同口径）。验证数据级闭包推断在输出、axiomatic 词汇闭包不入输出。

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestSidecarMaterialize_Req481(t *testing.T) {
	sc := testSidecar(t)
	input := "<urn:x:A> <http://www.w3.org/2000/01/rdf-schema#subClassOf> <urn:x:B> .\n" +
		"<urn:x:a> <http://www.w3.org/1999/02/22-rdf-syntax-ns#type> <urn:x:A> .\n"
	ttl, n, err := Materialize(sc, "turtle", input)
	if err != nil {
		// sidecar 依赖缺失统一 exit 3 + stderr「X 未安装：pip install X」；rdflib 为 owlrl
		// 基座，裸环境先倒在这——skip 匹配须覆盖全部依赖名（2026-10-31 CI 实锤：只匹配
		// 「owlrl 未安装」时「rdflib 未安装」漏网成 FAIL）。
		if strings.Contains(err.Error(), "未安装") {
			t.Skipf("sidecar 依赖缺失（物化档为环境增强项）: %v", err)
		}
		t.Fatalf("materialize: %v", err)
	}
	// 数据推断在：实例分类 a type B（subClassOf 上行）
	if !strings.Contains(ttl, "urn:x:a") || !strings.Contains(ttl, "urn:x:B") {
		t.Fatalf("物化输出应含 a type B 推断:\n%s", ttl)
	}
	// axiomatic 词汇闭包不入输出（rdf:Alt 为 OWL/RDF 公理集标志实体）
	if strings.Contains(ttl, "rdf:Alt") || strings.Contains(ttl, "<http://www.w3.org/2000/01/rdf-schema#Container>") {
		t.Fatalf("物化输出不应含 axiomatic 词汇闭包:\n%.400s", ttl)
	}
	if n <= 0 {
		t.Fatalf("计数应>0，实际 %d", n)
	}
}

// REQ-481 缺陷回归：owlrl eq-ref 对字面量也生成 sameAs 自环/type 归类（泛化 RDF，
// literal 作主语），rdflib 序列化直出裸字面量行——Oxigraph GSP PUT 严格解析 400
// （「"…" is not a valid subject or graph name」，2026-11-20 真机实锤 agri-experiment
// 版本号 "0.1" / gene_core 染色体臂 "11p"）致引擎启动失败。出口过滤后输出必须可回读。
func TestSidecarMaterialize_LiteralSubjectFiltered(t *testing.T) {
	sc := testSidecar(t)
	input := "<urn:x:A> <http://www.w3.org/2000/01/rdf-schema#subClassOf> <urn:x:B> .\n" +
		"<urn:x:i> <http://www.w3.org/1999/02/22-rdf-syntax-ns#type> <urn:x:A> .\n" +
		"<urn:x:i> <urn:x:locus> \"11p\" ; <urn:x:score> 0.1 ; <urn:x:ver> \"0.1\" .\n"
	ttl, _, err := Materialize(sc, "turtle", input)
	if err != nil {
		if strings.Contains(err.Error(), "未安装") {
			t.Skipf("sidecar 依赖缺失（物化档为环境增强项）: %v", err)
		}
		t.Fatalf("materialize: %v", err)
	}
	// 逐行校验：任何行不得以字面量（引号/数字）开头——Turtle 主语只能 IRI/BlankNode
	for i, line := range strings.Split(ttl, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "\"") || strings.HasPrefix(trimmed, "0.") {
			t.Fatalf("第 %d 行字面量作主语（泛化 RDF 泄漏）: %s", i+1, trimmed)
		}
	}
}

func testSidecar(t *testing.T) *Sidecar {
	t.Helper()
	sc := &Sidecar{Python: "python", Script: "../../../tools/rdf-sidecar/sidecar.py"}
	if _, err := os.Stat(sc.Script); err != nil {
		t.Skipf("sidecar.py 不可达: %v", err)
	}
	if _, err := exec.LookPath(sc.Python); err != nil {
		sc.Python = "python3"
		if _, err := exec.LookPath(sc.Python); err != nil {
			t.Skip("系统无 python")
		}
	}
	return sc
}
