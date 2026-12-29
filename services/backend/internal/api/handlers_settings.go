// handlers_settings.go 配置面导入/导出（M23①，REQ-113 互补——配置面 vs 记录面）。
//
// GET  /api/settings/export → 四域配置 JSON（模型连接/智能体/项目/技能；key 脱敏不导出）
// POST /api/settings/import ← 同形态文件 → 按名去重保守导入（已存在跳过不覆盖；连接不带 key，
//
//	导入后需手工重录——脱敏导出的安全边界）
//
// 诚实边界：导出为换机/备份便利面非审计快照（不含对话/事件等记录面——REQ-113① 已有对话导出）；
// 连接密钥经 secrets.Box 加密落库，明文不出导出文件；内置助手/内置技能不入导出（平台自带随版本走）。
package api

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

const settingsExportFormat = "ontoagents-settings"

// settingsExportFormatLegacy REQ-539 平台更名前的导出格式值：导入侧继续接受旧导出文件（读旧写新）。
const settingsExportFormatLegacy = "multiagent-lab-settings"

type settingsExport struct {
	Format           string                   `json:"format"`
	Version          int                      `json:"version"`
	ExportedAt       string                   `json:"exported_at"`
	Counts           map[string]int           `json:"counts"`
	ModelConnections []*store.ModelConnection `json:"model_connections"`
	Agents           []*store.Agent           `json:"agents"`
	Projects         []*store.Project         `json:"projects"`
	Skills           []*store.Skill           `json:"skills"`
}

// exportSettings GET /api/settings/export：四域配置导出（key 脱敏）。
func (s *Server) exportSettings(w http.ResponseWriter, _ *http.Request) {
	out := &settingsExport{
		Format:     settingsExportFormat,
		Version:    1,
		ExportedAt: time.Now().UTC().Format(time.RFC3339),
		Counts:     map[string]int{},
	}
	if conns, err := s.Store.ListConnections(); err == nil {
		for _, c := range conns {
			// key 脱敏：明文/密文均不导出；has_key 标注原实例存有 key（导入后需重录）
			cc := *c
			cc.APIKey = ""
			cc.APIKeyHint = ""
			out.ModelConnections = append(out.ModelConnections, &cc)
		}
	}
	if agents, err := s.Store.ListAgents(); err == nil {
		for _, a := range agents {
			if a.IsBuiltin {
				continue // 内置助手随平台版本走，不入配置导出
			}
			out.Agents = append(out.Agents, a)
		}
	}
	if projects, err := s.Store.ListProjects(); err == nil {
		out.Projects = projects
	}
	if skills, err := s.Store.ListSkills(); err == nil {
		for _, sk := range skills {
			if sk.Builtin {
				continue
			}
			out.Skills = append(out.Skills, sk)
		}
	}
	out.Counts["model_connections"] = len(out.ModelConnections)
	out.Counts["agents"] = len(out.Agents)
	out.Counts["projects"] = len(out.Projects)
	out.Counts["skills"] = len(out.Skills)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=ontoagents-settings-%s.json", time.Now().UTC().Format("20060102-150405")))
	writeJSON(w, http.StatusOK, out)
}

type importSummary struct {
	Created int      `json:"created"`
	Skipped []string `json:"skipped"`
	Failed  int      `json:"failed"`
	Errors  []string `json:"errors,omitempty"`
}

// importSettings POST /api/settings/import：按名去重保守导入（已存在跳过不覆盖）。
func (s *Server) importSettings(w http.ResponseWriter, r *http.Request) {
	var in settingsExport
	if err := decodeJSON(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "导入文件解析失败: " + err.Error()})
		return
	}
	if in.Format != "" && in.Format != settingsExportFormat && in.Format != settingsExportFormatLegacy {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("format=%q 不是 %s 导出文件", in.Format, settingsExportFormat)})
		return
	}
	out := map[string]*importSummary{}
	sum := func(domain string) *importSummary {
		if out[domain] == nil {
			out[domain] = &importSummary{Skipped: []string{}}
		}
		return out[domain]
	}
	// REQ-660（REQ-411 售后）：导入提示——引用重映射的未命中项与机器相关域的手工挂接提醒
	hints := []string{}

	// ---- 模型连接（按名去重；不带 key 导入——脱敏边界，导入后需重录）----
	existingByName := map[string]bool{}
	if conns, err := s.Store.ListConnections(); err == nil {
		for _, c := range conns {
			existingByName[c.Name] = true
		}
	}
	for _, c := range in.ModelConnections {
		if c == nil || strings.TrimSpace(c.Name) == "" {
			continue
		}
		if existingByName[c.Name] {
			sum("model_connections").Skipped = append(sum("model_connections").Skipped, c.Name)
			continue
		}
		cc := *c
		cc.ID = "" // 新建重派 id
		cc.APIKey = ""
		cc.APIKeyHint = ""
		cc.HasKey = false
		cc.IsDefault = false // 默认位不迁移（导入侧以本机现状为准）
		if _, err := s.Store.CreateConnection(&cc, nil); err != nil {
			sum("model_connections").Failed++
			sum("model_connections").Errors = append(sum("model_connections").Errors, c.Name+": "+err.Error())
			continue
		}
		existingByName[c.Name] = true
		sum("model_connections").Created++
	}

	// ---- 技能（按名去重；内置不入）——先建：智能体的技能引用按名重映射依赖本表（REQ-660/REQ-411 售后）----
	localSkillID := map[string]string{} // 本地名 → 本地技能 id（重映射目标=新建 id 或既有同名实例 id）
	if skills, err := s.Store.ListSkills(); err == nil {
		for _, sk := range skills {
			localSkillID[sk.Name] = sk.ID
		}
	}
	skillRemap := map[string]string{} // 导入文件旧技能 id → 本地技能 id（找不到同名不映射——引用保持原值并提示）
	for _, sk := range in.Skills {
		if sk == nil || strings.TrimSpace(sk.Name) == "" || sk.Builtin {
			continue
		}
		if id, ok := localSkillID[sk.Name]; ok {
			skillRemap[sk.ID] = id
			sum("skills").Skipped = append(sum("skills").Skipped, sk.Name)
			continue
		}
		nsk := *sk
		nsk.ID = ""
		nsk.Builtin = false
		if _, err := s.Store.CreateSkill(&nsk); err != nil {
			sum("skills").Failed++
			sum("skills").Errors = append(sum("skills").Errors, sk.Name+": "+err.Error())
			continue
		}
		localSkillID[nsk.Name] = nsk.ID
		skillRemap[sk.ID] = nsk.ID
		sum("skills").Created++
	}

	// ---- 智能体（按名去重；内置行不导入）——技能引用按名重映射（REQ-660）----
	agentRemap := map[string]string{} // 导入文件旧智能体 id → 本地智能体 id（项目成员重映射依赖本表）
	agentNames := map[string]string{} // 本地名 → 本地 id
	if agents, err := s.Store.ListAgents(); err == nil {
		for _, a := range agents {
			agentNames[a.Name] = a.ID
		}
	}
	for _, a := range in.Agents {
		if a == nil || strings.TrimSpace(a.Name) == "" || a.IsBuiltin {
			continue
		}
		if id, ok := agentNames[a.Name]; ok {
			agentRemap[a.ID] = id
			sum("agents").Skipped = append(sum("agents").Skipped, a.Name)
			continue
		}
		na := *a
		na.ID = ""
		na.IsBuiltin = false
		na.McpServe = store.McpServe{} // 对外服务不随导入迁移（安全面：token 不跨机复制）
		if na.MaxIteration <= 0 {
			na.MaxIteration = 25
		}
		if na.RuntimeBackend == "" {
			na.RuntimeBackend = "inprocess"
		}
		// REQ-660：技能引用按名重映射；找不到同名的保持原值并提示（方案口径）
		for i, oldID := range na.Skills {
			if newID, ok := skillRemap[oldID]; ok {
				na.Skills[i] = newID
				continue
			}
			hints = append(hints, "智能体「"+a.Name+"」的技能引用 "+oldID+" 找不到同名技能——保持原值，导入后需手工挂接")
		}
		if _, err := s.Store.CreateAgent(&na); err != nil {
			sum("agents").Failed++
			sum("agents").Errors = append(sum("agents").Errors, a.Name+": "+err.Error())
			continue
		}
		agentNames[na.Name] = na.ID
		agentRemap[a.ID] = na.ID
		sum("agents").Created++
	}

	// ---- 项目（按名去重）——成员与协调者引用按名重映射后随项目落成员表（REQ-660）----
	projectNames := map[string]bool{}
	if projects, err := s.Store.ListProjects(); err == nil {
		for _, pj := range projects {
			projectNames[pj.Name] = true
		}
	}
	for _, pj := range in.Projects {
		if pj == nil || strings.TrimSpace(pj.Name) == "" {
			continue
		}
		if projectNames[pj.Name] {
			sum("projects").Skipped = append(sum("projects").Skipped, pj.Name)
			continue
		}
		np := *pj
		np.ID = ""
		// REQ-660：成员与协调者按名重映射。找不到同名的该成员不导入并提示——成员表 agent_id 带
		// 外键（001_init），悬空引用会让整表落库失败；「保持原值」只适用于无外键的技能引用。
		misses := map[string]bool{}
		remapOne := func(oldID string) string {
			if oldID == "" {
				return ""
			}
			if newID, ok := agentRemap[oldID]; ok {
				return newID
			}
			if !misses[oldID] {
				misses[oldID] = true
				hints = append(hints, "项目「"+pj.Name+"」的成员引用 "+oldID+" 找不到同名智能体——该成员未导入，需手工挂接")
			}
			return ""
		}
		coordID := remapOne(pj.Coordinator)
		memberIDs := make([]string, 0, len(pj.AgentIDs))
		for _, oldID := range pj.AgentIDs {
			if id := remapOne(oldID); id != "" {
				memberIDs = append(memberIDs, id)
			}
		}
		if _, err := s.Store.CreateProject(&np); err != nil {
			sum("projects").Failed++
			sum("projects").Errors = append(sum("projects").Errors, pj.Name+": "+err.Error())
			continue
		}
		// 成员表落库（成员行不在 project 主表——导出携带的 AgentIDs/Coordinator 重映射后在此还原）
		if len(memberIDs) > 0 || coordID != "" {
			members := make([]store.ProjectMember, 0, len(memberIDs)+1)
			seen := map[string]bool{}
			if coordID != "" {
				members = append(members, store.ProjectMember{AgentID: coordID, Role: "coordinator"})
				seen[coordID] = true
			}
			for _, id := range memberIDs {
				if seen[id] {
					continue
				}
				members = append(members, store.ProjectMember{AgentID: id, Role: "member"})
				seen[id] = true
			}
			if err := s.Store.SetProjectAgents(np.ID, members); err != nil {
				hints = append(hints, "项目「"+pj.Name+"」成员落库失败："+err.Error())
			}
		}
		projectNames[np.Name] = true
		sum("projects").Created++
	}

	// 机器相关域不随导入迁移——统一提示（REQ-660；key 脱敏边界此前已单提）
	hints = append(hints, "模型连接（key）与智能体的连接器/模型连接引用机器相关、不重映射——导入后按名在本机手工挂接")

	resp := map[string]any{"imported": out}
	if len(hints) > 0 {
		resp["hints"] = hints
	}
	writeJSON(w, http.StatusOK, resp)
}
