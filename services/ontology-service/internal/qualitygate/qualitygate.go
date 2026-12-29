// Package qualitygate REQ-171 P1（26 号方案 §9 P1 / §5 底座 A）：本体资产质量门禁。
//
// 设计约束（方案 §5 约束原则，低侵入三原则）：
//   - 旁路：独立检查点（独立 REST + 独立调用时机），不嵌入既有生成主链路内部——llmcreate 仅在
//     既有「校验步骤」处增加一个校验源；
//   - 默认关：strict（错误级阻断）由调用方开关控制，默认宽松（仅告警不阻断）；
//   - 可摘除：质量报告以 ontology_artifact(format='quality-report') 形态存储（复用 D-O2 多形态
//     资产，零新表），删除该形态 artifact 即整体摘除。
//
// 检查项数据驱动（方案 §8-7：首批 8~12 项，按误报率迭代）——DefaultConfig 为内置清单，
// Config 可按检查项覆盖 enabled/severity。
package qualitygate

import (
	"fmt"
	"strings"

	pkgspec "github.com/ontoagents/ontoagents/pkg/ontology/spec"
)

// Severity 检查项严重级：error=错误级（strict 模式阻断/进修复循环）；warning=告警；info=提示。
type Severity string

const (
	SevError   Severity = "error"
	SevWarning Severity = "warning"
	SevInfo    Severity = "info"
)

// Dimension 质量分维度（方案 §9 P1：完备性/一致性/可维护性三维）。
type Dimension string

const (
	DimCompleteness    Dimension = "completeness"    // 完备性
	DimConsistency     Dimension = "consistency"     // 一致性
	DimMaintainability Dimension = "maintainability" // 可维护性
)

// CheckCfg 单检查项配置（数据驱动：enabled/severity 可覆盖默认）。
type CheckCfg struct {
	Enabled  bool     `json:"enabled"`
	Severity Severity `json:"severity"`
}

// Config 检查项配置：key=检查项 ID；nil 值项用默认。 nil *Config 等价默认全开。
type Config map[string]CheckCfg

// Finding 一组同检查项命中（count 全量计数，samples 截样）。
type Finding struct {
	CheckID   string    `json:"check_id"`
	Title     string    `json:"title"`
	Dimension Dimension `json:"dimension"`
	Severity  Severity  `json:"severity"`
	Count     int       `json:"count"`
	Samples   []string  `json:"samples"` // 路径级样例（如 concepts[2]），最多 maxSamples
}

// Score 三维质量分（0~100，扣分制）+ 加权综合分。
type Score struct {
	Overall         float64 `json:"overall"`
	Completeness    float64 `json:"completeness"`
	Consistency     float64 `json:"consistency"`
	Maintainability float64 `json:"maintainability"`
}

// Report 质量报告（入库形态：ontology_artifact format='quality-report'）。
type Report struct {
	Pass         bool      `json:"pass"` // strict 模式下 = 无错误级命中；宽松模式恒 true（仅告警不阻断）
	Strict       bool      `json:"strict"`
	ErrorCount   int       `json:"error_count"`
	WarningCount int       `json:"warning_count"`
	InfoCount    int       `json:"info_count"`
	Findings     []Finding `json:"findings"`
	Score        Score     `json:"score"`
	Stats        Stats     `json:"stats"`
}

// Stats 被检本体规模（报告可读性）。
type Stats struct {
	Concepts       int `json:"concepts"`
	Relations      int `json:"relations"`
	Instances      int `json:"instances"`
	DataProperties int `json:"data_properties,omitempty"` // REQ-268/M77
	Axioms         int `json:"axioms,omitempty"`          // REQ-269/M78
	Decisions      int `json:"decisions,omitempty"`       // REQ-544/M351 决策层条数
}

const maxSamples = 20

// checkDef 内置检查项定义。
type checkDef struct {
	id        string
	title     string
	dimension Dimension
	sev       Severity
	run       func(sp *pkgspec.Spec, add func(path string))
}

// defaultChecks 首批 11 项（方案 §9 P1：未连接类/循环层级/缺失注释标签/命名不一致/域值域未声明等）。
func defaultChecks() []checkDef {
	return []checkDef{
		{id: "orphan_concept", title: "未连接概念（无父级/无关系/无实例引用）", dimension: DimCompleteness, sev: SevWarning, run: checkOrphanConcept},
		{id: "missing_definition", title: "概念/关系缺失定义注释", dimension: DimCompleteness, sev: SevWarning, run: checkMissingDefinition},
		{id: "missing_label", title: "概念缺失展示标签", dimension: DimCompleteness, sev: SevInfo, run: checkMissingLabel},
		{id: "naming_style", title: "命名风格不一致", dimension: DimMaintainability, sev: SevWarning, run: checkNamingStyle},
		{id: "relation_endpoint_unspecified", title: "关系定义域/值域未声明", dimension: DimConsistency, sev: SevWarning, run: checkRelationEndpoints},
		{id: "dangling_relation_endpoint", title: "关系端点引用不存在的概念", dimension: DimConsistency, sev: SevError, run: checkDanglingRelation},
		{id: "dangling_parent", title: "父概念引用不存在", dimension: DimConsistency, sev: SevError, run: checkDanglingParent},
		{id: "hierarchy_cycle", title: "概念层级循环", dimension: DimConsistency, sev: SevError, run: checkHierarchyCycle},
		{id: "instance_type_missing", title: "实例无类型或类型不存在", dimension: DimConsistency, sev: SevError, run: checkInstanceType},
		{id: "dangling_instance_rel", title: "实例关系断言悬空（关系或目标实例不存在）", dimension: DimConsistency, sev: SevError, run: checkDanglingInstanceRel},
		{id: "duplicate_name", title: "命名重复（概念/关系/实例各自域内）", dimension: DimConsistency, sev: SevError, run: checkDuplicateName},
		// REQ-268/M77 数据属性一等公民配套检查
		{id: "dangling_dataprop_domain", title: "数据属性定义域引用不存在的概念", dimension: DimConsistency, sev: SevError, run: checkDanglingDataPropDomain},
		{id: "dangling_axiom_ref", title: "公理主体/目标引用不存在的概念", dimension: DimConsistency, sev: SevError, run: checkDanglingAxiomRef},
		{id: "undeclared_attribute_key", title: "实例属性键未声明为数据属性", dimension: DimCompleteness, sev: SevInfo, run: checkUndeclaredAttribute},
		// REQ-376①②/M172：限制公理承载配套检查（dangling 引用 + 基数约束 vs 实例断言）
		{id: "dangling_restriction", title: "限制公理属性/值域引用不存在", dimension: DimConsistency, sev: SevError, run: checkDanglingRestriction},
		{id: "restriction_cardinality", title: "实例断言违反基数限制（min/max/cardinality）", dimension: DimConsistency, sev: SevError, run: checkRestrictionCardinality},
		// REQ-473/M273：函数性特性配套检查——functional/inverse_functional 关系上实例多目标断言
		{id: "functional_relation_multiplicity", title: "函数性关系实例断言多值（functional/inverse_functional 应唯一）", dimension: DimConsistency, sev: SevWarning, run: checkFunctionalMultiplicity},
		// REQ-651/M459（126 号 §3④）：依赖可达——正式检查项（检出在 REST 层合成：external_refs
		// 逐条 AnnotateDangling 的 missing_ontology/missing_concept；此处注册使其可配置启停/调级）。
		{id: "dependency_reachable", title: "跨本体依赖可达（目标本体/pin 快照/被引概念存在）", dimension: DimConsistency, sev: SevWarning, run: func(sp *pkgspec.Spec, add func(string)) {}},
		// REQ-544/M351：决策层完备性 warning 检查（无必答槽/无拒绝路径——软提示不阻断，
		// 硬校验在 spec.Validate：id 唯一/问题非空/source 引用存在）
		{id: "decision_no_slots", title: "决策无必答证据槽（required_slots 空——判断依据未结构化）", dimension: DimCompleteness, sev: SevWarning, run: checkDecisionNoSlots},
		{id: "decision_no_routes", title: "决策无拒绝路径（reject_routes 空——何时不适用未声明）", dimension: DimCompleteness, sev: SevWarning, run: checkDecisionNoRoutes},
	}
}

// checkDecisionNoSlots REQ-544/M351：决策缺必答槽 warning（判断依据未结构化——槽位可放行但质量弱）。
func checkDecisionNoSlots(sp *pkgspec.Spec, add func(path string)) {
	for i, d := range sp.Decisions {
		if len(d.RequiredSlots) == 0 {
			add(fmt.Sprintf("decisions[%d]", i))
		}
	}
}

// checkDecisionNoRoutes REQ-544/M351：决策缺拒绝路径 warning（何时不适用未声明——决策可审计性弱化）。
func checkDecisionNoRoutes(sp *pkgspec.Spec, add func(path string)) {
	for i, d := range sp.Decisions {
		if len(d.RejectRoutes) == 0 {
			add(fmt.Sprintf("decisions[%d]", i))
		}
	}
}

// checkFunctionalMultiplicity REQ-473/M273：声明 functional/inverse_functional 的关系，
// 实例断言出现多目标即 warning（提示而非 error——闭世界数据缺失下多值或为暂态）。
func checkFunctionalMultiplicity(sp *pkgspec.Spec, add func(path string)) {
	hasCh := map[string]map[string]bool{}
	for _, r := range sp.Relations {
		m := map[string]bool{}
		for _, c := range r.Characteristics {
			m[c] = true
		}
		hasCh[r.Name] = m
	}
	for _, inst := range sp.Instances {
		byRel := map[string]int{}
		for _, ir := range inst.Relations {
			byRel[ir.Rel]++
		}
		for rel, n := range byRel {
			ch := hasCh[rel]
			if ch == nil {
				continue
			}
			if (ch["functional"] || ch["inverse_functional"]) && n > 1 {
				add(fmt.Sprintf("instances[%s].relations[%s]（%d 个目标，函数性应至多 1）", inst.Name, rel, n))
			}
		}
	}
}

// checkDanglingRestriction REQ-376②：限制公理 Property 须引用已定义关系、Target 须引用已定义概念。
func checkDanglingRestriction(sp *pkgspec.Spec, add func(path string)) {
	relNames := map[string]bool{}
	for _, r := range sp.Relations {
		relNames[r.Name] = true
	}
	conNames := map[string]bool{}
	for _, c := range sp.Concepts {
		conNames[c.Name] = true
	}
	for _, c := range sp.Concepts {
		for j, rst := range c.Restrictions {
			if !relNames[rst.Property] {
				add(fmt.Sprintf("concepts[%s].restrictions[%d].property", c.Name, j))
			}
			if rst.Target != "" && !conNames[rst.Target] {
				add(fmt.Sprintf("concepts[%s].restrictions[%d].target", c.Name, j))
			}
		}
	}
}

// checkRestrictionCardinality REQ-376②：实例断言数量 vs 概念限制基数（min/max/cardinality）——
// 属性约束建模面的质量门禁兑现（实例对属性 p 的断言次数 < min 或 > max 或 ≠ cardinality 即命中）。
func checkRestrictionCardinality(sp *pkgspec.Spec, add func(path string)) {
	for _, c := range sp.Concepts {
		for _, rst := range c.Restrictions {
			if rst.Type != "cardinality" && rst.Type != "min_cardinality" && rst.Type != "max_cardinality" {
				continue
			}
			for _, it := range sp.Instances {
				if it.Concept != c.Name {
					continue
				}
				n := 0
				for _, ir := range it.Relations {
					if ir.Rel == rst.Property {
						n++
					}
				}
				violate := false
				switch rst.Type {
				case "cardinality":
					violate = n != rst.Value
				case "min_cardinality":
					violate = n < rst.Value
				case "max_cardinality":
					violate = n > rst.Value
				}
				if violate {
					add(fmt.Sprintf("instances[%s].relations[%s]（断言 %d 次 vs %s=%d）", it.Name, rst.Property, n, rst.Type, rst.Value))
				}
			}
		}
	}
}

// DefaultConfig 内置默认配置（全开、默认严重级）。
func DefaultConfig() Config {
	cfg := Config{}
	for _, d := range defaultChecks() {
		cfg[d.id] = CheckCfg{Enabled: true, Severity: d.sev}
	}
	return cfg
}

// Check 执行质量检查。cfg 为 nil 时用默认配置；未登记的检查项 ID 忽略。
func Check(sp *pkgspec.Spec, cfg Config) *Report {
	if cfg == nil {
		cfg = DefaultConfig()
	}
	rep := &Report{Strict: false, Findings: []Finding{}, Stats: Stats{
		Concepts: len(sp.Concepts), Relations: len(sp.Relations), Instances: len(sp.Instances),
		DataProperties: len(sp.DataProperties), Axioms: len(sp.Axioms), Decisions: len(sp.Decisions),
	}}
	byID := map[string]checkDef{}
	for _, d := range defaultChecks() {
		byID[d.id] = d
	}
	for _, d := range defaultChecks() {
		cc, ok := cfg[d.id]
		if !ok || !cc.Enabled {
			continue
		}
		f := Finding{CheckID: d.id, Title: d.title, Dimension: d.dimension, Severity: cc.Severity, Samples: []string{}}
		d.run(sp, func(path string) {
			f.Count++
			if len(f.Samples) < maxSamples {
				f.Samples = append(f.Samples, path)
			}
		})
		if f.Count > 0 {
			rep.Findings = append(rep.Findings, f)
			switch f.Severity {
			case SevError:
				rep.ErrorCount += f.Count
			case SevWarning:
				rep.WarningCount += f.Count
			default:
				rep.InfoCount += f.Count
			}
		}
	}
	rep.Score = scoreOf(rep.Findings)
	rep.Pass = rep.ErrorCount == 0 // 宽松/严格统一以错误级命中判定 Pass；宽松模式调用方不阻断即可
	return rep
}

// refDanglingCheckIDs REQ-651/M459：悬空引用类检查（统一解析规则后处理的作用面）。
var refDanglingCheckIDs = map[string]bool{
	"dangling_parent": true, "dangling_relation_endpoint": true, "dangling_dataprop_domain": true,
	"dangling_axiom_ref": true, "dangling_restriction": true, "instance_type_missing": true,
}

// CheckWithRefs REQ-651/M459（126 号 §3④ 检查层）：悬空引用解析链扩展——统一规则
// 「本 spec → external_refs 绑定 → 外部 IRI 登记态」对 dangling 类命中后处理：
// 样本名命中绑定（to_onto_id 非空）→ 剔样（跨本体可达——零误报，strict 不再拦死合法导入）；
// 命中外部 IRI 登记态 → 该检查项降级 info（语义悬空引用合法）。两组名皆空时与 Check 等价。
// 注：Samples 截样（maxSamples）——Count 保留原值不按构成重算（构成以样本判定；整项全剔才移除）。
func CheckWithRefs(sp *pkgspec.Spec, cfg Config, boundNames, externalNames map[string]bool) *Report {
	rep := Check(sp, cfg)
	refineFindings(rep, boundNames, externalNames)
	return rep
}

// Recount 变更 findings（增删/降级）后重算计数/评分/Pass（REST 合成检查项后调用）。
func Recount(rep *Report) {
	rep.ErrorCount, rep.WarningCount, rep.InfoCount = 0, 0, 0
	for _, f := range rep.Findings {
		switch f.Severity {
		case SevError:
			rep.ErrorCount += f.Count
		case SevWarning:
			rep.WarningCount += f.Count
		default:
			rep.InfoCount += f.Count
		}
	}
	rep.Score = scoreOf(rep.Findings)
	rep.Pass = rep.ErrorCount == 0
}

func refineFindings(rep *Report, boundNames, externalNames map[string]bool) {
	if len(boundNames) == 0 && len(externalNames) == 0 {
		return
	}
	kept := rep.Findings[:0]
	for _, f := range rep.Findings {
		if !refDanglingCheckIDs[f.CheckID] {
			kept = append(kept, f)
			continue
		}
		samples := []string{}
		externalHits, localHits := 0, 0
		for _, s := range f.Samples {
			name := externalNameOf(s)
			switch {
			case boundNames[name]:
				// 绑定命中——跨本体可达：剔样
			case externalNames[name]:
				externalHits++
				samples = append(samples, s)
			default:
				localHits++
				samples = append(samples, s)
			}
		}
		if len(samples) == 0 {
			continue // 样本内全部跨本体可达——整个 finding 移除
		}
		if externalHits > 0 && localHits == 0 {
			f.Severity = SevInfo // 全外部登记态——降级 info
		}
		f.Samples = samples
		kept = append(kept, f)
	}
	rep.Findings = kept
	Recount(rep)
}

// externalNameOf 样本路径提取被引用名（`…=名称` 尾段——各 dangling 检查 add 的统一形态）。
func externalNameOf(sample string) string {
	if i := strings.LastIndex(sample, "="); i >= 0 {
		return sample[i+1:]
	}
	return sample
}

// ErrorMessages 错误级命中回喂文案（llmcreate 修复循环用；空=门禁通过）。
func (r *Report) ErrorMessages() []string {
	msgs := []string{}
	for _, f := range r.Findings {
		if f.Severity != SevError {
			continue
		}
		msgs = append(msgs, fmt.Sprintf("%s（%s）：%s，共 %d 处，如 %s",
			f.Title, f.CheckID, dimensionLabel(f.Dimension), f.Count, strings.Join(f.Samples, "、")))
	}
	return msgs
}

// WarningMessages 全部 warning 级命中的消息（REQ-247：修复环回喂用——提升草案质量不阻断）。
func (r *Report) WarningMessages() []string {
	out := []string{}
	for _, f := range r.Findings {
		if f.Severity == SevWarning {
			out = append(out, fmt.Sprintf("%s：%s，共 %d 处，如 %s", f.Title, dimensionLabel(f.Dimension), f.Count, strings.Join(f.Samples, "、")))
		}
	}
	return out
}

func dimensionLabel(d Dimension) string {
	switch d {
	case DimCompleteness:
		return "完备性"
	case DimConsistency:
		return "一致性"
	default:
		return "可维护性"
	}
}

// scoreOf 扣分制：error -10 / warning -3 / info -1（按 count，单维地板 0）；
// 综合 = 完备性×0.35 + 一致性×0.45 + 可维护性×0.2（一致性权重最高，呼应设计铁律的量化依据）。
func scoreOf(findings []Finding) Score {
	penalty := map[Dimension]float64{DimCompleteness: 0, DimConsistency: 0, DimMaintainability: 0}
	for _, f := range findings {
		w := 1.0
		switch f.Severity {
		case SevError:
			w = 10
		case SevWarning:
			w = 3
		}
		penalty[f.Dimension] += w * float64(f.Count)
	}
	dim := func(p float64) float64 {
		if p >= 100 {
			return 0
		}
		return 100 - p
	}
	s := Score{
		Completeness:    dim(penalty[DimCompleteness]),
		Consistency:     dim(penalty[DimConsistency]),
		Maintainability: dim(penalty[DimMaintainability]),
	}
	s.Overall = 0.35*s.Completeness + 0.45*s.Consistency + 0.2*s.Maintainability
	return s
}

// ---- 检查项实现（纯函数，路径级 add 回调） ----

func conceptIndex(sp *pkgspec.Spec) map[string]int {
	idx := map[string]int{}
	for i, c := range sp.Concepts {
		idx[c.Name] = i
	}
	return idx
}

func checkOrphanConcept(sp *pkgspec.Spec, add func(string)) {
	connected := map[string]bool{}
	for _, r := range sp.Relations {
		connected[r.From], connected[r.To] = true, true
	}
	hasInstance := map[string]bool{}
	for _, in := range sp.Instances {
		hasInstance[in.Concept] = true
	}
	for i, c := range sp.Concepts {
		if len(c.Parents) == 0 && !connected[c.Name] && !hasInstance[c.Name] {
			add(fmt.Sprintf("concepts[%d](%s)", i, c.Name))
		}
	}
}

func checkMissingDefinition(sp *pkgspec.Spec, add func(string)) {
	for i, c := range sp.Concepts {
		if strings.TrimSpace(c.Definition) == "" {
			add(fmt.Sprintf("concepts[%d](%s).definition", i, c.Name))
		}
	}
	for i, r := range sp.Relations {
		if strings.TrimSpace(r.Definition) == "" {
			add(fmt.Sprintf("relations[%d](%s).definition", i, r.Name))
		}
	}
}

func checkMissingLabel(sp *pkgspec.Spec, add func(string)) {
	for i, c := range sp.Concepts {
		if strings.TrimSpace(c.Label) == "" {
			add(fmt.Sprintf("concepts[%d](%s).label", i, c.Name))
		}
	}
}

// nameStyle 命名风格归类：latin_camel / latin_snake / cjk / other。
func nameStyle(s string) string {
	if s == "" {
		return "other"
	}
	hasCJK, hasUpper, hasLower, hasUnderscore := false, false, false, false
	for _, r := range s {
		switch {
		case r >= 0x4E00 && r <= 0x9FFF:
			hasCJK = true
		case r >= 'A' && r <= 'Z':
			hasUpper = true
		case r >= 'a' && r <= 'z':
			hasLower = true
		case r == '_':
			hasUnderscore = true
		}
	}
	switch {
	case hasCJK:
		return "cjk"
	case hasUnderscore && hasLower:
		return "latin_snake"
	case hasUpper && hasLower:
		return "latin_camel"
	default:
		return "other"
	}
}

func checkNamingStyle(sp *pkgspec.Spec, add func(string)) {
	// 只比拉丁系命名风格（camel/snake）：CJK 名在本平台双语教学语境属合法形态，不参与
	// 风格主导判定（降误报，方案 §8-7 按误报率迭代）。
	counts := map[string]int{}
	styles := map[string]string{} // name -> style（概念为主）
	for _, c := range sp.Concepts {
		st := nameStyle(c.Name)
		if st == "other" || st == "cjk" {
			continue
		}
		counts[st]++
		styles[c.Name] = st
	}
	if len(counts) < 2 {
		return
	}
	// 主导风格之外的全部命中（少数派风格即「不一致」）。主导并列时按固定序 camel 优先——
	// map 遍历序受运行时扰动（Go 故意随机化），不钉死则同一 spec 两次运行出相反主导，
	// 质量报告不可复现（2026-10-31 CI ubuntu 裸环境实锤 flaky 后改固定序）。
	dominant := ""
	max := 0
	for _, st := range []string{"latin_camel", "latin_snake"} {
		if n := counts[st]; n > max {
			dominant, max = st, n
		}
	}
	for _, c := range sp.Concepts {
		if st, ok := styles[c.Name]; ok && st != dominant {
			add(fmt.Sprintf("concepts[%d](%s) 风格 %s ≠ 主导 %s", indexOfConcept(sp, c.Name), c.Name, st, dominant))
		}
	}
}

func indexOfConcept(sp *pkgspec.Spec, name string) int {
	for i, c := range sp.Concepts {
		if c.Name == name {
			return i
		}
	}
	return -1
}

func checkRelationEndpoints(sp *pkgspec.Spec, add func(string)) {
	for i, r := range sp.Relations {
		if strings.TrimSpace(r.From) == "" || strings.TrimSpace(r.To) == "" {
			add(fmt.Sprintf("relations[%d](%s).from/to", i, r.Name))
		}
	}
}

func checkDanglingRelation(sp *pkgspec.Spec, add func(string)) {
	idx := conceptIndex(sp)
	for i, r := range sp.Relations {
		if _, ok := idx[r.From]; r.From != "" && !ok {
			add(fmt.Sprintf("relations[%d](%s).from=%s", i, r.Name, r.From))
		}
		if _, ok := idx[r.To]; r.To != "" && !ok {
			add(fmt.Sprintf("relations[%d](%s).to=%s", i, r.Name, r.To))
		}
	}
}

// checkDanglingDataPropDomain REQ-268/M77：数据属性定义域悬空（对称 dangling_relation_endpoint，
// domain 为空=不限定义域不命中）。
func checkDanglingDataPropDomain(sp *pkgspec.Spec, add func(string)) {
	idx := conceptIndex(sp)
	for i, dp := range sp.DataProperties {
		if _, ok := idx[dp.Domain]; dp.Domain != "" && !ok {
			add(fmt.Sprintf("data_properties[%d](%s).domain=%s", i, dp.Name, dp.Domain))
		}
	}
}

// checkDanglingAxiomRef REQ-269/M78：公理主体/目标引用未定义概念（一致性）。
// spec.Validate 亦拦截（错误级阻断保存）；此处置于 qualitygate 供非保存路径（导入/生成）同一把尺。
func checkDanglingAxiomRef(sp *pkgspec.Spec, add func(string)) {
	idx := conceptIndex(sp)
	for i, ax := range sp.Axioms {
		if _, ok := idx[ax.Subject]; !ok && ax.Subject != "" {
			add(fmt.Sprintf("axioms[%d].subject=%s", i, ax.Subject))
		}
		for j, tgt := range ax.Targets {
			if _, ok := idx[tgt]; !ok && tgt != "" {
				add(fmt.Sprintf("axioms[%d].targets[%d]=%s", i, j, tgt))
			}
		}
	}
}

// checkUndeclaredAttribute REQ-268/M77：实例属性键未声明为数据属性（完备性提示）。
// 仅当本体声明过至少一个数据属性时才检查——存量自由属性资产（零声明）不受扰不扣分。
func checkUndeclaredAttribute(sp *pkgspec.Spec, add func(string)) {
	if len(sp.DataProperties) == 0 {
		return
	}
	decl := map[string]bool{}
	for _, dp := range sp.DataProperties {
		decl[dp.Name] = true
	}
	for i, it := range sp.Instances {
		for k := range it.Attributes {
			if !decl[k] {
				add(fmt.Sprintf("instances[%d].attributes[%s]", i, k))
			}
		}
	}
}

func checkDanglingParent(sp *pkgspec.Spec, add func(string)) {
	idx := conceptIndex(sp)
	for i, c := range sp.Concepts {
		for j, p := range c.Parents {
			if _, ok := idx[p]; !ok {
				add(fmt.Sprintf("concepts[%d](%s).parents[%d]=%s", i, c.Name, j, p))
			}
		}
	}
}

func checkHierarchyCycle(sp *pkgspec.Spec, add func(string)) {
	idx := conceptIndex(sp)
	color := map[string]int{} // 0=白 1=灰 2=黑
	var visit func(name string, path []string)
	visit = func(name string, path []string) {
		switch color[name] {
		case 1: // 回边：报告环路径
			start := 0
			for i, p := range path {
				if p == name {
					start = i
					break
				}
			}
			add("cycle: " + strings.Join(append(append([]string{}, path[start:]...), name), " -> "))
			return
		case 2:
			return
		}
		color[name] = 1
		path = append(path, name)
		if i, ok := idx[name]; ok {
			for _, p := range sp.Concepts[i].Parents {
				if _, exists := idx[p]; exists {
					visit(p, path)
				}
			}
		}
		color[name] = 2
	}
	for _, c := range sp.Concepts {
		visit(c.Name, nil)
	}
}

func checkInstanceType(sp *pkgspec.Spec, add func(string)) {
	idx := conceptIndex(sp)
	for i, in := range sp.Instances {
		if strings.TrimSpace(in.Concept) == "" {
			add(fmt.Sprintf("instances[%d](%s).concept 缺失", i, in.Name))
		} else if _, ok := idx[in.Concept]; !ok {
			add(fmt.Sprintf("instances[%d](%s).concept=%s 不存在", i, in.Name, in.Concept))
		}
	}
}

func checkDanglingInstanceRel(sp *pkgspec.Spec, add func(string)) {
	rels := map[string]bool{}
	for _, r := range sp.Relations {
		rels[r.Name] = true
	}
	insts := map[string]bool{}
	for _, in := range sp.Instances {
		insts[in.Name] = true
	}
	for i, in := range sp.Instances {
		for j, ir := range in.Relations {
			if !rels[ir.Rel] {
				add(fmt.Sprintf("instances[%d](%s).relations[%d].rel=%s 未定义", i, in.Name, j, ir.Rel))
			}
			if !insts[ir.Target] {
				add(fmt.Sprintf("instances[%d](%s).relations[%d].target=%s 不存在", i, in.Name, j, ir.Target))
			}
		}
	}
}

func checkDuplicateName(sp *pkgspec.Spec, add func(string)) {
	seen := map[string][]int{}
	for i, c := range sp.Concepts {
		seen[c.Name] = append(seen[c.Name], i)
	}
	for name, idxs := range seen {
		if len(idxs) > 1 {
			add(fmt.Sprintf("concepts %s 重复定义于 %v", name, idxs))
		}
	}
	seenR := map[string][]int{}
	for i, r := range sp.Relations {
		seenR[r.Name] = append(seenR[r.Name], i)
	}
	for name, idxs := range seenR {
		if len(idxs) > 1 {
			add(fmt.Sprintf("relations %s 重复定义于 %v", name, idxs))
		}
	}
	seenI := map[string][]int{}
	for i, in := range sp.Instances {
		seenI[in.Name] = append(seenI[in.Name], i)
	}
	for name, idxs := range seenI {
		if len(idxs) > 1 {
			add(fmt.Sprintf("instances %s 重复定义于 %v", name, idxs))
		}
	}
}

// Remediations 检查项修复指引（REQ-331②：每条 finding 附「怎么改」人话指引——
// 机器产报告人做决策，只给动线不代改；check_id→指引，未登记项前端降级纯展示）。
var Remediations = map[string]string{
	"decision_no_slots":             "为决策补 required_slots（slot+source，source 用 relation:名称 / concept:名称 引用本体元素）——把判断依据结构化为可审计证据。",
	"decision_no_routes":            "为决策补 reject_routes（route+reason）——声明「什么情况下不做/打回」，提升决策可审计性。",
	"orphan_concept":                "为该概念挂到父概念（层级）或建立至少一条关系/实例引用，消除孤立；若确属冗余概念可删除。",
	"missing_definition":            "补 definition：一句话说清「这是什么、边界在哪」——可参考学习中心方法论「概念定义」卡（七阶段·概念化）。",
	"missing_label":                 "补 label（展示名）——图形编辑或 JSON 编辑的 label 字段，用于可视化与列表展示。",
	"naming_style":                  "统一命名风格：中文名+英文 label 是平台惯例；同一类对象用同一风格（如全部中文名或全部英文），避免中英混写。",
	"relation_endpoint_unspecified": "为关系补全 from/to（定义域/值域）——关系两端必须挂在已定义概念上，图形编辑拖线即可声明。",
	"dangling_relation_endpoint":    "关系的 from/to 引用了不存在的概念：改指到已定义概念，或先创建被引用概念（「前往图形编辑」按样例定位）。",
	"dangling_parent":               "父概念引用不存在：修正 parents 拼写，或改挂到已存在的上位概念。",
	"hierarchy_cycle":               "概念层级出现循环（A→B→A）：打破环路——层级应是 DAG，把其中一条 parents 改指更高层概念或删除。",
	"instance_type_missing":         "实例缺类型或类型不存在：为实例指定已定义概念，或先创建其所属概念。",
	"dangling_instance_rel":         "实例关系断言悬空：rel 须是已定义关系、target 须是已存在实例——逐条对齐样例中的断言。",
	"duplicate_name":                "命名重复：同域内概念/关系/实例各自唯一（概念与实例还跨域唯一）——重命名其一，引用会随保存校验提示修正。",
	"dangling_dataprop_domain":      "数据属性 domain 引用不存在的概念：改指到已定义概念或清空（不限定义域）。",
	"dangling_axiom_ref":            "公理主体/目标引用不存在的概念：修正为已定义概念；未注册目标在导入侧会被丢弃（REQ-269）。",
	"undeclared_attribute_key":      "实例属性键未声明为数据属性：在 data_properties 声明同名属性（name/label/domain/range），或改掉实例上的自由属性键。",
	"reasoning_owlrl":               "OWL 2 RL 推理一致性未通过（owlrl）：查看 violations 明细定位冲突公理——多为 disjoint 与实例断言矛盾或层级循环；修正后重跑检查。",
}

// AllRemediations 全量指引（REST 只读透出，前端 finding 行按 check_id 取用）。
func AllRemediations() map[string]string {
	out := make(map[string]string, len(Remediations))
	for k, v := range Remediations {
		out[k] = v
	}
	return out
}
