package store

// REQ-668-79d0/M478-79d0 迁移 099 单测：conversation.todo_run_id 归属列——存量清单原样保留、归属列
// 默认空串（=归属未知）；SaveConversationTodoRun 记归属、SaveConversationTodo（归属未知）不改归属；
// 状态留痕沿 todo_write 一族不变。做法同 migration_096_test：在「098 存量库」上灌夹具行，经 Open 触发 099。

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/ontoagents/ontoagents/pkg/migrate"
)

func buildLegacy098DB(t *testing.T, path string) {
	t.Helper()
	pre := fstest.MapFS{}
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() >= "099_" {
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
		t.Fatalf("应用 098 前置迁移失败: %v", err)
	}
	for _, q := range []string{
		`INSERT INTO agent (id, name) VALUES ('ag1', 'A1')`,
		// 迁移前已写入的清单（无归属列）
		`INSERT INTO conversation (id, scope, agent_id, title, todo_json) VALUES ('c_todo', 'agent', 'ag1', '带清单', '[{"title":"旧项","status":"pending"}]')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("灌夹具失败 [%s]: %v", q, err)
		}
	}
}

func TestMigration099TodoRunID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	buildLegacy098DB(t, path)

	st, err := Open(path) // 触发 099
	if err != nil {
		t.Fatalf("099 迁移失败: %v", err)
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
		{"099 版本已记录", `SELECT COUNT(*) FROM schema_migrations WHERE version='099_conversation_todo_run.sql'`, "1"},
		{"归属列默认空串", `SELECT todo_run_id FROM conversation WHERE id='c_todo'`, ""},
		{"存量清单原样保留", `SELECT todo_json FROM conversation WHERE id='c_todo'`, `[{"title":"旧项","status":"pending"}]`},
	} {
		if got := one(c.q); got != c.want {
			t.Fatalf("%s 失真: got %q want %q", c.name, got, c.want)
		}
	}
	conv, err := st.GetConversation("c_todo")
	if err != nil {
		t.Fatal(err)
	}
	if conv.TodoRunID != "" || conv.TodoJSON != `[{"title":"旧项","status":"pending"}]` {
		t.Fatalf("读模型应带归属列: %+v", conv)
	}
	// 归属未知的写入不改归属
	if err := st.SaveConversationTodo("c_todo", `[{"title":"旧项","status":"done"}]`); err != nil {
		t.Fatal(err)
	}
	if got := one(`SELECT todo_run_id FROM conversation WHERE id='c_todo'`); got != "" {
		t.Fatalf("归属未知写入不应改归属: %q", got)
	}
	// 带归属的写入记归属
	if err := st.SaveConversationTodoRun("c_todo", `[{"title":"新项","status":"pending"}]`, "runX"); err != nil {
		t.Fatal(err)
	}
	conv, _ = st.GetConversation("c_todo")
	if conv.TodoRunID != "runX" || conv.TodoJSON != `[{"title":"新项","status":"pending"}]` {
		t.Fatalf("带归属写入失真: %+v", conv)
	}
	logs, err := st.ListConversationStateLog("c_todo", 50)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, l := range logs {
		if l.Field == "todo_json" && l.Reason == "todo_write" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("两次写入应各留一行状态痕: %d", n)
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
