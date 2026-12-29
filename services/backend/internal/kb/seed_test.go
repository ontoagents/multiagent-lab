// REQ-667-fef4（M477）内置 wiki 库种子对账单测：临时 handbook 根＋真实 store——
// 首次导入/幂等跳过/变更重导/删除清退/建库自愈五态；wiki chunksOnly 导入零模型依赖。
package kb

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

)

func writeSeedFile(t *testing.T, dir, name, content string, mtime time.Time) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSeedHandbookWikiSync(t *testing.T) {
	svc, st := newWikiTestService(t)
	ctx := context.Background()
	// 根目录两级 docs/handbook——seedRelPrefix 派生「docs/handbook/」前缀（镜像生产 KNOWLEDGE_ROOT 布局）
	root := filepath.Join(t.TempDir(), "docs", "handbook")
	sub := filepath.Join(root, "05_知识库")
	base := time.Now().Add(-time.Hour)
	writeSeedFile(t, sub, "00_知识库模块.md", "# 手册 A\n知识库模块导读内容。", base)
	writeSeedFile(t, sub, "01_RAG现状.md", "# 手册 B\nRAG 与 GraphRAG 现状内容。", base)

	// ① 首次对账：导入 2（wiki chunksOnly 同步 success，零模型依赖）
	r1, err := svc.SyncHandbookWiki(ctx, root)
	if err != nil {
		t.Fatalf("sync1: %v", err)
	}
	if r1.Imported != 2 || r1.Total != 2 || r1.Changed() != 2 {
		t.Fatalf("期望导入 2，得 %+v", r1)
	}
	kb1, err := svc.EnsureSeedHandbookWiki()
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if kb1.Name != SeedHandbookWikiName || kb1.Mode != "wiki" || kb1.KBVector || kb1.KBGraph {
		t.Fatalf("内置库形态错误: %+v", kb1)
	}
	docs, _ := st.ListKnowledgeDocs(kb1.ID)
	if len(docs) != 2 {
		t.Fatalf("文档应 2，得 %d", len(docs))
	}
	if docs[0].Title != "docs/handbook/05_知识库/00_知识库模块.md" {
		t.Fatalf("标题应为 docs/handbook 前缀口径: %q", docs[0].Title)
	}
	for _, d := range docs {
		if d.Status != "success" || d.Dim != 0 {
			t.Fatalf("wiki 导入应同步 success 且零维: %+v", d)
		}
	}

	// ② 幂等：二次对账零变更
	r2, err := svc.SyncHandbookWiki(ctx, root)
	if err != nil {
		t.Fatalf("sync2: %v", err)
	}
	if r2.Skipped != 2 || r2.Changed() != 0 {
		t.Fatalf("期望全跳过，得 %+v", r2)
	}

	// ③ 变更重导（mtime 前移→删旧重导；wiki_hash 清空=下次重建按变更重生成）
	writeSeedFile(t, sub, "00_知识库模块.md", "# 手册 A2\n内容改了。", time.Now()) // mtime=写盘时刻<导入时刻→下轮跳过
	r3, err := svc.SyncHandbookWiki(ctx, root)
	if err != nil {
		t.Fatalf("sync3: %v", err)
	}
	if r3.Updated != 1 || r3.Skipped != 1 || r3.Deleted != 1 {
		t.Fatalf("期望 1 更新 1 跳过 1 删除（删旧重导语义），得 %+v", r3)
	}

	// ④ 源文件删除→文档清退
	if err := os.Remove(filepath.Join(sub, "01_RAG现状.md")); err != nil {
		t.Fatal(err)
	}
	r4, err := svc.SyncHandbookWiki(ctx, root)
	if err != nil {
		t.Fatalf("sync4: %v", err)
	}
	if r4.Deleted != 1 {
		t.Fatalf("期望清退 1，得 %+v", r4)
	}
	docs, _ = st.ListKnowledgeDocs(kb1.ID)
	if len(docs) != 1 {
		t.Fatalf("应剩 1 文档，得 %d", len(docs))
	}

	// ⑤ 建库自愈：删除整个内置库→对账重建（幂等自愈）
	if err := svc.DeleteKB(ctx, kb1.ID); err != nil {
		t.Fatalf("delete kb: %v", err)
	}
	if _, err := st.GetKnowledgeBase(kb1.ID); err == nil {
		t.Fatalf("内置库应已删除")
	}
	r5, err := svc.SyncHandbookWiki(ctx, root)
	if err != nil {
		t.Fatalf("sync5: %v", err)
	}
	if r5.Imported != 1 {
		t.Fatalf("自愈重建期望导入 1，得 %+v", r5)
	}
	kb2, err := svc.EnsureSeedHandbookWiki()
	if err != nil {
		t.Fatalf("ensure2: %v", err)
	}
	if kb2.Name != SeedHandbookWikiName || kb2.ID == kb1.ID {
		t.Fatalf("自愈库名/新 id: %+v", kb2)
	}
	docs, _ = st.ListKnowledgeDocs(kb2.ID)
	if len(docs) != 1 {
		t.Fatalf("自愈后文档应 1，得 %d", len(docs))
	}
}
