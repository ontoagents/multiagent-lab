package api

// REQ-657-2230/M465-2230 父任务级过程视图与回放导出（场景方案 §5.4）：聚合视图、合并事件与导出三个只读
// 端点。导出沿既有回放信封（ontoagents-replay v1），可直接用轨迹抽屉的「导入回放」离线打开；跨会话的
// 审批与恢复动作不提供——回放只读。零迁移。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// taskProcess GET /api/tasks/{id}/process——节点表、聚合指标与导出闸。
func (s *Server) taskProcess(w http.ResponseWriter, r *http.Request) {
	p, err := s.Store.TaskProcess(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// taskProcessEvents GET /api/tasks/{id}/process/events——全家合并事件（时间正序）。默认只取关键事件类型；
// all=1 取全量；types=run.,tool.call 按类型前缀过滤（取代默认的关键类型集）；node=<节点 id> 只看该节点
// （node=__parent 只看编排器）。分页 offset/limit，单页上限见 store.ProcessEventMaxLimit。
func (s *Server) taskProcessEvents(w http.ResponseWriter, r *http.Request) {
	qv := r.URL.Query()
	q := store.ProcessEventQuery{
		NodeID: strings.TrimSpace(qv.Get("node")),
		All:    qv.Get("all") == "1" || qv.Get("all") == "true",
	}
	if ts := qv.Get("types"); ts != "" {
		for _, t := range strings.Split(ts, ",") {
			if t = strings.TrimSpace(t); t != "" {
				q.Types = append(q.Types, t)
			}
		}
	}
	q.Offset, _ = strconv.Atoi(qv.Get("offset"))
	q.Limit, _ = strconv.Atoi(qv.Get("limit"))
	page, err := s.Store.ListProcessEvents(r.PathValue("id"), q)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// taskProcessExport GET /api/tasks/{id}/process/export——全家回放文件。导出闸：父任务到整体确认或全部节点
// 终态后才可导出（进行中导出会得到永远不完整的文件），否则 409 人话。信封沿 ontoagents-replay v1：
// source 带任务 id 与标题，另附阶段表/节点表/编排器卡/事件计数（REQ-669 迭代——导入侧离线重建过程视图
// 的对等数据面）与保真度声明；events 每条带所属任务与节点。文件名 task-process-{任务 id}-{日期}.json。
func (s *Server) taskProcessExport(w http.ResponseWriter, r *http.Request) {
	proc, err := s.Store.TaskProcess(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if !proc.Exportable {
		writeJSON(w, http.StatusConflict, map[string]string{"error": proc.ExportBlocked})
		return
	}
	evs, err := s.Store.ListProcessEventsAll(proc.TaskID)
	if err != nil {
		writeErr(w, err)
		return
	}
	// fidelity 保真度自声明（与单 run 导出同口径，另给出运行数与未到终态的运行数——如实统计不虚构）
	fidelity := map[string]any{
		"message_delta": false, "model_step": false,
		"tool_result_truncated": false,
		"schema_versions":       []int{},
		"event_count":           len(evs),
		"runs":                  0, "unfinished_runs": 0,
	}
	runs := map[string]bool{}
	terminal := map[string]bool{}
	svSeen := map[int]bool{}
	svs := []int{}
	toolTruncated := false
	for _, e := range evs {
		switch e.Type {
		case "message.delta":
			fidelity["message_delta"] = true
		case "model.step":
			fidelity["model_step"] = true
		case "tool.result":
			var d map[string]any
			if json.Unmarshal([]byte(e.Data), &d) == nil {
				if t, ok := d["truncated"].(bool); ok && t {
					toolTruncated = true
				}
			}
		case "run.finished", "run.error", "run.interrupted":
			if e.RunID != "" {
				terminal[e.RunID] = true
			}
		}
		if e.RunID != "" {
			runs[e.RunID] = true
		}
		if e.SchemaVersion > 0 && !svSeen[e.SchemaVersion] {
			svSeen[e.SchemaVersion] = true
			svs = append(svs, e.SchemaVersion)
		}
	}
	fidelity["tool_result_truncated"] = toolTruncated
	fidelity["schema_versions"] = svs
	unfinished := 0
	for id := range runs {
		if !terminal[id] {
			unfinished++
		}
	}
	fidelity["runs"], fidelity["unfinished_runs"] = len(runs), unfinished

	source := map[string]any{
		"task_id": proc.TaskID, "title": proc.Title,
		"scope":  "task_process", // 全家合并（父任务编排器的会话＋各子任务的会话）
		"status": proc.Status, "run_count": len(runs),
	}
	envelope := map[string]any{
		"format":          "ontoagents-replay",
		"format_version":  1,
		"generated_at":    time.Now().UTC().Format(time.RFC3339),
		"generator":       "ontoagents",
		"source":          source,
		"fidelity":        fidelity,
		"stages":          proc.Stages,       // 阶段名与门控（过程视图分列头）
		"nodes":           proc.Nodes,        // 计划节点表（含 depends_on/负责人/起止）
		"orchestrator":    proc.Orchestrator, // 编排器卡（父任务自身会话）
		"event_count":     proc.EventCount,
		"key_event_count": proc.KeyEventCount,
		"events":          evs,
	}
	if proc.Metrics != nil {
		envelope["metrics"] = proc.Metrics
	}
	// REQ-671-220a：task_meta——「存为本地任务」实例化所需的任务面（剧本）：父任务描述/验收/工作目录＋
	// 负责人 id→名注册表（父任务与计划节点去重——导入侧映射 UI 的来源侧清单）＋工作流技能名（同名重映射
	// 键）。旧版文件无此段——导入侧诚实降级（描述/验收留空可补填，只依赖 plan_propose 事件照常实例化）。
	envelope["task_meta"] = s.replayTaskMeta(proc.TaskID)
	b, err := json.MarshalIndent(envelope, "", "  ")
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=task-process-%s-%s.json",
		sanitizeFilePart(proc.TaskID), time.Now().UTC().Format("20060102")))
	_, _ = w.Write(b)
}

// replayTaskMeta REQ-671-220a：回放文件 task_meta 段——「存为本地任务」实例化所需的任务面（剧本）。
// 负责人注册表＝父任务负责人＋计划各节点负责人（按 type+id 去重，parent 标注父任务行；名取本地实体的
// 现名——即来源环境的记忆快照，导入侧映射 UI 的来源侧显示依据）；实体已删除时 name 回落 id 如实显示。
// 计划原文不入 task_meta——计划全文在 plan_propose 事件 arguments 里（旧版文件同样可实例化的依据）。
func (s *Server) replayTaskMeta(taskID string) map[string]any {
	t, err := s.Store.GetTask(taskID)
	if err != nil {
		return map[string]any{}
	}
	meta := map[string]any{
		"title":          t.Title,
		"description":    t.Description,
		"acceptance":     t.Acceptance,
		"work_dir":       t.WorkDir,
		"skill_id":       t.SkillID,
		"parent_assignee": map[string]any{"assignee_type": t.AssigneeType, "assignee_id": t.AssigneeID},
	}
	if t.SkillID != "" {
		if sk, err := s.Store.GetSkill(t.SkillID); err == nil {
			meta["skill_name"] = sk.Name
		}
	}
	type assigneeRef struct {
		AssigneeType string `json:"assignee_type"`
		AssigneeID   string `json:"assignee_id"`
		Name         string `json:"name"`
		Parent       bool   `json:"parent,omitempty"`
	}
	var refs []assigneeRef
	seen := map[string]bool{}
	add := func(typ, id string, parent bool) {
		if strings.TrimSpace(id) == "" {
			return
		}
		if typ == "" {
			typ = store.AssigneeAgent
		}
		key := typ + ":" + id
		if seen[key] {
			if parent {
				for i := range refs {
					if refs[i].AssigneeType == typ && refs[i].AssigneeID == id {
						refs[i].Parent = true
					}
				}
			}
			return
		}
		seen[key] = true
		name := id
		switch typ {
		case store.AssigneeAgent:
			if a, err := s.Store.GetAgent(id); err == nil {
				name = a.Name
			}
		case store.AssigneeProject:
			if p, err := s.Store.GetProject(id); err == nil {
				name = p.Name
			}
		}
		refs = append(refs, assigneeRef{AssigneeType: typ, AssigneeID: id, Name: name, Parent: parent})
	}
	add(t.AssigneeType, t.AssigneeID, true)
	var plan store.StagePlan
	if len(t.Plan) > 0 && json.Unmarshal(t.Plan, &plan) == nil {
		for _, stg := range plan.Stages {
			for _, sub := range stg.Subtasks {
				add(sub.AssigneeType, sub.AssigneeID, false)
			}
		}
	}
	if refs == nil {
		refs = []assigneeRef{}
	}
	meta["assignees"] = refs
	return meta
}
