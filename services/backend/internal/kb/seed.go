// REQ-667-fef4（M477）平台文档内置 wiki 库：docs/handbook 语料种子化。
// 定位=REQ-241 wiki 类型首个内置应用（DeepWiki 形态自照）：内置 wiki 库（固定名，按名称幂等）
// 从 docs/handbook/**/*.md 批量导入，启动对账沿 chat.SyncPlatformKB 先例（repo 派生、幂等、
// 非用户数据写入）——mtime 增量：文件新于文档→删旧重导入，文件消失→删文档，旧前缀文档清退。
// 内容 hash 语义由 WikiBuild 承接（重导入后 wiki_hash 清空→下次重建按变更重生成；未变更内容
// 的 hash 比对在重建侧，避免双写指纹冲突 wiki_hash 列）。重建手动触发（REQ-664 收口管线），
// 启动不自动重建（LLM 成本护栏），对账发现变更仅提示。
// 诚实边界：mtime 对账在 git checkout 等场景会批量触碰 mtime→重导入（文档行重建、chunk 重建，
// 零 LLM 花费——重建按内容 hash 跳过未变更文档）。
package kb

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// SeedHandbookWikiName 内置 wiki 库固定名称（幂等键：按名称取/建；api 层 BuiltInWiki 徽标
// 亦按此判定——沿 chat.PlatformKBName「官方库」单源判定先例）。
const SeedHandbookWikiName = "平台手册 Wiki"

// EnsureSeedHandbookWiki 按名称取/建内置 wiki 库（幂等；mode=wiki 零 embedding 依赖，
// chunksOnly 导入不需要任何模型连接——重建才需要 wiki LLM 连接）。
func (s *Service) EnsureSeedHandbookWiki() (*store.KnowledgeBase, error) {
	if kbs, err := s.Store.ListKnowledgeBases(); err == nil {
		for _, k := range kbs {
			if k.Name == SeedHandbookWikiName {
				return k, nil
			}
		}
	} else {
		return nil, err
	}
	k := &store.KnowledgeBase{Name: SeedHandbookWikiName, Description: "平台现状手册（docs/handbook）的 LLM Wiki 合成层——summary/entity/topic/synthesis 互链导览页；文档由启动对账从仓库镜像，重建生成 wiki 页面（手动触发）", Mode: "wiki"}
	if _, err := s.Store.CreateKnowledgeBase(k); err != nil {
		return nil, err
	}
	return s.Store.GetKnowledgeBase(k.ID)
}

// SeedSyncResult 种子对账结果（诚实呈现部分失败；镜像 chat.SyncResult 形态）。
type SeedSyncResult struct {
	Imported int      `json:"imported"`
	Updated  int      `json:"updated"`
	Deleted  int      `json:"deleted"`
	Skipped  int      `json:"skipped"`
	Failed   int      `json:"failed"`
	Errors   []string `json:"errors,omitempty"`
	Total    int      `json:"total"`
}

// Changed 变更档数（对账提示「可手动重建 wiki 页面」的判据）。
func (r *SeedSyncResult) Changed() int { return r.Imported + r.Updated + r.Deleted }

// SyncHandbookWiki 扫描 docs/handbook/**/*.md 与内置 wiki 库文档对账（mtime 增量，
// 镜像 chat.SyncPlatformKB 语义）。knowledgeRoot=docs/handbook 根（main.go KNOWLEDGE_ROOT
// 同源）；标题=「docs/handbook/<rel>」（doc_read 白名单路径口径一致，助手按命中路径可直接精读）。
func (s *Service) SyncHandbookWiki(ctx context.Context, knowledgeRoot string) (*SeedSyncResult, error) {
	kbRow, err := s.EnsureSeedHandbookWiki()
	if err != nil {
		return nil, err
	}
	res := &SeedSyncResult{}

	// ① 扫描文件（rel → mtime；rel=「docs/handbook/<子路径>」形态，与 doc_read 白名单同口径）
	type entry struct {
		rel   string
		path  string
		mtime time.Time
	}
	var files []entry
	walkErr := filepath.WalkDir(knowledgeRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(strings.ToLower(path), ".md") {
			return nil
		}
		rel, rerr := filepath.Rel(knowledgeRoot, path)
		if rerr != nil {
			return nil
		}
		info, _ := d.Info()
		mt := time.Time{}
		if info != nil {
			mt = info.ModTime()
		}
		files = append(files, entry{rel: seedRelPrefix(knowledgeRoot) + filepath.ToSlash(rel), path: path, mtime: mt})
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	res.Total = len(files)

	// ② 现有文档（title=rel）
	docs, _ := s.Store.ListKnowledgeDocs(kbRow.ID)
	byTitle := map[string]*store.KnowledgeDoc{}
	for _, d := range docs {
		byTitle[d.Title] = d
	}

	// ③ 对账：新增/更新（删旧重导）/跳过
	seen := map[string]bool{}
	for _, f := range files {
		seen[f.rel] = true
		cur := byTitle[f.rel]
		if cur != nil && f.mtime.Before(parseSeedTime(cur.UpdatedAt)) {
			res.Skipped++
			continue
		}
		content, rerr := os.ReadFile(f.path)
		if rerr != nil {
			res.Failed++
			res.Errors = append(res.Errors, f.rel+": "+rerr.Error())
			continue
		}
		if cur != nil {
			_ = s.DeleteDoc(ctx, kbRow.ID, cur.ID)
			res.Deleted++
		}
		if _, ierr := s.Import(ctx, kbRow.ID, f.rel, string(content)); ierr != nil {
			res.Failed++
			res.Errors = append(res.Errors, f.rel+": "+ierr.Error())
			continue
		}
		if cur != nil {
			res.Updated++
		} else {
			res.Imported++
		}
	}
	// ④ 源文件已删除的文档清退（含历史前缀行）
	for title, d := range byTitle {
		if !seen[title] {
			if derr := s.DeleteDoc(ctx, kbRow.ID, d.ID); derr == nil {
				res.Deleted++
			}
		}
	}
	sort.Strings(res.Errors)
	return res, nil
}

// SyncHandbookWikiStartup 启动自动对账（main.go 后台 goroutine 调用；失败只记日志不阻断启动）。
// 变更>0 时提示可手动重建 wiki 页面——启动不自动重建（LLM 成本护栏，REQ-667 边界）。
func (s *Service) SyncHandbookWikiStartup(ctx context.Context, knowledgeRoot string) {
	res, err := s.SyncHandbookWiki(ctx, knowledgeRoot)
	if err != nil {
		log.Printf("[seed-wiki] 启动对账失败（POST /api/kb/seed/sync 可手动触发）: %v", err)
		return
	}
	log.Printf("[seed-wiki] 启动对账完成：新增 %d / 更新 %d / 删除 %d / 未变 %d / 失败 %d（共 %d 个 md）",
		res.Imported, res.Updated, res.Deleted, res.Skipped, res.Failed, res.Total)
	if res.Changed() > 0 {
		log.Printf("[seed-wiki] 语料有变更（%d 档）——可在知识库「平台手册 Wiki」手动重建 wiki 页面", res.Changed())
	}
}

// seedRelPrefix walk 根 → 文档标题虚拟前缀（「<父目录名>/<根名>/」形态；镜像 chat.relPrefixOf
// ——kb 包零 chat 依赖，30 行副本沿 wikiGramTerms 先例）。
func seedRelPrefix(root string) string {
	clean := filepath.Clean(root)
	return filepath.ToSlash(filepath.Join(filepath.Base(filepath.Dir(clean)), filepath.Base(clean))) + "/"
}

// parseSeedTime 兼容两种落库时间格式——modernc 驱动 time.Time 落库为 Go String() 形态
// （「2006-01-02 15:04:05.999999999 -0700 MST」），RFC3339 仅为防御兜底（格式不匹配即解析
// 失败→零值→对账判定「文件新于文档」全量重导，REQ-667 交付轮顺带修正 chat.parseTime 同款缺陷）。
func parseSeedTime(s string) time.Time {
	for _, layout := range []string{"2006-01-02 15:04:05.999999999 -0700 MST", time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}
