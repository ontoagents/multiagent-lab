// REQ-664-8a62 LLM Wiki 工程化收口单测：收敛检查/空文档过滤/检索阈值/聚合分批/
// 重名消歧/summary 增量落库与中断续建——mock LLM 注入（零网络），与 wiki_test.go 同包互补。
package kb

import (
	"context"
	"strings"
	"testing"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// wikiFixedLLM 固定桩：summary 调用返回标准摘要 JSON，聚合调用返回两有效页+一脏页。
func wikiFixedLLM(calls *int) WikiLLMFunc {
	return func(ctx context.Context, connID, prompt, schemaJSON string) (string, error) {
		*calls++
		if strings.Contains(prompt, "wiki 编纂器。阅读下面这份文档") {
			return `{"summary":"文档摘要内容","entities":["编排引擎"],"concepts":["调度"]}`, nil
		}
		return `{"pages":[{"type":"entity","title":"编排引擎","content":"跨文档实体页","docs":["文档一","文档二"]},{"type":"synthesis","title":"综合","content":"全库综合页","docs":[]},{"type":"bogus","title":"脏页","content":"x","docs":[]}]}`, nil
	}
}

func mustWikiPages(t *testing.T, st *store.Store, kbID string) []*store.WikiPage {
	t.Helper()
	pages, err := st.ListWikiPages(kbID)
	if err != nil {
		t.Fatalf("list pages: %v", err)
	}
	return pages
}

func TestWikiBuildConvergesAfterDocDelete(t *testing.T) {
	svc, st := newWikiTestService(t)
	row, err := st.CreateKnowledgeBase(&store.KnowledgeBase{Name: "收敛库", Mode: "wiki"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	d1 := seedWikiDoc(t, st, row.ID, "文档甲", strings.Repeat("Kubernetes 编排引擎负责调度智能体工作负载。", 20))
	seedWikiDoc(t, st, row.ID, "文档乙", strings.Repeat("大模型推理会消耗 Token，成本与上下文长度相关。", 20))

	svc.SetWikiLLM(wikiFixedLLM(new(int)))
	if _, err := svc.WikiBuild(context.Background(), row.ID, ""); err != nil {
		t.Fatalf("build: %v", err)
	}

	// 删文档甲（服务层：summary 页随删，index [[互链]] 仍残留其引用）
	if err := svc.DeleteDoc(context.Background(), row.ID, d1.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	// 零变更但引用未收敛：照走聚合重算（1 次聚合批调用），页面收敛为现存文档
	info2, err := svc.WikiBuild(context.Background(), row.ID, "")
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if info2.LLMCalls != 1 {
		t.Fatalf("期望仅 1 次聚合批调用，得 %d", info2.LLMCalls)
	}
	foundWarn := false
	for _, w := range info2.Warnings {
		if strings.Contains(w, "收敛") {
			foundWarn = true
		}
	}
	if !foundWarn {
		t.Fatalf("期望收敛 warning: %+v", info2.Warnings)
	}
	if info2.Pages != 4 { // 1 summary + 2 聚合 + index
		t.Fatalf("收敛后期望 4 页，得 %d", info2.Pages)
	}
	pages := mustWikiPages(t, st, row.ID)
	alive := map[string]bool{}
	for _, c := range mustChunks(t, st, row.ID) {
		alive[c.ID] = true
	}
	for _, p := range pages {
		if p.Title == "文档甲" {
			t.Fatalf("已删文档 summary 页应被收敛移除")
		}
		if p.PageType == "index" && strings.Contains(p.ContentMD, "文档甲") {
			t.Fatalf("index 不应再引用已删文档: %s", p.ContentMD)
		}
		for _, id := range p.Sources {
			if !alive[id] {
				t.Fatalf("页面 %s 溯源含死 chunk", p.Title)
			}
		}
	}
}

func mustChunks(t *testing.T, st *store.Store, kbID string) []*store.KnowledgeChunk {
	t.Helper()
	chunks, err := st.ListKnowledgeChunksByKB(kbID)
	if err != nil {
		t.Fatalf("list chunks: %v", err)
	}
	return chunks
}

func TestWikiBuildSkipsUnreadyDocs(t *testing.T) {
	svc, st := newWikiTestService(t)
	row, _ := st.CreateKnowledgeBase(&store.KnowledgeBase{Name: "过滤库", Mode: "wiki"})
	seedWikiDoc(t, st, row.ID, "正常文档", strings.Repeat("正常内容。", 50))
	if _, err := st.CreateKnowledgeDoc(&store.KnowledgeDoc{KBID: row.ID, Title: "坏文档", Status: "failed"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	mid, _ := st.CreateKnowledgeDoc(&store.KnowledgeDoc{KBID: row.ID, Title: "半截文档", Status: "indexing"})
	if err := st.InsertKnowledgeChunks([]*store.KnowledgeChunk{{ID: store.NewID(), KBID: row.ID, DocID: mid.ID, Seq: 0, Content: "半截内容", StoreBackend: "none"}}); err != nil {
		t.Fatalf("insert: %v", err)
	}

	svc.SetWikiLLM(wikiFixedLLM(new(int)))
	info, err := svc.WikiBuild(context.Background(), row.ID, "")
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if info.LLMCalls != 2 { // 仅正常文档：1 summary + 1 聚合批
		t.Fatalf("未就绪文档不应消耗 LLM 调用，得 %d", info.LLMCalls)
	}
	warns := strings.Join(info.Warnings, "；")
	if !strings.Contains(warns, "坏文档") || !strings.Contains(warns, "半截文档") {
		t.Fatalf("期望过滤 warning: %v", info.Warnings)
	}
	for _, p := range mustWikiPages(t, st, row.ID) {
		if p.Title == "坏文档" || p.Title == "半截文档" {
			t.Fatalf("未就绪文档不应有 summary 页: %s", p.Title)
		}
	}
}

func TestWikiArmMinScore(t *testing.T) {
	svc, st := newWikiTestService(t)
	row, _ := st.CreateKnowledgeBase(&store.KnowledgeBase{Name: "阈值库", Mode: "wiki"})
	d := seedWikiDoc(t, st, row.ID, "源文档", "Qdrant 是向量数据库。")
	chunks, _ := st.ListKnowledgeChunksByDoc(d.ID)
	if err := st.ReplaceWikiPages(row.ID, []*store.WikiPage{
		{PageType: "index", Title: "目录", ContentMD: "# 目录"},
		{PageType: "entity", Title: "Qdrant", ContentMD: "Qdrant：开源向量数据库，支撑语义检索。", Sources: []string{chunks[0].ID}},
		{PageType: "concept", Title: "检索", ContentMD: "检索相关概念。"},
	}); err != nil {
		t.Fatalf("replace: %v", err)
	}
	k, _ := st.GetKnowledgeBase(row.ID)
	all, err := svc.wikiArm(k, "Qdrant 数据库 检索", 4, 0)
	if err != nil || len(all) < 2 {
		t.Fatalf("无阈值期望至少 2 命中: %v %d", err, len(all))
	}
	strong, err := svc.wikiArm(k, "Qdrant 数据库 检索", 4, 0.5)
	if err != nil {
		t.Fatalf("wikiArm: %v", err)
	}
	if len(strong) >= len(all) {
		t.Fatalf("高阈值应过滤弱命中: all=%d strong=%d", len(all), len(strong))
	}
	if !strings.Contains(strong[0].Doc, "Qdrant") {
		t.Fatalf("强命中应为 Qdrant 页: %s", strong[0].Doc)
	}
}

func TestWikiAggBatching(t *testing.T) {
	svc, st := newWikiTestService(t)
	row, _ := st.CreateKnowledgeBase(&store.KnowledgeBase{Name: "分批库", Mode: "wiki"})
	seedWikiDoc(t, st, row.ID, "文档一", strings.Repeat("Kubernetes 编排。", 30))
	seedWikiDoc(t, st, row.ID, "文档二", strings.Repeat("大模型推理。", 30))
	long := strings.Repeat("摘要正文", 1800) // 7200 rune/份，两份 > 12000 → 2 批
	aggPrompts := 0
	svc.SetWikiLLM(func(ctx context.Context, connID, prompt, schemaJSON string) (string, error) {
		if strings.Contains(prompt, "阅读下面这份文档") {
			return `{"summary":"` + long + `","entities":["实体"],"concepts":["概念"]}`, nil
		}
		aggPrompts++
		return `{"pages":[{"type":"entity","title":"实体页","content":"跨批重名页","docs":["文档一"]}]}`, nil
	})
	info, err := svc.WikiBuild(context.Background(), row.ID, "")
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if info.LLMCalls != 4 { // 2 summary + 2 聚合批
		t.Fatalf("期望 4 次（2 summary+2 聚合批），得 %d", info.LLMCalls)
	}
	if aggPrompts != 2 {
		t.Fatalf("聚合应分 2 批，得 %d", aggPrompts)
	}
	if info.Pages != 4 { // 2 summary + 跨批重名去重后 1 entity + index
		t.Fatalf("跨批重名去重后期望 4 页，得 %d", info.Pages)
	}
}

func TestWikiBuildDuplicateTitles(t *testing.T) {
	svc, st := newWikiTestService(t)
	row, _ := st.CreateKnowledgeBase(&store.KnowledgeBase{Name: "重名库", Mode: "wiki"})
	d1 := seedWikiDoc(t, st, row.ID, "同名文档", strings.Repeat("第一份内容。", 30))
	seedWikiDoc(t, st, row.ID, "同名文档", strings.Repeat("第二份内容。", 30))
	svc.SetWikiLLM(func(ctx context.Context, connID, prompt, schemaJSON string) (string, error) {
		if strings.Contains(prompt, "阅读下面这份文档") {
			return `{"summary":"摘要","entities":["实体"],"concepts":["概念"]}`, nil
		}
		return `{"pages":[{"type":"entity","title":"同名实体","content":"实体页","docs":["同名文档"]}]}`, nil
	})
	info, err := svc.WikiBuild(context.Background(), row.ID, "")
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	warns := strings.Join(info.Warnings, "；")
	if !strings.Contains(warns, "同名文档") {
		t.Fatalf("期望重名 warning: %v", info.Warnings)
	}
	if info.LLMCalls != 2 || info.Pages != 3 { // 首份 1 summary+1 聚合批；1 summary+1 entity+index
		t.Fatalf("重名首份生效期望 calls=2 pages=3，得 calls=%d pages=%d", info.LLMCalls, info.Pages)
	}
	chunks1, _ := st.ListKnowledgeChunksByDoc(d1.ID)
	for _, p := range mustWikiPages(t, st, row.ID) {
		if p.PageType == "entity" && len(p.Sources) != len(chunks1) {
			t.Fatalf("聚合溯源应只含首份文档 chunk（%d），得 %d", len(chunks1), len(p.Sources))
		}
	}
}

func TestWikiBuildResumesAfterInterruptedRebuild(t *testing.T) {
	svc, st := newWikiTestService(t)
	row, _ := st.CreateKnowledgeBase(&store.KnowledgeBase{Name: "续建库", Mode: "wiki"})
	seedWikiDoc(t, st, row.ID, "文档一", strings.Repeat("Kubernetes 编排。", 30))
	seedWikiDoc(t, st, row.ID, "文档二", strings.Repeat("大模型推理。", 30))
	calls := new(int)
	svc.SetWikiLLM(wikiFixedLLM(calls))
	if _, err := svc.WikiBuild(context.Background(), row.ID, ""); err != nil {
		t.Fatalf("build: %v", err)
	}
	*calls = 0
	// 模拟上次重建在聚合阶段中断：summary 增量落库（rowid 反超 index），文档零变更
	chunks := mustChunks(t, st, row.ID)
	if err := st.UpsertWikiSummaryPage(row.ID, &store.WikiPage{PageType: "summary", Title: "文档一", ContentMD: "文档摘要内容", Sources: []string{chunks[0].ID}}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	info2, err := svc.WikiBuild(context.Background(), row.ID, "")
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if info2.LLMCalls != 1 { // 摘要全跳过 + 1 聚合批
		t.Fatalf("中断续建期望仅 1 次聚合批，得 %d（calls=%d）", info2.LLMCalls, *calls)
	}
	if info2.SkippedDocs != 2 {
		t.Fatalf("摘要应全跳过，得 %d", info2.SkippedDocs)
	}
}

func TestUpsertWikiSummaryPageAndResumeSignal(t *testing.T) {
	_, st := newWikiTestService(t)
	row, _ := st.CreateKnowledgeBase(&store.KnowledgeBase{Name: "增量库", Mode: "wiki"})
	if err := st.ReplaceWikiPages(row.ID, []*store.WikiPage{
		{PageType: "summary", Title: "甲", ContentMD: "x"},
		{PageType: "index", Title: "目录", ContentMD: "y"},
	}); err != nil {
		t.Fatalf("replace: %v", err)
	}
	s0, i0, err := st.WikiResumeSignals(row.ID)
	if err != nil {
		t.Fatalf("signals: %v", err)
	}
	if i0 <= s0 {
		t.Fatalf("替换后 index rowid 应最大: summary=%d index=%d", s0, i0)
	}
	if err := st.UpsertWikiSummaryPage(row.ID, &store.WikiPage{PageType: "summary", Title: "甲", ContentMD: "x2"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	s1, i1, _ := st.WikiResumeSignals(row.ID)
	if s1 <= i1 {
		t.Fatalf("中断后 summary rowid 应反超 index: summary=%d index=%d", s1, i1)
	}
	pages := mustWikiPages(t, st, row.ID)
	n := 0
	for _, p := range pages {
		if p.PageType == "summary" && p.Title == "甲" {
			n++
			if p.ContentMD != "x2" {
				t.Fatalf("upsert 内容应更新，得 %q", p.ContentMD)
			}
		}
	}
	if n != 1 {
		t.Fatalf("同标题应仅 1 行，得 %d", n)
	}
}

func TestWikiPagesConverged(t *testing.T) {
	svc, st := newWikiTestService(t)
	row, _ := st.CreateKnowledgeBase(&store.KnowledgeBase{Name: "检查库", Mode: "wiki"})
	mkPages := func(sources []string, indexMD string, summaryTitle string) []*store.WikiPage {
		return []*store.WikiPage{
			{PageType: "summary", Title: summaryTitle, ContentMD: "x", Sources: sources},
			{PageType: "entity", Title: "乙", ContentMD: "y"},
			{PageType: "index", Title: "目录", ContentMD: indexMD},
		}
	}
	live := map[string]bool{"c1": true}
	valid := map[string]bool{"甲": true}
	goodIndex := "# 目录\n\n## 文档摘要\n- [[甲]]\n\n## 实体\n- [[乙]]"
	// 对齐：零残留 → 收敛
	if err := st.ReplaceWikiPages(row.ID, mkPages([]string{"c1"}, goodIndex, "甲")); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if !svc.wikiPagesConverged(row.ID, mustWikiPages(t, st, row.ID), live, valid) {
		t.Fatalf("对齐页面应判收敛")
	}
	// ①死 chunk 溯源
	if err := st.ReplaceWikiPages(row.ID, mkPages([]string{"c1", "dead"}, goodIndex, "甲")); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if svc.wikiPagesConverged(row.ID, mustWikiPages(t, st, row.ID), live, valid) {
		t.Fatalf("死 chunk 溯源应判未收敛")
	}
	// ②summary 指向已失效文档
	if err := st.ReplaceWikiPages(row.ID, mkPages([]string{"c1"}, goodIndex, "幽灵文档")); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if svc.wikiPagesConverged(row.ID, mustWikiPages(t, st, row.ID), live, valid) {
		t.Fatalf("失效文档 summary 应判未收敛")
	}
	// ③index 引用不存在的页面
	if err := st.ReplaceWikiPages(row.ID, mkPages([]string{"c1"}, "# 目录\n\n- [[不存在的页]]", "甲")); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if svc.wikiPagesConverged(row.ID, mustWikiPages(t, st, row.ID), live, valid) {
		t.Fatalf("index 悬空 [[互链]] 应判未收敛")
	}
	// 空页面清单：未建过/被清空 → 未收敛
	if svc.wikiPagesConverged(row.ID, nil, live, valid) {
		t.Fatalf("空页面应判未收敛")
	}
}
