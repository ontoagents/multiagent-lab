package store

// REQ-636-0ed0/M444-0ed0 迁移 095 单测：workspace→engineering 更名（表/四表归属列/索引）＋任务实体建表。
// 做法是在「094 存量库」上重放 095——真实迁移历史只应用到 094，灌入带外键关系的夹具行后经 Open 触发
// 095，断言数据零丢失、REFERENCES 子句同步改写、外键行为逐条不变（更名类迁移的风险面正在这里）。

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ontoagents/ontoagents/pkg/migrate"
)

// buildLegacy094DB 按真实迁移历史建一个停在 094 的存量库，并灌入覆盖全部外键关系的夹具行。
func buildLegacy094DB(t *testing.T, path string) {
	t.Helper()
	pre := fstest.MapFS{}
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() >= "095_" {
			continue
		}
		b, err := migrationsFS.ReadFile("migrations/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		pre["migrations/"+e.Name()] = &fstest.MapFile{Data: b}
	}
	// DSN 与 Open 同款（foreign_keys(1)——迁移在开启外键的连接上执行，是真实存量库的升级路径）
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := migrate.Run(context.Background(), db, pre, migrate.Options{Dir: "migrations"}); err != nil {
		t.Fatalf("应用 094 前置迁移失败: %v", err)
	}
	for _, q := range []string{
		`INSERT INTO agent (id, name) VALUES ('ag1', 'A1')`,
		`INSERT INTO project (id, name) VALUES ('pj1', 'P1')`,
		`INSERT INTO workspace (id, name, description, created_at, updated_at) VALUES ('ws1', '旧工作区', 'd', 't', 't')`,
		`INSERT INTO conversation (id, scope, agent_id, workspace_id, title) VALUES ('c_dir', 'agent', 'ag1', 'ws1', '直挂')`,
		`INSERT INTO conversation (id, scope, project_id, title) VALUES ('c_prj', 'project', 'pj1', '项目会话')`,
		`UPDATE project SET workspace_id = 'ws1' WHERE id = 'pj1'`,
		`INSERT INTO notebook (id, name, workspace_id, created_at, updated_at) VALUES ('nb1', '笔记本', 'ws1', 't', 't')`,
		`INSERT INTO memory (id, workspace_id, content, created_at, updated_at) VALUES ('m1', 'ws1', '一条记忆', 't', 't')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("灌夹具失败 [%s]: %v", q, err)
		}
	}
}

func TestMigration095RenamesWorkspaceToEngineering(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	buildLegacy094DB(t, path)

	st, err := Open(path) // 触发 095（之后再次 Open 验证幂等）
	if err != nil {
		t.Fatalf("095 迁移失败: %v", err)
	}
	defer st.Close()

	one := func(q string, args ...any) string {
		t.Helper()
		var v string
		if err := st.DB.QueryRow(q, args...).Scan(&v); err != nil {
			t.Fatalf("查询失败 [%s]: %v", q, err)
		}
		return v
	}

	// ① 版本已记录；旧表与旧索引不复存在
	if got := one(`SELECT COUNT(*) FROM schema_migrations WHERE version='095_engineering_task.sql'`); got != "1" {
		t.Fatalf("095 版本应已记录: %s", got)
	}
	if got := one(`SELECT COUNT(*) FROM sqlite_master WHERE name IN ('workspace','idx_memory_workspace')`); got != "0" {
		t.Fatalf("旧表/旧索引应已更名: 残留 %s 个", got)
	}

	// ② 存量数据零丢失，归属列已换名（直挂会话的归属随后被 096 回落置空——见
	// TestMigration096FallsBackDirectConversations；此处断言其最终态）
	for _, c := range []struct{ name, q, want string }{
		{"工程行", `SELECT name FROM engineering WHERE id='ws1'`, "旧工作区"},
		{"直挂会话回落（迁移 096）", `SELECT COUNT(*) FROM conversation WHERE id='c_dir' AND engineering_id IS NULL`, "1"},
		{"项目归属", `SELECT engineering_id FROM project WHERE id='pj1'`, "ws1"},
		{"笔记本绑定", `SELECT engineering_id FROM notebook WHERE id='nb1'`, "ws1"},
		{"记忆作用域", `SELECT engineering_id FROM memory WHERE id='m1'`, "ws1"},
		{"项目会话无工程归属", `SELECT COUNT(*) FROM conversation WHERE id='c_prj' AND engineering_id IS NULL`, "1"},
	} {
		if got := one(c.q); got != c.want {
			t.Fatalf("%s 失真: got %q want %q", c.name, got, c.want)
		}
	}

	// ③ REFERENCES 子句同步改写——外键目标表与新列名、删除策略逐条不变
	fk := func(table string) (refTable, from, onDelete string) {
		t.Helper()
		rows, err := st.DB.Query(`SELECT "table", "from", on_delete FROM pragma_foreign_key_list('` + table + `')`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var tb, fr, od string
			if err := rows.Scan(&tb, &fr, &od); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(fr, "engineering_id") {
				return tb, fr, od
			}
		}
		return "", "", ""
	}
	for table, want := range map[string][2]string{
		"conversation": {"engineering", "SET NULL"},
		"project":      {"engineering", "SET NULL"},
		"notebook":     {"engineering", "SET NULL"},
		"memory":       {"engineering", "CASCADE"},
	} {
		refTable, from, onDelete := fk(table)
		if refTable != want[0] || from != "engineering_id" || onDelete != want[1] {
			t.Fatalf("%s 外键应指向 engineering(engineering_id) %s，实际 %s(%s) %s", table, want[0], refTable, from, onDelete)
		}
	}
	if got := one(`SELECT COUNT(*) FROM pragma_foreign_key_check`); got != "0" {
		t.Fatalf("迁移后外键完整性检查应零违例: %s", got)
	}
	// 新索引就位且落在更名后的列上
	if got := one(`SELECT name FROM sqlite_master WHERE type='index' AND name='idx_memory_engineering'`); got != "idx_memory_engineering" {
		t.Fatalf("idx_memory_engineering 应存在: %q", got)
	}
	if got := one(`SELECT name FROM pragma_index_info('idx_memory_engineering')`); got != "engineering_id" {
		t.Fatalf("新索引应落在 engineering_id 列: %q", got)
	}

	// ④ 外键行为逐条不变（在开启外键的连接上）
	if _, err := st.DB.Exec(`INSERT INTO conversation (id, scope, agent_id, engineering_id) VALUES ('c_bad', 'agent', 'ag1', 'nope')`); err == nil {
		t.Fatal("不存在的 engineering_id 应被外键拒绝")
	}
	if _, err := st.DB.Exec(`UPDATE project SET engineering_id = 'nope' WHERE id = 'pj1'`); err == nil {
		t.Fatal("project.engineering_id 悬空引用应被外键拒绝")
	}
	if err := st.DeleteEngineering("ws1"); err != nil {
		t.Fatalf("删除更名后的工程失败: %v", err)
	}
	for _, c := range []struct{ name, q, want string }{
		{"直挂会话回落", `SELECT COUNT(*) FROM conversation WHERE id='c_dir' AND engineering_id IS NULL`, "1"},
		{"项目脱钩", `SELECT COUNT(*) FROM project WHERE id='pj1' AND engineering_id IS NULL`, "1"},
		{"笔记本回落个人资产", `SELECT COUNT(*) FROM notebook WHERE id='nb1' AND engineering_id IS NULL`, "1"},
		{"记忆随工程级联删", `SELECT COUNT(*) FROM memory`, "0"},
	} {
		if got := one(c.q); got != c.want {
			t.Fatalf("%s 行为变化: got %s want %s", c.name, got, c.want)
		}
	}

	// ⑤ 任务实体三表与会话反向指针就位
	for _, table := range []string{"task", "task_comment", "task_status_log"} {
		if got := one(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='` + table + `'`); got != "1" {
			t.Fatalf("任务表 %s 应存在", table)
		}
	}
	if got := one(`SELECT COUNT(*) FROM pragma_table_info('conversation') WHERE name='task_id'`); got != "1" {
		t.Fatal("conversation.task_id 应存在")
	}

	// ⑥ 重启幂等：再次 Open 不重放、不报错
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(path)
	if err != nil {
		t.Fatalf("迁移后重启失败: %v", err)
	}
	st2.Close()
}
