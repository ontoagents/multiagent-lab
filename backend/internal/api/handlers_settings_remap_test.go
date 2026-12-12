package api

// REQ-660/REQ-411 售后（场景方案 §5.7）：设置导入建序＝技能→智能体→项目；按名重映射两类引用
// （智能体的技能引用、项目的成员与协调者引用）；找不到同名保持原值并提示；模型连接/连接器
// 机器相关不重映射、hints 提示手工挂接；同名跳过也映射到本地实例。

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

func TestSettingsImportReferenceRemap_Req660(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir + "/remap.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := &Server{Store: st, Mux: http.NewServeMux()}
	srv.Mux.HandleFunc("POST /api/settings/import", srv.importSettings)
	ts := httptest.NewServer(srv.Mux)
	defer ts.Close()

	// 本地既有同名技能（同名跳过——重映射目标应是既有实例而非新建）
	if _, err := st.CreateSkill(&store.Skill{Name: "既有技能", Instruction: "local", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{
		"format": "ontoagents-settings", "version": 1,
		"skills": []map[string]any{
			{"id": "sk-old-wf", "name": "软件交付", "instruction": "wf", "enabled": true},
			{"id": "sk-old-local", "name": "既有技能", "instruction": "dup", "enabled": true},
		},
		"agents": []map[string]any{
			{"id": "ag-old-lead", "name": "交付负责人", "instruction": "lead", "skills": []string{"sk-old-wf", "sk-old-local", "sk-nowhere"}},
			{"id": "ag-old-dev", "name": "软件开发", "instruction": "dev"},
		},
		"projects": []map[string]any{
			{"id": "pj-old-1", "name": "交付项目", "collab_mode": "agent_as_tool",
				"agent_ids": []string{"ag-old-lead", "ag-old-dev", "ag-nowhere"}, "coordinator": "ag-old-lead"},
		},
	}
	b, _ := json.Marshal(payload)
	resp, err := http.Post(ts.URL+"/api/settings/import", "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("导入失败: %d", resp.StatusCode)
	}
	var out struct {
		Imported map[string]*importSummary `json:"imported"`
		Hints    []string                  `json:"hints"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Imported["skills"].Created != 1 || len(out.Imported["skills"].Skipped) != 1 {
		t.Fatalf("技能应 1 建 1 跳: %+v", out.Imported["skills"])
	}
	if out.Imported["agents"].Created != 2 || out.Imported["projects"].Created != 1 {
		t.Fatalf("智能体/项目计数失真: %+v", out.Imported)
	}

	local := map[string]string{} // 本地名 → id
	agents, _ := st.ListAgents()
	for _, a := range agents {
		local[a.Name] = a.ID
	}
	skills, _ := st.ListSkills()
	skillID := map[string]string{}
	for _, sk := range skills {
		skillID[sk.Name] = sk.ID
	}
	// 技能引用重映射：占位 id → 本地新建 id；同名跳过 → 既有实例 id；找不到同名 → 保持原值
	lead, err := st.GetAgent(local["交付负责人"])
	if err != nil {
		t.Fatal(err)
	}
	if len(lead.Skills) != 3 || lead.Skills[0] != skillID["软件交付"] || lead.Skills[1] != skillID["既有技能"] || lead.Skills[2] != "sk-nowhere" {
		t.Fatalf("技能引用重映射失真: %v (本地 %v)", lead.Skills, skillID)
	}
	// 项目成员重映射：协调者与成员指向本地实例；找不到同名的该成员不导入（成员表 agent_id 带外键，
	// 悬空引用存不进去）——提示里说明
	members, err := st.ListProjectAgents(lookupProject(t, st, "交付项目"))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, m := range members {
		got[m.AgentID] = m.Role
	}
	if got[local["交付负责人"]] != "coordinator" || got[local["软件开发"]] != "member" || len(got) != 2 {
		t.Fatalf("成员重映射失真: %v (本地 %v)", got, local)
	}
	// 提示：两处未命中 + 机器相关域统一提示
	joined := strings.Join(out.Hints, "\n")
	if !strings.Contains(joined, "sk-nowhere") || !strings.Contains(joined, "ag-nowhere") || !strings.Contains(joined, "该成员未导入") {
		t.Fatalf("未命中引用应有提示: %v", out.Hints)
	}
	if !strings.Contains(joined, "机器相关") {
		t.Fatalf("机器相关域应有统一提示: %v", out.Hints)
	}
}

func lookupProject(t *testing.T, st *store.Store, name string) string {
	t.Helper()
	projects, err := st.ListProjects()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range projects {
		if p.Name == name {
			return p.ID
		}
	}
	t.Fatalf("缺项目 %s", name)
	return ""
}
