package store

// REQ-550/M357 项目归属与继承 M2 存储层单测（Q-24 分层批③；详设 106 号 §五 M2）：
// 归属/解除/不存在 400/未归属存量不变/项目层继承转发/显式参数优先/批量应用幂等与
// 显式偏差保留/删工程 SET NULL/按工程过滤列表。零外部依赖。

import (
	"path/filepath"
	"testing"
)

func newProjectEngineeringTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// TestProjectEngineeringAssign 归属/解除往返 + 不存在工程 400 + 解除置 NULL（FK 兼容）。
func TestProjectEngineeringAssign(t *testing.T) {
	st := newProjectEngineeringTestStore(t)
	p, err := st.CreateProject(&Project{Name: "研发项目"})
	if err != nil {
		t.Fatal(err)
	}
	if p.EngineeringID != "" {
		t.Fatalf("新建项目应未归属: %q", p.EngineeringID)
	}
	eng, err := st.CreateEngineering(&Engineering{Name: "研发工程"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.SetProjectEngineering(p.ID, eng.ID)
	if err != nil || got.EngineeringID != eng.ID {
		t.Fatalf("归属失真: %+v %v", got, err)
	}
	// 不存在工程 → 400
	if _, err := st.SetProjectEngineering(p.ID, "nope"); err == nil {
		t.Fatal("归属不存在工程应 400")
	} else if he, ok := err.(*HTTPError); !ok || he.Status != 400 {
		t.Fatalf("应为人话 400: %v", err)
	}
	// 解除 → NULL（存回读出为空串；'' 会违反 FK，必须走 NULL）
	got2, err := st.SetProjectEngineering(p.ID, "")
	if err != nil || got2.EngineeringID != "" {
		t.Fatalf("解除失真: %+v %v", got2, err)
	}
	// 解除后再归属（循环验证 UPDATE NULL 列无残留）
	if _, err := st.SetProjectEngineering(p.ID, eng.ID); err != nil {
		t.Fatal(err)
	}
	// 删工程 → project.engineering_id SET NULL
	if err := st.DeleteEngineering(eng.ID); err != nil {
		t.Fatal(err)
	}
	p2, err := st.GetProject(p.ID)
	if err != nil || p2.EngineeringID != "" {
		t.Fatalf("删工程项目应脱钩: %+v %v", p2, err)
	}
}

// TestProjectInheritanceViaProject 归属项目建会话继承工程默认（写时复制）；未归属项目
// 建会话零值（存量逐字节不变）；显式参数优先；agent 直挂路径不受项目层影响。
func TestProjectInheritanceViaProject(t *testing.T) {
	st := newProjectEngineeringTestStore(t)
	kb, err := st.CreateKnowledgeBase(&KnowledgeBase{Name: "研发库"})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := st.CreateEngineering(&Engineering{Name: "w", DefaultKBID: kb.ID, DefaultProfileID: "prof-1"})
	if err != nil {
		t.Fatal(err)
	}
	assigned, _ := st.CreateProject(&Project{Name: "归属项目"})
	_, _ = st.SetProjectEngineering(assigned.ID, eng.ID)
	unassigned, _ := st.CreateProject(&Project{Name: "未归属项目"})

	// 归属项目建会话 → 继承
	c1, err := st.CreateConversation(&Conversation{Scope: "project", ProjectID: &assigned.ID})
	if err != nil {
		t.Fatal(err)
	}
	if c1.KBID == nil || *c1.KBID != kb.ID || !c1.EnableKB {
		t.Fatalf("归属项目会话应继承默认库: %+v", c1.KBID)
	}
	if c1.RuntimeProfileID == nil || *c1.RuntimeProfileID != "prof-1" || !c1.OntologyEnabled {
		t.Fatalf("归属项目会话应继承默认方案: %+v", c1.RuntimeProfileID)
	}
	// 未归属项目 → 零值（存量不变）
	c2, err := st.CreateConversation(&Conversation{Scope: "project", ProjectID: &unassigned.ID})
	if err != nil {
		t.Fatal(err)
	}
	if c2.KBID != nil || c2.EnableKB || c2.RuntimeProfileID != nil || c2.OntologyEnabled {
		t.Fatalf("未归属项目会话应零值: kb=%v prof=%v", c2.KBID, c2.RuntimeProfileID)
	}
	// 显式参数优先（前端兼容位——显式传参压过工程默认）
	other := "other-kb"
	c3, err := st.CreateConversation(&Conversation{Scope: "project", ProjectID: &assigned.ID, KBID: &other})
	if err != nil {
		t.Fatal(err)
	}
	if c3.KBID == nil || *c3.KBID != other {
		t.Fatalf("显式参数应优先: %v", c3.KBID)
	}
	// 工程直挂路径不受影响（回归 M1a）
	ag, err := st.CreateAgent(&Agent{Name: "a"})
	if err != nil {
		t.Fatal(err)
	}
	c4, err := st.CreateConversation(&Conversation{Scope: "agent", AgentID: &ag.ID, EngineeringID: &eng.ID})
	if err != nil {
		t.Fatal(err)
	}
	if c4.KBID == nil || *c4.KBID != kb.ID || c4.EngineeringID == nil || *c4.EngineeringID != eng.ID {
		t.Fatalf("直挂路径回归失败: %+v", c4.KBID)
	}
}

// TestApplyEngineeringDefaults 批量应用：补齐空行/显式偏差不覆写/重复执行幂等/未归属 400。
func TestApplyEngineeringDefaults(t *testing.T) {
	st := newProjectEngineeringTestStore(t)
	kb1, _ := st.CreateKnowledgeBase(&KnowledgeBase{Name: "库一"})
	kb2, _ := st.CreateKnowledgeBase(&KnowledgeBase{Name: "库二"})
	eng, _ := st.CreateEngineering(&Engineering{Name: "w", DefaultKBID: kb1.ID, DefaultProfileID: "prof-1"})
	p, _ := st.CreateProject(&Project{Name: "p"})
	// 会话先建于归属前（存量态：空行/显式绑定当前值/显式偏差）——归属后再应用
	empty, _ := st.CreateConversation(&Conversation{Scope: "project", ProjectID: &p.ID})
	onDefault, _ := st.CreateConversation(&Conversation{Scope: "project", ProjectID: &p.ID, KBID: &kb1.ID, RuntimeProfileID: &[]string{"prof-1"}[0]})
	deviated, _ := st.CreateConversation(&Conversation{Scope: "project", ProjectID: &p.ID, KBID: &kb2.ID, RuntimeProfileID: &[]string{"prof-x"}[0]})
	_ = onDefault
	_ = deviated
	if _, err := st.SetProjectEngineering(p.ID, eng.ID); err != nil {
		t.Fatal(err)
	}
	n, err := st.ApplyEngineeringDefaultsToProject(p.ID)
	if err != nil || n != 1 {
		t.Fatalf("应恰好补齐 1 行: n=%d err=%v", n, err)
	}
	got, _ := st.GetConversation(empty.ID)
	if got.KBID == nil || *got.KBID != kb1.ID || !got.EnableKB || got.RuntimeProfileID == nil || *got.RuntimeProfileID != "prof-1" {
		t.Fatalf("空行应补齐库+方案: %+v %+v", got.KBID, got.RuntimeProfileID)
	}
	dev, _ := st.GetConversation(deviated.ID)
	if dev.KBID == nil || *dev.KBID != kb2.ID {
		t.Fatalf("显式偏差不应覆写: %v", dev.KBID)
	}
	// 幂等：重复执行零变化
	n2, err := st.ApplyEngineeringDefaultsToProject(p.ID)
	if err != nil || n2 != 0 {
		t.Fatalf("重复执行应零变化: n=%d err=%v", n2, err)
	}
	// 工程默认换库后再应用：仍处旧默认绑定的行不可判定（无继承溯源列——106 号「仍处继承值」
	// 可判定集=空行∪等于当前默认；旧默认行与显式换绑同形）→ 不覆写，诚实边界落断言
	if _, err := st.UpdateEngineering(&Engineering{ID: eng.ID, Name: "w", DefaultKBID: kb2.ID}); err != nil {
		t.Fatal(err)
	}
	n3, err := st.ApplyEngineeringDefaultsToProject(p.ID)
	if err != nil || n3 != 0 {
		t.Fatalf("旧默认绑定行不可判定应不动: n=%d err=%v", n3, err)
	}
	ref, _ := st.GetConversation(empty.ID)
	if ref.KBID == nil || *ref.KBID != kb1.ID {
		t.Fatalf("旧行应保持原绑定: %v", ref.KBID)
	}
	// 未归属项目 → 400
	free, _ := st.CreateProject(&Project{Name: "free"})
	if _, err := st.ApplyEngineeringDefaultsToProject(free.ID); err == nil {
		t.Fatal("未归属项目应用应 400")
	}
}

// TestCreateProjectWithEngineering REQ-615-721e/M423-721e（121 号 §4.5-②）创建即归属：
// CreateProject 带 engineering_id 直插归属 → 立刻建项目会话拿到工程默认值（继承链全程生效，
// §6 R2 验收锚点的存储层对应）；指向不存在工程 → 400 人话；空/缺省存量行为不变。
func TestCreateProjectWithEngineering(t *testing.T) {
	st := newProjectEngineeringTestStore(t)
	kb, err := st.CreateKnowledgeBase(&KnowledgeBase{Name: "默认库"})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := st.CreateEngineering(&Engineering{Name: "w", DefaultKBID: kb.ID, DefaultProfileID: "prof-9"})
	if err != nil {
		t.Fatal(err)
	}
	// ① 创建即归属 → 立刻建项目会话继承默认值
	p, err := st.CreateProject(&Project{Name: "创建即归属", EngineeringID: eng.ID})
	if err != nil {
		t.Fatal(err)
	}
	if p.EngineeringID != eng.ID {
		t.Fatalf("创建即归属失真: %q", p.EngineeringID)
	}
	c, err := st.CreateConversation(&Conversation{Scope: "project", ProjectID: &p.ID})
	if err != nil {
		t.Fatal(err)
	}
	if c.KBID == nil || *c.KBID != kb.ID || !c.EnableKB || c.RuntimeProfileID == nil || *c.RuntimeProfileID != "prof-9" || !c.OntologyEnabled {
		t.Fatalf("创建即归属后新会话应继承工程默认: kb=%v prof=%v", c.KBID, c.RuntimeProfileID)
	}
	// ② engineering_id 指向不存在工程 → 400 人话（SetProjectEngineering 同语义）
	if _, err := st.CreateProject(&Project{Name: "坏归属", EngineeringID: "nope"}); err == nil {
		t.Fatal("指向不存在工程应 400")
	} else if he, ok := err.(*HTTPError); !ok || he.Status != 400 {
		t.Fatalf("应为人话 400: %v", err)
	}
	// ③ 空/缺省存量行为逐字节不变（未归属）
	free, err := st.CreateProject(&Project{Name: "未归属"})
	if err != nil || free.EngineeringID != "" {
		t.Fatalf("缺省应未归属: %+v %v", free.EngineeringID, err)
	}
}

// TestListProjectsByEngineering 按归属过滤列表（未归属不入结果）。
func TestListProjectsByEngineering(t *testing.T) {
	st := newProjectEngineeringTestStore(t)
	eng, _ := st.CreateEngineering(&Engineering{Name: "w"})
	pa, _ := st.CreateProject(&Project{Name: "A"})
	pb, _ := st.CreateProject(&Project{Name: "B"})
	_, _ = st.SetProjectEngineering(pa.ID, eng.ID)
	got, err := st.ListProjectsByEngineering(eng.ID)
	if err != nil || len(got) != 1 || got[0].ID != pa.ID {
		t.Fatalf("过滤失真: %v %v", got, err)
	}
	_ = pb
	// 全量列表含 engineering_id 字段往返
	all, err := st.ListProjects()
	if err != nil || len(all) != 2 {
		t.Fatalf("全量失真: %v", err)
	}
}
