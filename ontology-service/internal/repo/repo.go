// Package repo 本体仓库：元数据 + 多形态资产（original 不可变 + spec_json 归一化工作形态）。
package repo

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	pkgspec "github.com/ontoagents/ontoagents/pkg/ontology/spec"
)

var ErrNotFound = errors.New("not found")

type Ontology struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	Version       int    `json:"version"`
	ForkedFrom    string `json:"forked_from,omitempty"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
	QualityStrict bool   `json:"quality_strict"` // REQ-156/M-O15：保存/导入合并 strict 门禁（错误级命中阻断）
	// REQ-239/M65：版本发布状态机——draft（默认，可编辑）| published（命名快照终态）；
	// 内容变更（spec 保存/合并/恢复）自动回 draft，发布动作显式命名。
	Status      string `json:"status"`
	VersionName string `json:"version_name,omitempty"`
	// REQ-255②：推理级检查档开关（owlrl OWL 2 RL 一致性入质量报告；默认关）
	ReasoningCheck bool `json:"reasoning_check"`
	// REQ-541/M348：发布快照元信息（仅 PublishRelease 返回值填充；列表/详情查询路径不填充零开销）
	Release *ReleaseInfo `json:"release,omitempty"`
	// OntologyIRI REQ-648/M456（126 号 §3②）：owl:Ontology 声明主体捕获（导入时文本级提取；
	// 本地构建默认 urn:o:{id}:〔env ONTOLOGY_IRI_BASE 可换前缀〕，126 号 §3① 动线 D）——
	// 批量导入依赖自动绑定的匹配键（imports IRI ∩ 声明 IRI → 仓内绑定）。
	OntologyIRI string `json:"ontology_iri,omitempty"`
	// BaseNamespace/ExportIRIMode REQ-649/M457（126 号 §3① 身份层）：导入捕获的概念命名空间
	// （类 IRI 主导前缀——源 IRI 重建拼接基）与 per-本体导出 IRI 灰度开关（'' =现状 canonical
	// 行为不变；'source'=源 IRI 重建优先；'canonical'=显式锁 canonical）——存量零迁移。
	BaseNamespace string `json:"base_namespace,omitempty"`
	ExportIRIMode string `json:"export_iri_mode,omitempty"`
	// 统计（仅 spec_json 计算，仅列表/详情返回时填充）
	NConcepts  int `json:"n_concepts,omitempty"`
	NRelations int `json:"n_relations,omitempty"`
	NInstances int `json:"n_instances,omitempty"`
}

type Store struct {
	db            *sql.DB
	migrationsDir string
}

func Open(path, migrationsDir string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, migrationsDir: migrationsDir}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate() error {
	entries, err := os.ReadDir(s.migrationsDir)
	if err != nil {
		return fmt.Errorf("read migrations dir: %w", err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	// 版本表先行就绪（011/047 迁移文件为显式声明；新库/存量库统一此处 CREATE IF NOT EXISTS）
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		return fmt.Errorf("ensure schema_migrations: %w", err)
	}
	// REQ-381①/M177：显式版本管理——已记录版本跳过；未记录的执行后补记。
	// 兼容口径：存量库升级时既有迁移已生效但未记录，执行遇 duplicate column 视为
	// legacy 已应用并补记（一次性收敛；此后 rename/drop 类迁移不再被重放误伤）。
	for _, f := range files {
		var applied int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version=?`, f).Scan(&applied)
		if applied > 0 {
			continue
		}
		bts, err := os.ReadFile(filepath.Join(s.migrationsDir, f))
		if err != nil {
			return fmt.Errorf("read migration %s: %w", f, err)
		}
		// REQ-519/M326：单文件迁移事务包裹（sql.Tx）——中途失败全回滚、版本不记录，重启
		// 重放；tolerance=duplicate column（REQ-156 语义维持）+already exists（存量半套 schema 收敛）。
		tx, err := s.db.Begin()
		if err != nil {
			return fmt.Errorf("begin migration %s: %w", f, err)
		}
		for _, stmt := range splitSQL(string(bts)) {
			if strings.TrimSpace(stmt) == "" {
				continue
			}
			if _, err := tx.Exec(stmt); err != nil {
				// 幂等容忍：重放式迁移下 ALTER ADD COLUMN 无法 IF NOT EXISTS，
				// 重复启动时列已存在视为已应用（REQ-156/M-O15 005 起的 ALTER 类迁移依赖此语义）
				if isLegacyTolerable(err) {
					continue
				}
				tx.Rollback()
				return fmt.Errorf("apply migration %s: %w", f, err)
			}
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (?, datetime('now'))`, f); err != nil {
			tx.Rollback()
			return fmt.Errorf("record migration %s: %w", f, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %s: %w", f, err)
		}
	}
	return nil
}

// isLegacyTolerable 存量库 legacy 已应用容忍（REQ-519/M326：duplicate column 维持+already exists 扩展）。
func isLegacyTolerable(err error) bool {
	e := err.Error()
	return strings.Contains(e, "duplicate column name") || strings.Contains(e, "already exists")
}

// splitSQL 将多语句迁移脚本按分号拆分为独立语句（modernc sqlite 的 Exec 只执行第一条）。
func splitSQL(script string) []string {
	var stmts []string
	var cur strings.Builder
	inStr := false
	for _, r := range script {
		switch {
		case r == '\'':
			inStr = !inStr
		case r == ';' && !inStr:
			stmts = append(stmts, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteRune(r)
	}
	if strings.TrimSpace(cur.String()) != "" {
		stmts = append(stmts, cur.String())
	}
	return stmts
}

func (s *Store) Close() error { return s.db.Close() }

// DB 暴露底层连接（同库扩展表使用，如 ontochat 会话存储；勿做 schema 变更——迁移走 migrations/）。
func (s *Store) DB() *sql.DB { return s.db }

// ---- 元数据 CRUD ----

func (s *Store) ListOntologies() ([]Ontology, error) {
	rows, err := s.db.Query(`SELECT id,name,description,version,IFNULL(forked_from,''),created_at,updated_at,quality_strict,IFNULL(status,'draft'),IFNULL(version_name,''),IFNULL(reasoning_check,0),IFNULL(ontology_iri,''),IFNULL(base_namespace,''),IFNULL(export_iri_mode,'') FROM ontology ORDER BY updated_at DESC, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Ontology{}
	for rows.Next() {
		var o Ontology
		if err := rows.Scan(&o.ID, &o.Name, &o.Description, &o.Version, &o.ForkedFrom, &o.CreatedAt, &o.UpdatedAt, &o.QualityStrict, &o.Status, &o.VersionName, &o.ReasoningCheck, &o.OntologyIRI, &o.BaseNamespace, &o.ExportIRIMode); err != nil {
			return nil, err
		}
		if err := s.fillStats(&o); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *Store) GetOntology(id string) (*Ontology, error) {
	var o Ontology
	err := s.db.QueryRow(`SELECT id,name,description,version,IFNULL(forked_from,''),created_at,updated_at,quality_strict,IFNULL(status,'draft'),IFNULL(version_name,''),IFNULL(reasoning_check,0),IFNULL(ontology_iri,''),IFNULL(base_namespace,''),IFNULL(export_iri_mode,'') FROM ontology WHERE id=?`, id).
		Scan(&o.ID, &o.Name, &o.Description, &o.Version, &o.ForkedFrom, &o.CreatedAt, &o.UpdatedAt, &o.QualityStrict, &o.Status, &o.VersionName, &o.ReasoningCheck, &o.OntologyIRI, &o.BaseNamespace, &o.ExportIRIMode)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := s.fillStats(&o); err != nil {
		return nil, err
	}
	return &o, nil
}

// OntologyHead 本体头信息轻量行投影（REQ-543/M350 vocabctx 版本指纹/清单渲染数据源）：
// 单行查询零工件读——与 ListOntologies 的差异是不做 fillStats（spec 工件读），
// 供高频读路径（词表上下文指纹计算）避免重复工件开销。
type OntologyHead struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Version     int    `json:"version"`
}

// ListOntologyHeads 全部本体头信息（最近更新优先，排序同 ListOntologies）。
func (s *Store) ListOntologyHeads() ([]OntologyHead, error) {
	rows, err := s.db.Query(`SELECT id,name,description,version FROM ontology ORDER BY updated_at DESC, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OntologyHead{}
	for rows.Next() {
		var h OntologyHead
		if err := rows.Scan(&h.ID, &h.Name, &h.Description, &h.Version); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *Store) fillStats(o *Ontology) error {
	raw, _, err := s.GetArtifact(o.ID, "spec_json")
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil // 无归一化形态（如仅有 original 的外部本体尚未归一化）
		}
		return err
	}
	var sp pkgspec.Spec
	if json.Unmarshal([]byte(raw), &sp) == nil {
		o.NConcepts, o.NRelations, o.NInstances = sp.Stats()
	}
	return nil
}

func (s *Store) CreateOntology(id, name, description string) (*Ontology, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.Exec(`INSERT INTO ontology(id,name,description,version,created_at,updated_at) VALUES(?,?,?,1,?,?)`, id, name, description, now, now)
	if err != nil {
		return nil, err
	}
	// REQ-649/M457（126 号 §3① 动线 D）：本地构建默认声明 IRI——urn:o:{id}: 兼容现状
	//（env ONTOLOGY_IRI_BASE 可换自有前缀）；导入捕获的声明 IRI 由调用方 SetOntologyIRI 覆盖。
	if err := s.SetOntologyIRI(id, DefaultOntologyIRI(id)); err != nil {
		return nil, err
	}
	return s.GetOntology(id)
}

// DefaultOntologyIRI 本地构建默认声明 IRI（REQ-649）：ONTOLOGY_IRI_BASE 前缀（可自有域名）
// 缺省 urn:o:{id}:（与现行 canonical 命名空间同形，兼容现状）。
func DefaultOntologyIRI(id string) string {
	if base := os.Getenv("ONTOLOGY_IRI_BASE"); base != "" {
		return strings.TrimRight(base, "/#") + "/" + id
	}
	return "urn:o:" + id + ":"
}

// SetOntologyBaseNamespace 捕获概念命名空间落列（REQ-649；导入建库后调用；空值跳过不覆盖）。
func (s *Store) SetOntologyBaseNamespace(id, ns string) error {
	ns = strings.TrimSpace(ns)
	if ns == "" {
		return nil
	}
	_, err := s.db.Exec(`UPDATE ontology SET base_namespace=? WHERE id=?`, ns, id)
	return err
}

// SetExportIRIMode per-本体导出 IRI 灰度开关（REQ-649；空=现状 canonical、source=源 IRI 重建
// 优先、'canonical'=显式锁 canonical；其余值 400 语义由调用方承载——这里硬校验）。
func (s *Store) SetExportIRIMode(id, mode string) error {
	switch mode {
	case "", "source", "canonical":
	default:
		return fmt.Errorf("export_iri_mode 须为空/source/canonical，得到 %q", mode)
	}
	_, err := s.db.Exec(`UPDATE ontology SET export_iri_mode=? WHERE id=?`, mode, id)
	return err
}

// SetOntologyIRI 捕获声明 IRI 落列（REQ-648；导入建库后调用；空值跳过不覆盖）。
func (s *Store) SetOntologyIRI(id, iri string) error {
	iri = strings.TrimSpace(iri)
	if iri == "" {
		return nil
	}
	_, err := s.db.Exec(`UPDATE ontology SET ontology_iri=? WHERE id=?`, iri, id)
	return err
}

func (s *Store) UpdateOntology(id, name, description string) error {
	res, err := s.db.Exec(`UPDATE ontology SET name=?,description=?,updated_at=CURRENT_TIMESTAMP WHERE id=?`, name, description, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteOntology(id string) error {
	res, err := s.db.Exec(`DELETE FROM ontology WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// CreateOntologyFork 创建派生本体：version 从 1 起、时间戳全新，forked_from 记录源本体（REQ-83）。
func (s *Store) CreateOntologyFork(id, name, description, forkedFrom string) (*Ontology, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.Exec(`INSERT INTO ontology(id,name,description,version,forked_from,created_at,updated_at) VALUES(?,?,?,1,?,?,?)`,
		id, name, description, forkedFrom, now, now)
	if err != nil {
		return nil, err
	}
	return s.GetOntology(id)
}

// ---- 形态资产 ----

// PutArtifact 写入形态。spec_json 版本演进时由调用方 bump version。
// REQ-239/M65：spec_json 内容变更使发布态失效（published→draft、命名清空）——
// 发布即快照终态，继续编辑即漂移，故保存/合并/灌装/恢复等一切 spec 写入路径集中在此降档；
// 新建本体（fork/导入/种子）本就是 draft，子查询带 status='published' 条件零副作用。
func (s *Store) PutArtifact(ontologyID, format, content string, normalized bool) error {
	_, err := s.db.Exec(`INSERT INTO ontology_artifact(ontology_id,format,content,is_normalized,imported_at)
		VALUES(?,?,?,?,CURRENT_TIMESTAMP)
		ON CONFLICT(ontology_id,format) DO UPDATE SET content=excluded.content, is_normalized=excluded.is_normalized, imported_at=excluded.imported_at`,
		ontologyID, format, content, b2i(normalized))
	if err == nil && format == "spec_json" {
		_, err = s.db.Exec(`UPDATE ontology SET status='draft', version_name='', updated_at=CURRENT_TIMESTAMP WHERE id=? AND status='published'`, ontologyID)
	}
	return err
}

func (s *Store) GetArtifact(ontologyID, format string) (content string, importedAt string, err error) {
	err = s.db.QueryRow(`SELECT content,imported_at FROM ontology_artifact WHERE ontology_id=? AND format=?`, ontologyID, format).
		Scan(&content, &importedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrNotFound
	}
	return
}

type ArtifactMeta struct {
	Format     string `json:"format"`
	Size       int    `json:"size"`
	Normalized bool   `json:"is_normalized"`
	ImportedAt string `json:"imported_at"`
}

func (s *Store) ListArtifacts(ontologyID string) ([]ArtifactMeta, error) {
	rows, err := s.db.Query(`SELECT format,length(content),is_normalized,imported_at FROM ontology_artifact WHERE ontology_id=? AND format<>'ingest_mapping_json' ORDER BY format`, ontologyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ArtifactMeta{}
	for rows.Next() {
		var m ArtifactMeta
		var n int
		if err := rows.Scan(&m.Format, &m.Size, &n, &m.ImportedAt); err != nil {
			return nil, err
		}
		m.Normalized = n != 0
		out = append(out, m)
	}
	return out, rows.Err()
}

// ArtifactContent 形态内容（fork 复制用）。
type ArtifactContent struct {
	Format     string
	Content    string
	Normalized bool
}

// ListArtifactContents 返回某本体全部形态内容（REQ-83 fork 复制）。
func (s *Store) ListArtifactContents(ontologyID string) ([]ArtifactContent, error) {
	rows, err := s.db.Query(`SELECT format,content,is_normalized FROM ontology_artifact WHERE ontology_id=? AND format<>'ingest_mapping_json' ORDER BY format`, ontologyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ArtifactContent{}
	for rows.Next() {
		var a ArtifactContent
		var n int
		if err := rows.Scan(&a.Format, &a.Content, &n); err != nil {
			return nil, err
		}
		a.Normalized = n != 0
		out = append(out, a)
	}
	return out, rows.Err()
}

// BumpVersion 仓库内容变化时递增版本（REQ-87 显式重载语义的版本锚点）。
func (s *Store) BumpVersion(ontologyID string) (int, error) {
	_, err := s.db.Exec(`UPDATE ontology SET version=version+1, updated_at=CURRENT_TIMESTAMP WHERE id=?`, ontologyID)
	if err != nil {
		return 0, err
	}
	var v int
	err = s.db.QueryRow(`SELECT version FROM ontology WHERE id=?`, ontologyID).Scan(&v)
	return v, err
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---- 版本历史（docs/04 v0.8 §4.8 / REQ-93）----

// VersionMeta 版本历史条目元信息。
type VersionMeta struct {
	Version        int    `json:"version"`
	CreatedAt      string `json:"created_at"`
	HasOriginal    bool   `json:"has_original"`
	OriginalFormat string `json:"original_format,omitempty"`
	OriginalSize   int    `json:"original_size,omitempty"`
}

// CurrentVersions 全部本体的当前版本号（REQ-155 阶段二生命周期 drift 检测用）。
func (s *Store) CurrentVersions() (map[string]int, error) {
	rows, err := s.db.Query(`SELECT id, version FROM ontology`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var v int
		if err := rows.Scan(&id, &v); err != nil {
			return nil, err
		}
		out[id] = v
	}
	return out, rows.Err()
}

// SetQualityStrict REQ-156/M-O15：本体级质量门禁 strict 开关。
func (s *Store) SetQualityStrict(id string, strict bool) error {
	_, err := s.db.Exec(`UPDATE ontology SET quality_strict=?, updated_at=CURRENT_TIMESTAMP WHERE id=?`, b2i(strict), id)
	return err
}

// SetReasoningCheck REQ-255②：推理级检查档开关（owlrl；默认关）。
func (s *Store) SetReasoningCheck(id string, on bool) error {
	_, err := s.db.Exec(`UPDATE ontology SET reasoning_check=?, updated_at=CURRENT_TIMESTAMP WHERE id=?`, b2i(on), id)
	return err
}

// ---- 版本发布状态机（REQ-239/M65）----

// Publish 发布当前版本：置 published + 命名（空则默认 v{N}）。发布即快照终态，可回滚（历史快照恢复为新版本）。
func (s *Store) Publish(id, versionName string) (*Ontology, error) {
	o, err := s.GetOntology(id)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(versionName)
	if name == "" {
		name = fmt.Sprintf("v%d", o.Version)
	}
	if _, err := s.db.Exec(`UPDATE ontology SET status='published', version_name=?, updated_at=CURRENT_TIMESTAMP WHERE id=?`, name, id); err != nil {
		return nil, err
	}
	return s.GetOntology(id)
}

// Unpublish 撤回发布：回 draft 并清命名（命名版本随发布态存在）。
func (s *Store) Unpublish(id string) (*Ontology, error) {
	if _, err := s.GetOntology(id); err != nil {
		return nil, err
	}
	if _, err := s.db.Exec(`UPDATE ontology SET status='draft', version_name='', updated_at=CURRENT_TIMESTAMP WHERE id=?`, id); err != nil {
		return nil, err
	}
	return s.GetOntology(id)
}

// DemoteToDraft 内容变更（spec 保存/合并/灌装/恢复）后发布态失效：回 draft、命名随之清空。
// 幂等：draft 本体调用无副作用（调用方不必先行判断）。
func (s *Store) DemoteToDraft(id string) error {
	_, err := s.db.Exec(`UPDATE ontology SET status='draft', version_name='', updated_at=CURRENT_TIMESTAMP WHERE id=?`, id)
	return err
}

// RestoreVersion 历史快照回滚=重发布动作（REQ-239⑤）：把指定版本快照内容恢复为**新版本**
// （BumpVersion 后写当前形态+版本历史），当前态回 draft——审计友好（版本号单调，旧快照永不覆盖）。
func (s *Store) RestoreVersion(ontologyID string, version int) (int, error) {
	head, err := s.ReadSpecSnapshot(ontologyID)
	if err != nil {
		return 0, err
	}
	specJSON, err := s.GetVersionSpec(ontologyID, version)
	if err != nil {
		return 0, err
	}
	return s.SaveSpecSnapshot(ontologyID, SpecWrite{ExpectedVersion: head.Version, SpecJSON: specJSON, ClearOverlays: true})
}

// SaveVersion 写入一条版本快照（spec_json 必有；original_format/original_content 可空）。幂等：同 (ontology_id, version) 覆盖。
func (s *Store) SaveVersion(ontologyID string, version int, specJSON, origFormat, origContent string) error {
	_, err := s.db.Exec(`INSERT OR REPLACE INTO ontology_version
		(ontology_id, version, spec_json, original_format, original_content, created_at)
		VALUES (?,?,?,?,?,CURRENT_TIMESTAMP)`,
		ontologyID, version, specJSON, origFormat, origContent)
	return err
}

// ListVersions 列出某本体的版本历史（version 正序）。
func (s *Store) ListVersions(ontologyID string) ([]VersionMeta, error) {
	rows, err := s.db.Query(`SELECT version, created_at, original_format, length(original_content)
		FROM ontology_version WHERE ontology_id=? ORDER BY version`, ontologyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VersionMeta
	for rows.Next() {
		var m VersionMeta
		var origFormat *string
		var origLen *int
		if err := rows.Scan(&m.Version, &m.CreatedAt, &origFormat, &origLen); err != nil {
			return nil, err
		}
		m.HasOriginal = origFormat != nil && *origFormat != "" && origLen != nil && *origLen > 0
		if m.HasOriginal {
			m.OriginalFormat = *origFormat
			m.OriginalSize = *origLen
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetVersionOriginal 读取指定版本的原始源文件内容与格式。
func (s *Store) GetVersionOriginal(ontologyID string, version int) (content, format string, err error) {
	var f, c *string
	err = s.db.QueryRow(`SELECT original_format, original_content FROM ontology_version
		WHERE ontology_id=? AND version=?`, ontologyID, version).Scan(&f, &c)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", err
	}
	if f == nil || *f == "" || c == nil {
		return "", "", ErrNotFound // 该版本由编辑产生，无原始源文件
	}
	return *c, *f, nil
}

// GetVersionSpec 读取指定版本的 spec_json 快照（版本回看/diff 的数据基础，REQ-95）。
func (s *Store) GetVersionSpec(ontologyID string, version int) (string, error) {
	var specJSON *string
	err := s.db.QueryRow(`SELECT spec_json FROM ontology_version
		WHERE ontology_id=? AND version=?`, ontologyID, version).Scan(&specJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if specJSON == nil {
		return "", ErrNotFound
	}
	return *specJSON, nil
}

// ---- REQ-292/M96 对象级 overlay（编辑三层：base 机器产出 / overlay 人工编辑 / audit 审计）----

var ErrConflict = errors.New("conflict")

// ObjectOverlay 单对象人工编辑层。OverlayJSON=人工值（edit/add 为对象完整 JSON，delete 为 '{}' 墓碑）；
// BaseJSON=最近一次机器产出值（revert 目标；add 行恒 '{}'=revert 即删除）。
type ObjectOverlay struct {
	OntologyID  string `json:"ontology_id"`
	LogicalID   string `json:"logical_id"`
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Action      string `json:"action"` // edit | add | delete
	BaseJSON    string `json:"base_json"`
	OverlayJSON string `json:"overlay_json"`
	Revision    int    `json:"revision"`
	IdemKey     string `json:"idem_key,omitempty"`
	IdemHash    string `json:"idem_hash,omitempty"`
	UpdatedAt   string `json:"updated_at"`
	Actor       string `json:"actor,omitempty"`
}

func scanOverlay(row interface{ Scan(...any) error }) (*ObjectOverlay, error) {
	o := &ObjectOverlay{}
	if err := row.Scan(&o.OntologyID, &o.LogicalID, &o.Kind, &o.Name, &o.Action, &o.BaseJSON,
		&o.OverlayJSON, &o.Revision, &o.IdemKey, &o.IdemHash, &o.UpdatedAt, &o.Actor); err != nil {
		return nil, err
	}
	return o, nil
}

const overlayCols = `ontology_id,logical_id,kind,name,action,base_json,overlay_json,revision,idem_key,idem_hash,updated_at,actor`

// ListOverlays 某本体的全部 overlay 行（updated_at 倒序）。
func (s *Store) ListOverlays(ontologyID string) ([]*ObjectOverlay, error) {
	rows, err := s.db.Query(`SELECT `+overlayCols+` FROM ontology_object_overlay WHERE ontology_id=? ORDER BY updated_at DESC, id DESC`, ontologyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*ObjectOverlay{}
	for rows.Next() {
		o, err := scanOverlay(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// GetOverlay 按 logical_id 取单行。
func (s *Store) GetOverlay(ontologyID, logicalID string) (*ObjectOverlay, error) {
	o, err := scanOverlay(s.db.QueryRow(`SELECT `+overlayCols+` FROM ontology_object_overlay
		WHERE ontology_id=? AND logical_id=?`, ontologyID, logicalID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return o, err
}

// UpsertOverlay 写入/更新 overlay 行。expectedRevision>0 时做乐观锁（不符返回 ErrConflict，
// REQ-292 验收：并发编辑 revision 冲突 409 不静默覆盖）；新行 revision=1，更新行 revision+1。
// idemKey 非空时做幂等：同 key 同 hash 返回既有行且不变更（幂等重放），同 key 异 hash 返回 ErrConflict。
func (s *Store) UpsertOverlay(o *ObjectOverlay, expectedRevision int) (*ObjectOverlay, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	row, err := upsertOverlayTx(tx, o, expectedRevision)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return row, nil
}

func upsertOverlayTx(tx *sql.Tx, input *ObjectOverlay, expectedRevision int) (*ObjectOverlay, error) {
	copy := *input
	o := &copy
	cur, err := scanOverlay(tx.QueryRow(`SELECT `+overlayCols+` FROM ontology_object_overlay
		WHERE ontology_id=? AND logical_id=?`, o.OntologyID, o.LogicalID))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if expectedRevision > 0 && expectedRevision != 0 {
			return nil, ErrConflict
		}
		if o.IdemKey != "" {
			// 幂等键被其他行占用且请求体不同 → 409（Foundry 口径：key 复用于不同动作即拒绝）
			dup, derr := scanOverlay(tx.QueryRow(`SELECT `+overlayCols+` FROM ontology_object_overlay
				WHERE ontology_id=? AND idem_key=?`, o.OntologyID, o.IdemKey))
			if derr == nil && dup.IdemHash != o.IdemHash {
				return nil, ErrConflict
			}
		}
		o.Revision = 1
		if _, ierr := tx.Exec(`INSERT INTO ontology_object_overlay
			(ontology_id,logical_id,kind,name,action,base_json,overlay_json,revision,idem_key,idem_hash,updated_at,actor)
			VALUES(?,?,?,?,?,?,?,?,?,?,datetime('now'),?)`,
			o.OntologyID, o.LogicalID, o.Kind, o.Name, o.Action, o.BaseJSON, o.OverlayJSON,
			o.Revision, o.IdemKey, o.IdemHash, o.Actor); ierr != nil {
			return nil, ierr
		}
	case err != nil:
		return nil, err
	default:
		if o.IdemKey != "" && cur.IdemKey == o.IdemKey {
			if cur.IdemHash == o.IdemHash {
				return cur, nil // 幂等重放：返回既有行，零变更
			}
			return nil, ErrConflict
		}
		if expectedRevision > 0 && cur.Revision != expectedRevision {
			return nil, ErrConflict
		}
		cur.Action, cur.BaseJSON, cur.OverlayJSON = o.Action, o.BaseJSON, o.OverlayJSON
		cur.IdemKey, cur.IdemHash, cur.Actor = o.IdemKey, o.IdemHash, o.Actor
		cur.Revision++
		o = cur
		if _, uerr := tx.Exec(`UPDATE ontology_object_overlay SET action=?,base_json=?,overlay_json=?,
			revision=?,idem_key=?,idem_hash=?,actor=?,updated_at=datetime('now')
			WHERE ontology_id=? AND logical_id=?`,
			cur.Action, cur.BaseJSON, cur.OverlayJSON, cur.Revision, cur.IdemKey, cur.IdemHash,
			cur.Actor, o.OntologyID, o.LogicalID); uerr != nil {
			return nil, uerr
		}
	}
	return o, nil
}

// DeleteOverlay 移除单行（revert 成功后调用）。
func (s *Store) DeleteOverlay(ontologyID, logicalID string) error {
	_, err := s.db.Exec(`DELETE FROM ontology_object_overlay WHERE ontology_id=? AND logical_id=?`, ontologyID, logicalID)
	return err
}

// ClearOverlays 清空某本体全部 overlay（版本恢复=人工钉定历史态，REQ-292 v1 语义）。
func (s *Store) ClearOverlays(ontologyID string) (int, error) {
	res, err := s.db.Exec(`DELETE FROM ontology_object_overlay WHERE ontology_id=?`, ontologyID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// RefreshOverlayBase 机器写入后刷新 base_json（revert 目标跟随最近一次机器产出）；
// 对象已被机器删除的 delete/edit 行保留原 base（revert 仍可回到该机器值）。
// machineJSON: kind:name → 机器产出对象 JSON。返回刷新行数。
func (s *Store) RefreshOverlayBase(ontologyID string, machineJSON map[string]string) (int, error) {
	rows, err := s.ListOverlays(ontologyID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, o := range rows {
		mj, ok := machineJSON[o.Kind+":"+o.Name]
		if !ok || mj == "" {
			continue
		}
		if _, err := s.db.Exec(`UPDATE ontology_object_overlay SET base_json=? WHERE ontology_id=? AND logical_id=?`,
			mj, ontologyID, o.LogicalID); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// QualityScoreRow 资产级质量评分历史行（REQ-331/M131：评分随版本追加记录——
// 趋势线+三点对照取数源；source=draft|ingest|manual）。
type QualityScoreRow struct {
	ID              int64   `json:"id"`
	OntologyID      string  `json:"ontology_id"`
	Version         int     `json:"version"`
	Source          string  `json:"source"` // draft | ingest | manual
	Overall         float64 `json:"overall"`
	Completeness    float64 `json:"completeness"`
	Consistency     float64 `json:"consistency"`
	Maintainability float64 `json:"maintainability"`
	ErrorCount      int     `json:"error_count"`
	WarningCount    int     `json:"warning_count"`
	CreatedAt       string  `json:"created_at"`
}

// SaveQualityScore 追加一行评分记录（评分时写一行；失败由调用方决定是否阻断——
// 评分历史是增强不是依赖，调用方普遍忽略错误不阻断主链路）。
func (s *Store) SaveQualityScore(r QualityScoreRow) error {
	if r.CreatedAt == "" {
		r.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	_, err := s.db.Exec(
		`INSERT INTO ontology_quality_score (ontology_id, version, source, overall, completeness, consistency, maintainability, error_count, warning_count, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.OntologyID, r.Version, r.Source, r.Overall, r.Completeness, r.Consistency, r.Maintainability, r.ErrorCount, r.WarningCount, r.CreatedAt)
	return err
}

// ListQualityScores 评分历史（时间正序——趋势线与三点对照同源）。
func (s *Store) ListQualityScores(ontologyID string) ([]QualityScoreRow, error) {
	rows, err := s.db.Query(
		`SELECT id, ontology_id, version, source, overall, completeness, consistency, maintainability, error_count, warning_count, created_at
		 FROM ontology_quality_score WHERE ontology_id = ? ORDER BY created_at ASC, id ASC`, ontologyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []QualityScoreRow{}
	for rows.Next() {
		var r QualityScoreRow
		if err := rows.Scan(&r.ID, &r.OntologyID, &r.Version, &r.Source, &r.Overall, &r.Completeness, &r.Consistency, &r.Maintainability, &r.ErrorCount, &r.WarningCount, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
