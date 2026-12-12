package store

// REQ-548/M355 工程领域容器存储（Q-24 分层批①；详设 106 号 §二/§五 M1a）。
// 工程=项目之上的领域实体：承载 KB 默认库/本体运行方案/默认智能体三项创建时默认值，
// 不插运行期合并链（模型四层/审批/context_mode/伴生四链零改动）。
// REQ-636-0ed0/M444-0ed0（124 号 §4.1/§4.7 D18）：自 workspace 更名——表/列/本文件
// （workspaces.go→engineerings.go，迁移 095）；wire 键已随 REQ-638-cf06 T3 切至 engineering_id，
// 旧键别名随 REQ-641-0c2d T6 摘除。

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
)

func scanEngineering(row interface{ Scan(...any) error }) (*Engineering, error) {
	var w Engineering
	err := row.Scan(&w.ID, &w.Name, &w.Description, &w.DefaultKBID, &w.DefaultProfileID, &w.DefaultAgentID, &w.DefaultProjectID, &w.CreatedAt, &w.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &w, nil
}

const engineeringCols = `id, name, description, default_kb_id, default_profile_id, default_agent_id, default_project_id, created_at, updated_at`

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
			&w.DefaultAgentID, &w.DefaultProjectID, &w.CreatedAt, &w.UpdatedAt, &w.TaskActiveCount, &w.TaskWaitingCount,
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

// CreateEngineering 新建工程。default_project_id（REQ-661-4ae7 可选「默认团队」）非空时校验项目存在。
func (s *Store) CreateEngineering(w *Engineering) (*Engineering, error) {
	if w.ID == "" {
		w.ID = NewID()
	}
	if w.Name == "" {
		return nil, &HTTPError{Status: 400, Msg: "name required"}
	}
	if err := s.checkEngineeringDefaultProject("", w.DefaultProjectID); err != nil {
		return nil, err
	}
	_, err := s.DB.Exec(`INSERT INTO engineering (`+engineeringCols+`) VALUES (?,?,?,?,?,?,?,?,?)`,
		w.ID, w.Name, w.Description, w.DefaultKBID, w.DefaultProfileID, w.DefaultAgentID, w.DefaultProjectID, now(), now())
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
	if err := s.checkEngineeringDefaultProject(w.ID, w.DefaultProjectID); err != nil {
		return nil, err
	}
	res, err := s.DB.Exec(`UPDATE engineering SET name=?, description=?, default_kb_id=?, default_profile_id=?, default_agent_id=?, default_project_id=?, updated_at=? WHERE id=?`,
		w.Name, w.Description, w.DefaultKBID, w.DefaultProfileID, w.DefaultAgentID, w.DefaultProjectID, now(), w.ID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetEngineering(w.ID)
}

// checkEngineeringDefaultProject 工程「默认团队」引用校验（REQ-661-4ae7）：空=未设；非空须指向存在的项目
// （人话 400 优先于悬空引用兜底）。团队被删后留下的悬空引用不算新指派——原值保存不被阻断，静默回落零值。
func (s *Store) checkEngineeringDefaultProject(engineeringID, projectID string) error {
	if projectID == "" {
		return nil
	}
	_, err := s.GetProject(projectID)
	if err == nil {
		return nil
	}
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	if cur, err := s.GetEngineering(engineeringID); err == nil && cur.DefaultProjectID == projectID {
		return nil
	}
	return &HTTPError{Status: 400, Msg: "default_project_id not found"}
}

// EngineeringDefaultProjectDir 工程「默认团队」的绑定目录（REQ-661-4ae7 目录预填的数据源）：工程设了
// 默认团队、该项目存在且绑定了目录 → 返回目录；否则空。
func (s *Store) EngineeringDefaultProjectDir(eng *Engineering) string {
	if eng == nil || eng.DefaultProjectID == "" {
		return ""
	}
	p, err := s.GetProject(eng.DefaultProjectID)
	if err != nil || p == nil || p.LocalDir == "" {
		return ""
	}
	return p.LocalDir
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
