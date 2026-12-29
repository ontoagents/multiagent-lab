package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"fmt"
	"strings"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/chat"
	"github.com/ontoagents/ontoagents/backend/internal/kb"
	"github.com/ontoagents/ontoagents/backend/internal/ontobuild"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// ---- Knowledge Base（M6，方案 §450）----

type kbServer struct{ s *Server }

func (s *Server) kb() kbServer { return kbServer{s} }

func (s *Server) listKB(w http.ResponseWriter, r *http.Request) {
	kbs, err := s.Store.ListKnowledgeBases()
	if err != nil {
		writeErr(w, err)
		return
	}
	if kbs == nil {
		kbs = []*store.KnowledgeBase{}
	}
	// REQ-451：平台官方库标注（chat.PlatformKBName 单源判定——前端「官方·平台知识」徽标）。
	// REQ-667-fef4：内置 wiki 库标注（kb.SeedHandbookWikiName 单源判定——前端「内置」徽标）。
	for _, k := range kbs {
		k.Official = k.Name == chat.PlatformKBName
		k.BuiltInWiki = k.Name == kb.SeedHandbookWikiName
	}
	writeJSON(w, http.StatusOK, kbs)
}

// seedWikiSync POST /api/kb/seed/sync：内置 wiki 库手动对账（REQ-667-fef4——启动自动对账的
// 人工触发面；mtime 幂等，重复调用零副作用；wiki 库 chunksOnly 导入零 embedding 依赖）。
func (s *Server) seedWikiSync(w http.ResponseWriter, r *http.Request) {
	res, err := s.KB.SyncHandbookWiki(r.Context(), s.KnowledgeRoot)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) createKB(w http.ResponseWriter, r *http.Request) {
	var k store.KnowledgeBase
	if err := decodeJSON(r, &k); err != nil {
		writeErr(w, err)
		return
	}
	created, err := s.Store.CreateKnowledgeBase(&k)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) getKB(w http.ResponseWriter, r *http.Request) {
	k, err := s.Store.GetKnowledgeBase(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, k)
}

func (s *Server) updateKB(w http.ResponseWriter, r *http.Request) {
	var k store.KnowledgeBase
	if err := decodeJSON(r, &k); err != nil {
		writeErr(w, err)
		return
	}
	k.ID = r.PathValue("id")
	updated, err := s.Store.UpdateKnowledgeBase(&k)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) deleteKB(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.KB.DeleteKB(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": id})
}

func (s *Server) listKBDocs(w http.ResponseWriter, r *http.Request) {
	docs, err := s.Store.ListKnowledgeDocs(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if docs == nil {
		docs = []*store.KnowledgeDoc{}
	}
	writeJSON(w, http.StatusOK, docs)
}

// MaxKBImportBytes 单文档导入文本上限（REQ-413②/M209：10MB 文本≈500 万汉字量级——
// 常规长文充裕，超大语料应走拆分导入；var 便于单测缩限）。
var MaxKBImportBytes = 10 << 20

// importKBDoc 粘贴文本导入并同步索引（§341 流程：切分→embed→upsert→状态回写）。
// REQ-439：增 content_b64 二进制通道——PDF/DOCX 等富格式经 base64 无损传输
//（file.text() 读二进制必失真 U+FFFD；前端 arrayBuffer→分块 btoa），
// 解码后按 filename 分发文本层抽取（REQ-414/M210 richtext.go）。
func (s *Server) importKBDoc(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title    string `json:"title"`
		Content  string `json:"content"`
		Filename string `json:"filename"` // REQ-414/M210：富格式分发（.pdf/.docx 后缀判定）
		ContentB64 string `json:"content_b64"` // REQ-439：二进制安全通道（与 content 二选一；优先于 content）
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(in.Content) == "" && in.ContentB64 == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "content is required"})
		return
	}
	content := in.Content
	if len(content) > MaxKBImportBytes {
		// REQ-413②/M209：大文档导入护栏——超限即 400 引导拆分（抽取/切分/embed 前置拦截，
		// 防单请求打满内存与 embedding 预算；进度式/分块导入维持池内）
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("文档过大（%.1f MB > 上限 %d MB）——请拆分后分批导入（护栏 REQ-413；进度式导入维持池内）", float64(len(content))/(1<<20), MaxKBImportBytes>>(20)),
		})
		return
	}
	// REQ-439：二进制通道优先——base64 解码（原始字节计护栏）→按 filename 分发抽取或按 UTF-8 文本直用
	if in.ContentB64 != "" {
		raw, berr := base64.StdEncoding.DecodeString(in.ContentB64)
		if berr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "content_b64 不是合法 base64: " + berr.Error()})
			return
		}
		if len(raw) > MaxKBImportBytes {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": fmt.Sprintf("文档过大（%.1f MB > 上限 %d MB）——请拆分后分批导入（护栏 REQ-413；进度式导入维持池内）", float64(len(raw))/(1<<20), MaxKBImportBytes>>(20)),
			})
			return
		}
		lf := strings.ToLower(in.Filename)
		if strings.HasSuffix(lf, ".pdf") || strings.HasSuffix(lf, ".docx") {
			text, xerr := kb.ExtractText(in.Filename, raw)
			if xerr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "富格式文本层抽取失败: " + xerr.Error()})
				return
			}
			content = text
		} else {
			content = string(raw) // 文本文件走 b64 通道时等价于 content（无损 UTF-8）
		}
	} else if in.Filename != "" {
		// REQ-414/M210：文本路径富格式分发（历史形态保留——b64 通道为正路，此处兜底 curl 文本直传）
		lf := strings.ToLower(in.Filename)
		if strings.HasSuffix(lf, ".pdf") || strings.HasSuffix(lf, ".docx") {
			text, xerr := kb.ExtractText(in.Filename, []byte(in.Content))
			if xerr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "富格式文本层抽取失败: " + xerr.Error()})
				return
			}
			content = text
		}
	}
	if strings.TrimSpace(content) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "抽取后文本为空（扫描件/图片型 PDF 不支持——OCR 维持池内）"})
		return
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = truncateTitle(content)
	}
	// REQ-440/KB-8③：落库即返回（status=indexing），embedding/KG 抽取后台队列完成——
	// 治大文档导入同步阻塞；前端轮询 docs 列表至稳定（KG 结果经 graphrag_json 落库回显）。
	doc, err := s.KB.ImportAsync(r.Context(), r.PathValue("id"), title, content)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, doc)
}

func (s *Server) deleteKBDoc(w http.ResponseWriter, r *http.Request) {
	kbID, docID := r.PathValue("id"), r.PathValue("did")
	if err := s.KB.DeleteDoc(r.Context(), kbID, docID); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": docID})
}

func (s *Server) reindexKBDoc(w http.ResponseWriter, r *http.Request) {
	// REQ-440：置 indexing 即返回，清旧/重索/重抽 KG 后台完成
	doc, err := s.KB.ReindexAsync(r.Context(), r.PathValue("id"), r.PathValue("did"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, doc)
}

// previewKBSearch 检索试运行（§490：TopK/得分回显；M14 ④：按 KB mode 走 GraphRAG/向量，降级标注）。
func (s *Server) previewKBSearch(w http.ResponseWriter, r *http.Request) {
	k, err := s.Store.GetKnowledgeBase(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Query    string   `json:"query"`
		TopK     int      `json:"top_k"`
		MinScore *float64 `json:"min_score"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(in.Query) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "query is required"})
		return
	}
	minScore := k.MinScore
	if in.MinScore != nil {
		minScore = *in.MinScore
	}
	hits, mode, degraded, err := s.KB.GraphragQueryWithFallback(r.Context(), k, in.Query, in.TopK, minScore)
	if err != nil {
		writeErr(w, err)
		return
	}
	if hits == nil {
		hits = []kb.RetrievalHit{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"kb_id": k.ID, "mode": mode, "hits": hits, "degraded": degraded})
}

// graphragSearchKB GraphRAG 子模块直查（M14 ③ 建制；D-O15 起自研：向量命中 → KG 一跳扩展）。
// M16/REQ-128 增参：entity（实体聚焦，跳过向量命中）、hops（1~2）、relation_types（类型过滤），
// 返回附命中路径上的 entities/relationships/claims 明细（claims 带 chunk 溯源 doc/seq）。
// KG 未就绪/无命中时 200 + degraded:true（M14 ⑥ 非阻断降级语义保留，供 UI 友好提示）。
func (s *Server) graphragSearchKB(w http.ResponseWriter, r *http.Request) {
	k, err := s.Store.GetKnowledgeBase(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Query      string   `json:"query"`
		MaxResults int      `json:"max_results"`
		Entity     string   `json:"entity"`
		Hops       int      `json:"hops"`
		RelTypes   []string `json:"relation_types"`
		Rank       string   `json:"rank"` // KB-4③/M287 只增参数：空|ppr（默认图感知）|hops（常数对照）
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(in.Query) == "" && strings.TrimSpace(in.Entity) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "query 或 entity 至少提供一个"})
		return
	}
	detail, mode, degraded, err := s.KB.GraphragQueryWithFallbackDetail(r.Context(), k, in.Query, in.MaxResults, 0, kb.GraphragOpts{
		Entity: in.Entity, Hops: in.Hops, RelTypes: in.RelTypes, MaxResults: in.MaxResults, Rank: in.Rank,
	})
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"kb_id": k.ID, "mode": mode, "degraded": true,
			"error": "KG 无命中，已按向量检索口径降级（该库可先导入文档或重建 KG）: " + err.Error(),
			"hits":  []kb.RetrievalHit{},
		})
		return
	}
	if detail == nil {
		detail = &kb.GraphragDetail{}
	}
	if detail.Hits == nil {
		detail.Hits = []kb.RetrievalHit{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"kb_id": k.ID, "mode": mode, "degraded": degraded,
		"hits": detail.Hits, "entities": detail.Entities,
		"relationships": detail.Relationships, "claims": detail.Claims,
	})
}

func truncateTitle(s string) string {
	rs := []rune(strings.TrimSpace(s))
	if len(rs) > 30 {
		rs = rs[:30]
	}
	return string(rs)
}

// ---- O13（D-O14/REQ-108）：由知识库构建本体——构建栏第六路径 4 端点 ----
// 路由用「方法 + 精确路径」注册在反代前缀（/api/ontologies*）之上，
// ServeMux 最长优先匹配会选中这里的精确模式，构建平面零侵入（04 §3.7）。
// D-O15 注：/api/semantica/chunks-to-kg 已随「去-semantica 化」退役 → POST /api/kg/{id}/rebuild。

// selectableForOntologyBuild GET /api/kbs/selectable-for-ontology-build
// KB 选择器：mode 徽标 + chunk 数 / KG 实体关系数预览。
func (s *Server) selectableForOntologyBuild(w http.ResponseWriter, r *http.Request) {
	items, err := s.OntoBuild.SelectableKBs()
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

// buildFromKB POST /api/ontologies/build-from-kb
// {kb_id, strategy: chunk-llm|kg-direct|hybrid, cq_mode: auto|custom|skip, custom_cqs?, conn_id?}
// → {spec_json, validation_report, cqs, rounds, ...}（草稿预览用；入库走构建平面 POST /api/ontologies + PUT spec）。

// buildFromStructured M-O14 P2⑤（REQ-171 P2/23 号 §7.1 借鉴）：结构化数据→本体骨架映射推导。
// 规则推导（首列→实例名/主概念，余列→属性+类型推断）+ 可选目标本体概念命中标注；
// 关系推导不做规则臆断（诚实注记指向 REQ-82 LLM 加工）。返回映射报告与草稿骨架，不入库。
func (s *Server) buildFromStructured(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Filename         string   `json:"filename"`
		Content          string   `json:"content"`
		TargetOntologyID string   `json:"target_ontology_id,omitempty"`
		Mode             string   `json:"mode,omitempty"`              // REQ-256：instance（默认）| template（概念层级批量生成）
		HierarchyColumns []string `json:"hierarchy_columns,omitempty"` // REQ-256：显式层级列（按序=粗→细）
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(in.Content) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "content 必填（CSV/JSON 文本）"})
		return
	}
	var targets [][2]string
	if in.TargetOntologyID != "" && s.Ontology != nil {
		// 经构建平面反代拉目标本体 spec（概念名/标签用于命中标注；不可达静默降级为无标注，推导仍可用）
		req2, _ := http.NewRequest(http.MethodGet, "/api/ontologies/"+in.TargetOntologyID+"/spec", nil)
		rec := httptest.NewRecorder()
		s.Ontology.BuildProxy().ServeHTTP(rec, req2)
		if rec.Code == 200 {
			var sp struct {
				Concepts []struct {
					Name  string `json:"name"`
					Label string `json:"label"`
				} `json:"concepts"`
			}
			if json.Unmarshal(rec.Body.Bytes(), &sp) == nil {
				for _, c := range sp.Concepts {
					targets = append(targets, [2]string{c.Name, c.Label})
				}
			}
		}
	}
	d, err := ontobuild.InferStructuredDraftMode(in.Filename, in.Content, ontobuild.InferStructuredDraftOpts{Mode: in.Mode, HierarchyColumns: in.HierarchyColumns, TargetConcepts: targets})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	// REQ-267/M76：草稿统一经构建平面 quality/check 快评（save=false 零副作用；降级仅注记不阻断）
	d.Quality = s.OntoBuild.QualitySnapshot(d.Draft)
	if d.Quality.Degraded {
		d.Notes = append(d.Notes, "统一质量快评不可达（构建平面离线），草稿仅本地结构校验兜底")
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) buildFromKB(w http.ResponseWriter, r *http.Request) {
	var in struct {
		KBID      string   `json:"kb_id"`
		Strategy  string   `json:"strategy"`
		CQMode    string   `json:"cq_mode"`
		CustomCQs []string `json:"custom_cqs"`
		ConnID    string   `json:"conn_id"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(in.KBID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "kb_id is required"})
		return
	}
	if in.CQMode == "custom" && len(in.CustomCQs) == 0 { // 与 REQ-90 自定义模式一致：选了自定义必须给问题
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cq_mode=custom 需提供 custom_cqs（每行一个问题）"})
		return
	}
	res, err := s.OntoBuild.BuildFromKB(r.Context(), in.KBID, in.Strategy, in.CQMode, in.CustomCQs, in.ConnID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// chunksToKG POST /api/kg/{id}/rebuild（D-O15 改挂自研 KG；原 /api/semantica/chunks-to-kg 退役）。
// 显式重建该 KB 的自存 KG（graphrag 模式导入时已自动；此处供重建/强制刷新场景）。
func (s *Server) kgRebuild(w http.ResponseWriter, r *http.Request) {
	kbID := r.PathValue("kbID")
	if _, err := s.Store.GetKnowledgeBase(kbID); err != nil {
		writeErr(w, err)
		return
	}
	// KB-8②/M288：默认异步（202+job_id，进度经 rebuild-jobs 列表轮询）；?sync=1 保留同步形态
	//（小库/调试；大库同步重建阻塞数分钟系原病灶）。
	if r.URL.Query().Get("sync") != "1" && s.KB != nil {
		job, err := s.KB.EnqueueRebuild(kbID, "kg", func(ctx context.Context) (map[string]any, error) {
			info, n, err := s.OntoBuild.ChunksToKG(ctx, kbID)
			if err != nil {
				return nil, err
			}
			return map[string]any{"kb_id": kbID, "chunks": n, "graphrag": info}, nil
		})
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": job.ID, "kind": "kg", "status": "running"})
		return
	}
	info, n, err := s.OntoBuild.ChunksToKG(r.Context(), kbID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"kb_id": kbID, "chunks": n, "graphrag": info})
}

// kbRebuildJobs GET /api/kb/{id}/rebuild-jobs：库级重建任务列表（KB-8② 进度轮询面）。
func (s *Server) kbRebuildJobs(w http.ResponseWriter, r *http.Request) {
	kbID := r.PathValue("id")
	jobs, err := s.Store.ListKBRebuildJobs(kbID, 20)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}

// kbRebuildJob GET /api/kb/{id}/rebuild-jobs/{jid}：单任务详情（含结果 JSON 终态取回）。
func (s *Server) kbRebuildJob(w http.ResponseWriter, r *http.Request) {
	job, err := s.Store.GetKBRebuildJob(r.PathValue("jid"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if job.KBID != r.PathValue("id") {
		writeErr(w, store.ErrNotFound)
		return
	}
	out := map[string]any{"id": job.ID, "kb_id": job.KBID, "kind": job.Kind, "status": job.Status, "error": job.Error, "created_at": job.CreatedAt, "updated_at": job.UpdatedAt}
	if job.ResultJSON != "" {
		var res any
		if json.Unmarshal([]byte(job.ResultJSON), &res) == nil {
			out["result"] = res
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// kgToSpecJSON POST /api/ontologies/kg-to-spec-json
// {kb_id} → 读自存 KG 做薄映射（entity→Concept / relation→Relation / HAS→具有），
// 不做语义抽取（04 §3.7 <300 行约定）；策略 B 的独立入口（策略 C 走 build-from-kb）。
func (s *Server) kgToSpecJSON(w http.ResponseWriter, r *http.Request) {
	var in struct {
		KBID string `json:"kb_id"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(in.KBID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "kb_id is required"})
		return
	}
	k, err := s.Store.GetKnowledgeBase(in.KBID)
	if err != nil {
		writeErr(w, err)
		return
	}
	kg, err := s.OntoBuild.KB.GraphragKG(r.Context(), in.KBID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "KG 读取失败（自存表异常）: " + err.Error()})
		return
	}
	if len(kg.Entities) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "该知识库尚无 KG（可先 POST /api/kg/" + in.KBID + "/rebuild 构建）"})
		return
	}
	spec := ontobuild.MapKGToSpec(kg, k.Name)
	writeJSON(w, http.StatusOK, map[string]any{
		"kb_id": in.KBID, "method": kg.Method, "kg_entities": len(kg.Entities), "kg_relationships": len(kg.Relationships),
		"spec_json": spec, "validation_report": ontobuild.ValidateBuildSpec(spec),
		"quality": s.OntoBuild.QualitySnapshot(spec), // REQ-267/M76：统一 qualitygate 快评（含 degraded 标注）
	})
}

var _ = json.Marshal

// buildflowTracePoster REQ-340 A2：kb-extract 构建管线段留痕 → 构建平面聚合口
// （POST /api/buildflow/traces）。fire-and-forget（2s 超时、失败静默）——留痕是观测件，
// 不阻断构建主链路；REQ-328 对账持久化在构建平面 Tracer 单点接管，三路径一处覆盖。
func buildflowTracePoster(base string) func(stage, note string, durationMS int64, errStr string) {
	return func(stage, note string, durationMS int64, errStr string) {
		status := "ok"
		if errStr != "" {
			status = "fail"
			if note != "" {
				note += "：" + errStr
			} else {
				note = errStr
			}
		}
		started := time.Now().UTC().Add(-time.Duration(durationMS) * time.Millisecond)
		body, err := json.Marshal([]map[string]any{{
			"pipeline": "kb-extract", "stage": stage, "status": status,
			"started_at":  started.Format(time.RFC3339Nano),
			"duration_ms": durationMS, "note": note,
		}})
		if err != nil {
			return
		}
		req, err := http.NewRequest(http.MethodPost, strings.TrimRight(base, "/")+"/api/buildflow/traces", bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			resp, err := (&http.Client{}).Do(req.WithContext(ctx))
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
	}
}

// kbDocContent REQ-523/M330（P05 溯源最后一跳）：KB 文档内容读取——chunk 按 seq 拼接全文，
// 供命中下钻模态（chat 召回卡/检索试运行命中卡 → 原文上下文）。KnowledgeDoc 无 content 列
// （原文仅在 chunk），按 chunk 聚合即单源；响应携 chunk 边界供前端 #seq 锚点定位。
func (s *Server) kbDocContent(w http.ResponseWriter, r *http.Request) {
	kbID := r.PathValue("id")
	docID := r.PathValue("did")
	if _, err := s.Store.GetKnowledgeBase(kbID); err != nil {
		writeErr(w, err)
		return
	}
	doc, err := s.Store.GetKnowledgeDoc(docID)
	if err != nil || doc == nil || doc.KBID != kbID {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "文档不存在或不属于该知识库"})
		return
	}
	chunks, err := s.Store.ListKnowledgeChunksByDoc(docID)
	if err != nil {
		writeErr(w, err)
		return
	}
	type chunkOut struct {
		Seq     int    `json:"seq"`
		Content string `json:"content"`
	}
	out := make([]chunkOut, 0, len(chunks))
	for _, ch := range chunks {
		out = append(out, chunkOut{Seq: ch.Seq, Content: ch.Content})
	}
	writeJSON(w, http.StatusOK, map[string]any{"doc": doc.Title, "doc_id": doc.ID, "chunks": out})
}
