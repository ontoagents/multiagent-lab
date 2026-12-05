package store

// REQ-548/M355 工程领域容器存储（Q-24 分层批①；详设 106 号 §二/§五 M1a）。
// 工程=项目之上的领域实体：承载 KB 默认库/本体运行方案/默认智能体三项创建时默认值，
// 不插运行期合并链（模型四层/审批/context_mode/伴生四链零改动）。
// REQ-636-0ed0/M444-0ed0（124 号 §4.1/§4.7 D18）：自 workspace 更名——表/列/本文件
// （workspaces.go→engineerings.go，迁移 095）；JSON 标签等前后端 wire 键随 T3 前端同批切换。

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
)

func scanEngineering(row interface{ Scan(...any) error }) (*Engineering, error) {
	var w Engineering
	err := row.Scan(&w.ID, &w.Name, &w.Description, &w.DefaultKBID, &w.DefaultProfileID, &w.DefaultAgentID, &w.CreatedAt, &w.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &w, nil
}

const engineeringCols = `id, name, description, default_kb_id, default_profile_id, default_agent_id, created_at, updated_at`

// engineeringColsCounted REQ-613-b6cc/M421-b6cc（121 号 §4.5-①）＋REQ-636-0ed0/M444-0ed0 任务计数尾列：
// engineeringCols + 计数尾列（仅 ListEngineerings 使用，单条子查询出数，不做前端全量聚合）。
//   - task_active_count=顶层任务中 todo+in_progress 的个数（未开始+进行中）、task_waiting_count=顶层任务中
//     waiting 的个数——工程树徽标「N 进行中 · M 等你」与侧栏「等你」总数的唯一闭合路径（124 号 §4.5）。
//     只数顶层任务：父任务状态由子任务上卷（T7），连子任务一起数会重复计数。
//   - project_count/conv_count 为过渡别名（conv_count 口径=直挂会话 ∪ 归属项目会话）：前端 T3 切到任务
//     计数前仍读旧两列，REQ-641-0c2d T6 随过渡别名一并摘除。
const engineeringColsCounted = engineeringCols + `,
 (SELECT COUNT(*) FROM task t WHERE t.engineering_id = engineering.id AND t.parent_id IS NULL
   AND t.status IN ('todo','in_progress')) AS task_active_count,
 (SELECT COUNT(*) FROM task t WHERE t.engineering_id = engineering.id AND t.parent_id IS NULL
   AND t.status = 'waiting') AS task_waiting_count,
 (SELECT COUNT(*) FROM project pj WHERE pj.engineering_id = engineering.id) AS project_count,
 (SELECT COUNT(*) FROM conversation c LEFT JOIN project pj ON pj.id = c.project_id
   WHERE c.engineering_id = engineering.id OR pj.engineering_id = engineering.id) AS conv_count`

// ListEngineerings 返回全部工程（创建序；行含任务计数与过渡计数尾列——engineeringColsCounted）。
func (s *Store) ListEngineerings() ([]*Engineering, error) {
	rows, err := s.DB.Query(`SELECT ` + engineeringColsCounted + ` FROM engineering ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Engineering
	for rows.Next() {
		var w Engineering
		if err := rows.Scan(&w.ID, &w.Name, &w.Description, &w.DefaultKBID, &w.DefaultProfileID,
			&w.DefaultAgentID, &w.CreatedAt, &w.UpdatedAt, &w.TaskActiveCount, &w.TaskWaitingCount,
			&w.ProjectCount, &w.ConvCount); err != nil {
			return nil, err
		}
		out = append(out, &w)
	}
	return out, rows.Err()
}

// GetEngineering 按 ID 查询。
func (s *Store) GetEngineering(id string) (*Engineering, error) {
	row := s.DB.QueryRow(`SELECT `+engineeringCols+` FROM engineering WHERE id = ?`, id)
	w, err := scanEngineering(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return w, err
}

// CreateEngineering 新建工程。
func (s *Store) CreateEngineering(w *Engineering) (*Engineering, error) {
	if w.ID == "" {
		w.ID = NewID()
	}
	if w.Name == "" {
		return nil, &HTTPError{Status: 400, Msg: "name required"}
	}
	_, err := s.DB.Exec(`INSERT INTO engineering (`+engineeringCols+`) VALUES (?,?,?,?,?,?,?,?)`,
		w.ID, w.Name, w.Description, w.DefaultKBID, w.DefaultProfileID, w.DefaultAgentID, now(), now())
	if err != nil {
		return nil, err
	}
	return s.GetEngineering(w.ID)
}

// UpdateEngineering 更新名称/描述/默认值（全量覆盖；updated_at 刷新触发乐观锁基线）。
func (s *Store) UpdateEngineering(w *Engineering) (*Engineering, error) {
	if w.Name == "" {
		return nil, &HTTPError{Status: 400, Msg: "name required"}
	}
	res, err := s.DB.Exec(`UPDATE engineering SET name=?, description=?, default_kb_id=?, default_profile_id=?, default_agent_id=?, updated_at=? WHERE id=?`,
		w.Name, w.Description, w.DefaultKBID, w.DefaultProfileID, w.DefaultAgentID, now(), w.ID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetEngineering(w.ID)
}

// DeleteEngineering 删除工程。REQ-636-0ed0/M444-0ed0 前置校验（124 号 §4.7 删除语义）：名下有未完结任务
// （todo/in_progress/waiting）则 409 拒绝——先完成或取消任务，防任务清单静默丢失；已完结任务随工程级联
// 删除（task.engineering_id ON DELETE CASCADE）。直挂对话经 FK ON DELETE SET NULL 回落智能体页
// （消息资产保留，Q-24 拍板采建议默认；对照 project CASCADE——对话含消息资产更保守）。
func (s *Store) DeleteEngineering(id string) error {
	if n, err := s.CountUnfinishedTasks(id); err != nil {
		return err
	} else if n > 0 {
		return &HTTPError{Status: http.StatusConflict, Msg: fmt.Sprintf("engineering has %d unfinished tasks", n)}
	}
	res, err := s.DB.Exec(`DELETE FROM engineering WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ApplyEngineeringDefaultsToDirectConversations REQ-583/M398：「应用到直挂会话」幂等批量——
// 沿 ApplyEngineeringDefaultsToProject 先例（同构判定：只覆写 KB/方案仍为空的直挂会话行=创建时
// 继承值未被显式覆盖；不复活显式关闭的 chip——enable_kb 不在此处强行开启空 KB 场景）。
// 返回补齐会话数；「改默认不自动追溯已建会话」拍板不反转——追赶必须是用户显式动作（本端点即显式动作）。
func (s *Store) ApplyEngineeringDefaultsToDirectConversations(engineeringID string) (int, error) {
	eng, err := s.GetEngineering(engineeringID)
	if err != nil {
		return 0, err
	}
	convs, err := s.ListConversations(ConversationFilter{EngineeringID: engineeringID, ExcludeTaskBound: true})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, c := range convs {
		changed := false
		if (c.KBID == nil || *c.KBID == "") && eng.DefaultKBID != "" {
			if _, kerr := s.GetKnowledgeBase(eng.DefaultKBID); kerr == nil {
				if _, uerr := s.DB.Exec(`UPDATE conversation SET kb_id=?, enable_kb=1, updated_at=? WHERE id=?`, eng.DefaultKBID, now(), c.ID); uerr == nil {
					changed = true
				}
			}
		}
		if (c.RuntimeProfileID == nil || *c.RuntimeProfileID == "") && eng.DefaultProfileID != "" {
			if _, uerr := s.DB.Exec(`UPDATE conversation SET runtime_profile_id=?, ontology_enabled=1, updated_at=? WHERE id=?`, eng.DefaultProfileID, now(), c.ID); uerr == nil {
				changed = true
			}
		}
		if changed {
			n++
		}
	}
	return n, nil
}

// CountStaleDirectDefaults REQ-583/M398 第一小步：直挂会话中 KB/方案仍为空（创建时默认值未被
// 覆写）的个数——「区内 N 个直挂会话中 M 个仍为创建时默认值」作用范围提示数据源（零写操作）。
func (s *Store) CountStaleDirectDefaults(engineeringID string) (total int, stale int, err error) {
	convs, err := s.ListConversations(ConversationFilter{EngineeringID: engineeringID, ExcludeTaskBound: true})
	if err != nil {
		return 0, 0, err
	}
	total = len(convs)
	for _, c := range convs {
		if (c.KBID == nil || *c.KBID == "") && (c.RuntimeProfileID == nil || *c.RuntimeProfileID == "") {
			stale++
		}
	}
	return total, stale, nil
}
