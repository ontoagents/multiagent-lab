// Package llmcreate LLM 辅助创建（REQ-82）：生成-校验循环（最多 3 轮），草稿必须经用户预览确认。
// 模型能力归主平台（/api/ontology-llm/generate 代理），校验归构建平面（与人工编辑共用 Validate）。
// REQ-171 P1 循环升级（26 号方案 §9 P1 / 设计铁律）：校验源从结构 Validate 扩展为
// 「结构 Validate + 质量门禁 qualitygate」双源——错误级命中回喂修复（≤3 轮），
// 3 轮未过转人工预览（既有语义），全程不静默放行。
package llmcreate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	pkgspec "github.com/ontoagents/ontoagents/pkg/ontology/spec"
	"github.com/ontoagents/ontoagents/pkg/platformtoken"

	"github.com/ontoagents/ontoagents/ontology-service/internal/qualitygate"
	"github.com/ontoagents/ontoagents/ontology-service/internal/seed"
)

// 生成提示词静态骨架（REQ-271⑥：ontochat/prompts.go 同源透出页面只读展示，避免复制双源）。
const (
	SpecRolePrompt  = "你是本体建模专家。请根据领域描述生成一个本体 spec_json，严格遵循以下 JSON Schema：\n"
	SpecRulesPrompt = "\n\n规则：\n- concepts[].name 唯一且非空；relations[].from/to 必须引用已定义概念；instances[].concept 必须引用已定义概念；instances[].relations[].rel/target 必须引用已定义关系/实例。\n- data_properties（可选，REQ-268）：实例 attributes 中值得声明类型的字面量属性——name 与 attributes 键同名、domain 引用概念 name（可省）、range 用 string|number|integer|boolean|date 短名。\n- 只输出 JSON，不要 markdown 代码块或其他文本。"
	// FewShotHeaderPrompt 种子范例段前缀（buildFewShot 注入；无命中种子时整段不进 prompt）。
	FewShotHeaderPrompt = "\n\n参考范例（同领域种子本体的结构与粒度，仅供参照——不要照抄概念名）："
	// ClarifyPrompt AI 创建澄清轮（REQ-306 A1）：生成前缺口清单——把 OntoChat domain「归纳+足够判断」
	// 的能力前移到快路径的微对话（逐轮补充、可随时跳过直接生成）。
	ClarifyPrompt = `你是本体建模访谈专家。用户想用 AI 生成一个本体，正在补充建模材料。请：
1. 用一句话复述你理解的建模范围（领域+用途）；
2. 按五个维度检查材料是否足以生成可用的本体草稿，逐维输出一行「维度：已足够」或「维度：缺——<一句话说明缺什么>」：
   概念覆盖（主要实体类型是否清楚）/ 关系与层级（实体间关系与分类层级）/ 属性（关键对象有哪些值得记录的属性）/ 实例来源（是否需要实例、从哪来）/ 约束规则（有无互斥、数量限制等业务规则）；
3. 最后给出一行行动引导：若缺口多，建议优先补充哪 1~2 项；若基本足够，回复以「可以生成」开头并简述准备建模的范围。
要求：中文、简洁（200 字内）、不要输出 JSON。`
)

const SpecSchemaHint = `{
  "type": "object",
  "required": ["name", "concepts", "relations", "instances"],
  "properties": {
    "name": {"type": "string"},
    "description": {"type": "string"},
    "concepts": {"type": "array", "items": {"type": "object", "required": ["name"], "properties": {
      "name": {"type": "string"}, "label": {"type": "string"}, "definition": {"type": "string"},
      "parents": {"type": "array", "items": {"type": "string"}}}}},
    "relations": {"type": "array", "items": {"type": "object", "required": ["name", "from", "to"], "properties": {
      "name": {"type": "string"}, "label": {"type": "string"}, "definition": {"type": "string"},
      "from": {"type": "string"}, "to": {"type": "string"}}}},
    "data_properties": {"type": "array", "items": {"type": "object", "required": ["name"], "properties": {
      "name": {"type": "string"}, "label": {"type": "string"}, "definition": {"type": "string"},
      "domain": {"type": "string"}, "range": {"type": "string"}}}},
    "instances": {"type": "array", "items": {"type": "object", "required": ["name", "concept"], "properties": {
      "name": {"type": "string"}, "concept": {"type": "string"},
      "attributes": {"type": "object"},
      "relations": {"type": "array", "items": {"type": "object", "required": ["rel", "target"], "properties": {
        "rel": {"type": "string"}, "target": {"type": "string"}}}}}}}
  }
}`

type Creator struct {
	PlatformURL string // 主平台地址（/api/ontology-llm/generate）
	HTTP        *http.Client
	MaxRounds   int
}

func New(platformURL string) *Creator {
	// REQ-271 定案：默认 300s（真机实测多轮会话单轮生成 220.3s，原 120s 硬超时必掐断致「生成草稿无输出」）；
	// ONTOCHAT_LLM_TIMEOUT 秒数可配。
	timeout := 300 * time.Second
	if v := os.Getenv("ONTOCHAT_LLM_TIMEOUT"); v != "" {
		if n, perr := strconv.Atoi(v); perr == nil && n > 0 {
			timeout = time.Duration(n) * time.Second
		}
	}
	return &Creator{PlatformURL: platformURL, HTTP: &http.Client{Timeout: timeout}, MaxRounds: 3}
}

// GenerateResult 生成-校验循环结果。
type GenerateResult struct {
	Spec        *pkgspec.Spec       `json:"spec"`
	Rounds      int                 `json:"rounds"`
	Usage       any                 `json:"usage,omitempty"`
	Quality     *qualitygate.Report `json:"quality,omitempty"` // REQ-171 P1：终稿质量报告（告警级命中不阻断但透出）
	QualityPass bool                `json:"quality_pass"`      // 错误级命中是否清零（false=已达轮数上限转人工）
}

// Draft 领域描述 → spec_json 草稿；校验失败把错误列表回喂模型修正。
// ctx 贯穿至平台代理 HTTP 调用（REQ-271：异步 job 取消依赖）；onRound 可选进度回调（轮次+阶段描述）。
func (c *Creator) Draft(ctx context.Context, description, extraHint string, onRound ...func(round int, msg string)) (*GenerateResult, error) {
	return c.DraftWithCQ(ctx, description, extraHint, nil, onRound...)
}

// DraftWithCQ REQ-248/G2：CQ 显式传入——并入 prompt 且**回写进草案 spec.CQ**（能力问题入资产可追溯）。
// 词表注入面见 DraftWithVocab（本入口保持零注入零破坏——OntoChat 旧调用路径经由它）。
func (c *Creator) DraftWithCQ(ctx context.Context, description, extraHint string, cqs []string, onRound ...func(round int, msg string)) (*GenerateResult, error) {
	return c.DraftWithVocab(ctx, description, extraHint, cqs, "", onRound...)
}

// DraftWithVocab REQ-543/M350：DraftWithCQ 扩展——额外注入仓内词表上下文段（vocabctx.Builder
// 组装：RepoList=AI 辅助创建的仓内清单+可复用词表提示；空串=整段不进 prompt，增强非依赖）。
// prompt 拼接单源仍在本包 buildPrompt（llmcreate.go:27 静态骨架的动态注入位），本方法只透传——
// llmcreate 不感知仓库（D-O26 可插拔：repo 感知面在 rest 装配层）。
func (c *Creator) DraftWithVocab(ctx context.Context, description, extraHint string, cqs []string, vocab string, onRound ...func(round int, msg string)) (*GenerateResult, error) {
	notify := func(round int, msg string) {
		for _, f := range onRound {
			if f != nil {
				f(round, msg)
			}
		}
	}
	if len(cqs) > 0 {
		var b strings.Builder
		b.WriteString(extraHint)
		b.WriteString("\n\n请重点让本体具备回答以下能力问题的潜力（据此补充概念/关系/属性建模）：")
		for i, q := range cqs {
			fmt.Fprintf(&b, "\n%d. %s", i+1, strings.TrimSpace(q))
		}
		extraHint = b.String()
	}
	prompt := buildPrompt(description, extraHint, nil, cqs, vocab)
	var usage any
	for round := 1; round <= c.MaxRounds; round++ {
		notify(round, fmt.Sprintf("第 %d/%d 轮：调用模型生成中", round, c.MaxRounds))
		draftRaw, u, err := c.callGenerate(ctx, prompt)
		if err != nil {
			return nil, err
		}
		if u != nil {
			usage = u
		}
		var sp pkgspec.Spec
		if err := json.Unmarshal([]byte(draftRaw), &sp); err != nil {
			// 结构坏：把解析错误回喂
			notify(round, fmt.Sprintf("第 %d 轮产出不是合法 spec_json，回喂重试", round))
			prompt = buildPrompt(description, extraHint, []string{"输出不是合法 spec_json: " + err.Error() + "。请只输出 JSON 本体，不要多余文本。"}, cqs, vocab)
			continue
		}
		errs := sp.Validate()
		if len(errs) == 0 {
			// REQ-171 P1：结构合法后过质量门禁——错误级命中回喂修复，告警级透出不阻断
			rep := qualitygate.Check(&sp, nil)
			if fix := rep.ErrorMessages(); len(fix) == 0 {
				notify(round, fmt.Sprintf("第 %d 轮通过结构校验与质量门禁", round))
				sp.CQ = append(sp.CQ, cqs...) // REQ-248：CQ 回写资产
				return &GenerateResult{Spec: &sp, Rounds: round, Usage: usage, Quality: rep, QualityPass: true}, nil
			} else if round == c.MaxRounds {
				return &GenerateResult{Spec: &sp, Rounds: round, Usage: usage, Quality: rep, QualityPass: false},
					fmt.Errorf("已达最大修正轮数，仍有 %d 处质量门禁错误级问题，草稿转人工确认（铁律：不静默放行）", len(fix))
			} else {
				// REQ-247/G4：warning 级命中也纳入回喂（拍板口径——提升草案质量，不设阈值不阻断）
				if warns := rep.WarningMessages(); len(warns) > 0 {
					fix = append(fix, warns...)
				}
				fix = append(fix, "（以上为质量门禁检查，请修正后重新输出完整 spec_json）")
				notify(round, fmt.Sprintf("第 %d 轮有 %d 处质量门禁问题，回喂重试", round, len(fix)))
				prompt = buildPrompt(description, extraHint, fix, cqs, vocab)
				continue
			}
		}
		if round == c.MaxRounds {
			sp.CQ = append(sp.CQ, cqs...)
			return &GenerateResult{Spec: &sp, Rounds: round, Usage: usage},
				fmt.Errorf("已达最大修正轮数，仍有 %d 处校验问题，草稿供预览参考", len(errs))
		}
		notify(round, fmt.Sprintf("第 %d 轮有 %d 处结构校验问题，回喂重试", round, len(errs)))
		msgs := make([]string, 0, len(errs))
		for _, e := range errs {
			msgs = append(msgs, e.Error())
		}
		prompt = buildPrompt(description, extraHint, msgs, cqs, vocab)
	}
	return nil, fmt.Errorf("生成循环异常退出")
}

// fewShotFor REQ-247/G4：按领域描述关键词挑选最相近种子本体的紧凑片段作 few-shot 范例
// （种子 5 份内置编译期；关键词命中失败返回空串——范例注入是增强不是依赖）。
// buildFewShot 生成范例段（截断防 prompt 膨胀；概念取前 4、关系取前 3）。
func buildFewShot(description string) string {
	pick := pickSeed(description)
	if pick == "" {
		return ""
	}
	raw, err := seed.ExampleRaw(strings.TrimSuffix(pick, ".json"))
	if err != nil {
		return ""
	}
	var sp pkgspec.Spec
	if json.Unmarshal(raw, &sp) != nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(FewShotHeaderPrompt)
	b.WriteString("\n```json\n{\"concepts\":[")
	for i, c := range sp.Concepts {
		if i >= 4 {
			break
		}
		if i > 0 {
			b.WriteString(",")
		}
		cb, _ := json.Marshal(c)
		b.Write(cb)
	}
	b.WriteString("],\"relations\":[")
	for i, r := range sp.Relations {
		if i >= 3 {
			break
		}
		if i > 0 {
			b.WriteString(",")
		}
		rb, _ := json.Marshal(r)
		b.Write(rb)
	}
	b.WriteString("]}\n```\n")
	return b.String()
}

// pickSeed 关键词匹配（领域描述包含种子主题词即命中；顺序即优先级）。
// REQ-271⑤ 顺修：删除 k8s 行——onto_k8s_ops.json 在 internal/seed/examples 从不存在，
// ExampleRaw 恒失败 → few-shot 对 k8s 域静默落空（死代码期未暴露，接线后成为静默 bug）。
func pickSeed(description string) string {
	d := strings.ToLower(description)
	type kv struct {
		keys []string
		file string
	}
	table := []kv{
		{[]string{"医学", "疾病", "症状", "药物", "临床"}, "med_common.json"},
		{[]string{"基因", "蛋白", "转录", "生物", "细胞"}, "gene_core.json"},
		{[]string{"软件", "缺陷", "bug", "项目", "迭代", "测试"}, "defects.json"},
		{[]string{"组织", "人员", "部门", "员工", "公司"}, "orgs.json"},
		{[]string{"设备", "故障", "运维", "工单"}, "failure.json"},
	}
	for _, e := range table {
		for _, k := range e.keys {
			if strings.Contains(d, k) {
				return e.file
			}
		}
	}
	return ""
}

// buildPrompt 生成 prompt 单源组装（静态骨架+few-shot+词表上下文+领域描述+补充要求+回喂错误）。
// vocab REQ-543/M350：仓内词表上下文段（vocabctx.Builder 组装传入；空串=整段缺席——增强非依赖，
// few-shot 无命中同口径）。
func buildPrompt(description, extraHint string, fixErrors []string, cqs []string, vocab string) string {
	var b strings.Builder
	b.WriteString(SpecRolePrompt)
	b.WriteString(SpecSchemaHint)
	b.WriteString(SpecRulesPrompt)
	// REQ-271⑤：few-shot 种子范例接线（M70 死代码转正——按领域关键词注入最相近种子的紧凑片段）
	if fs := buildFewShot(description); fs != "" {
		b.WriteString(fs)
	}
	// REQ-543/M350：仓内词表上下文注入位（数据段 vocabctx 组装、拼接单源在本函数）
	if vocab != "" {
		b.WriteString("\n\n")
		b.WriteString(vocab)
	}
	b.WriteString("\n\n领域描述：\n")
	b.WriteString(description)
	if extraHint != "" {
		b.WriteString("\n\n补充要求：\n" + extraHint)
	}
	if len(fixErrors) > 0 {
		b.WriteString("\n\n上一稿存在以下校验错误，请修正后重新输出完整 spec_json：\n")
		for _, e := range fixErrors {
			b.WriteString("- " + e + "\n")
		}
	}
	return b.String()
}

// RawChat 自由文本对话（REQ-103 模式 A 补全轮归纳用）：同一平台代理，不做 schema 约束。
func (c *Creator) RawChat(ctx context.Context, prompt string) (reply string, usage any, err error) {
	body, _ := json.Marshal(map[string]any{"prompt": prompt, "schema": `{"type":"object","properties":{"reply":{"type":"string"}},"required":["reply"]}`})
	draft, usage, err := c.callProxy(ctx, body)
	if err != nil {
		return "", nil, err
	}
	// 期望 {"reply": "..."}；容忍模型直接输出纯文本
	var wrapped struct {
		Reply string `json:"reply"`
	}
	if json.Unmarshal([]byte(draft), &wrapped) == nil && strings.TrimSpace(wrapped.Reply) != "" {
		return wrapped.Reply, usage, nil
	}
	return draft, usage, nil
}

func (c *Creator) callGenerate(ctx context.Context, prompt string) (draft string, usage any, err error) {
	return c.Chat(ctx, prompt, SpecSchemaHint)
}

// Chat 结构化生成通用入口（REQ-272：CQ 抽取/后续 REQ-273 聚类、REQ-274 判定共用底座）——
// schema 参数化；返回模型输出的 JSON 字符串（调用方自行解析）与 usage；错误归一与 callGenerate 一致。
func (c *Creator) Chat(ctx context.Context, prompt, schema string) (draft string, usage any, err error) {
	body, _ := json.Marshal(map[string]any{"prompt": prompt, "schema": schema})
	return c.callProxy(ctx, body)
}

// callProxy 统一代理调用与响应归一（RawChat/Chat 共用）：非 2xx 按状态归一透出（REQ-209
// 顺修——原实现只认响应体 error 字段，401 准入 JSON 凑巧带 error 才可见，其余状态误报
// 「响应解析失败」）；错误体 error 字段优先，随后状态码兜底。
func (c *Creator) callProxy(ctx context.Context, body []byte) (draft string, usage any, err error) {
	resp, err := c.doGenerate(ctx, body)
	if err != nil {
		return "", nil, fmt.Errorf("调用主平台模型代理失败: %w", err)
	}
	defer resp.Body.Close()
	var res struct {
		DraftJSON string `json:"draft_json"`
		Usage     any    `json:"usage"`
		Error     string `json:"error"`
	}
	jerr := json.NewDecoder(resp.Body).Decode(&res)
	if resp.StatusCode != http.StatusOK {
		if res.Error != "" {
			return "", nil, fmt.Errorf("主平台模型代理错误（HTTP %d）: %s", resp.StatusCode, res.Error)
		}
		return "", nil, fmt.Errorf("主平台模型代理错误（HTTP %s）", resp.Status)
	}
	if jerr != nil {
		return "", nil, fmt.Errorf("主平台响应解析失败: %w", jerr)
	}
	if res.Error != "" {
		return "", nil, fmt.Errorf("主平台模型代理错误: %s", res.Error)
	}
	return res.DraftJSON, res.Usage, nil
}

// doGenerate 统一 POST（ctx 贯穿：异步 job 取消 / 请求断连即时中止上游调用，REQ-271）；
// 凭证经 platformtoken.Attach 附加（REQ-209：启用 PLATFORM_TOKEN 的部署非回环调用须持凭证）。
func (c *Creator) doGenerate(ctx context.Context, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(c.PlatformURL, "/")+"/api/ontology-llm/generate", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.HTTP.Do(platformtoken.Attach(req))
}
