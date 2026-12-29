package store

// REQ-638-cf06/M446-cf06 迁移 096 单测：存量直挂对话回落（124 号 §4.7 拍板③）——
// scope=agent 且归属工程且未绑定任务的会话 engineering_id 置空；任务绑定会话与项目会话不受影响。
// 做法同 migration_095_test：在「095 存量库」上灌夹具行，经 Open 触发 096。

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/ontoagents/ontoagents/pkg/migrate"
)

func buildLegacy095DB(t *testing.T, path string) {
	t.Helper()
	pre := fstest.MapFS{}
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() >= "096_" {
			continue
		}
		b, err := migrationsFS.ReadFile("migrations/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		pre["migrations/"+e.Name()] = &fstest.MapFile{Data: b}
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := migrate.Run(context.Background(), db, pre, migrate.Options{Dir: "migrations"}); err != nil {
		t.Fatalf("应用 095 前置迁移失败: %v", err)
	}
	for _, q := range []string{
		`INSERT INTO agent (id, name) VALUES ('ag1', 'A1')`,
		`INSERT INTO engineering (id, name, description, created_at, updated_at) VALUES ('eng1', 'E1', 'd', 't', 't')`,
		`INSERT INTO project (id, name) VALUES ('pj1', 'P1')`,
		// 直挂且归属工程、未绑任务 → 096 回落
		`INSERT INTO conversation (id, scope, agent_id, engineering_id, title) VALUES ('c_dir', 'agent', 'ag1', 'eng1', '直挂')`,
		// 任务绑定会话（scope=agent + engineering_id + task_id）→ 保留
		`INSERT INTO task (id, engineering_id, title, assignee_type, assignee_id, created_at, updated_at) VALUES ('t1', 'eng1', '任务', 'agent', 'ag1', 't', 't')`,
		`INSERT INTO conversation (id, scope, agent_id, engineering_id, task_id, title) VALUES ('c_task', 'agent', 'ag1', 'eng1', 't1', '任务会话')`,
		// 项目会话（scope=project）→ 不受影响
		`INSERT INTO conversation (id, scope, project_id, title) VALUES ('c_prj', 'project', 'pj1', '项目会话')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("灌夹具失败 [%s]: %v", q, err)
		}
	}
}

func TestMigration096FallsBackDirectConversations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	buildLegacy095DB(t, path)

	st, err := Open(path) // 触发 096
	if err != nil {
		t.Fatalf("096 迁移失败: %v", err)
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
	for _, c := range []struct{ name, q, want string }{
		{"096 版本已记录", `SELECT COUNT(*) FROM schema_migrations WHERE version='096_direct_conversation_fallback.sql'`, "1"},
		{"直挂会话归属已置空", `SELECT COUNT(*) FROM conversation WHERE id='c_dir' AND engineering_id IS NULL`, "1"},
		{"任务绑定会话归属保留", `SELECT engineering_id FROM conversation WHERE id='c_task'`, "eng1"},
		{"任务绑定会话反向指针保留", `SELECT task_id FROM conversation WHERE id='c_task'`, "t1"},
		{"项目会话不受影响", `SELECT COUNT(*) FROM conversation WHERE id='c_prj' AND engineering_id IS NULL`, "1"},
		{"工程本身不受影响", `SELECT COUNT(*) FROM engineering WHERE id='eng1'`, "1"},
	} {
		if got := one(c.q); got != c.want {
			t.Fatalf("%s 失真: got %q want %q", c.name, got, c.want)
		}
	}
	// 幂等：重启不重放不报错
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(path)
	if err != nil {
		t.Fatalf("迁移后重启失败: %v", err)
	}
	st2.Close()
}
