-- REQ-636-0ed0/M444-0ed0 工程更名（后端）＋任务实体（124 号 §4.1/§4.7 D18；01 §3.34）。
-- ① workspace→engineering 更名（T1 后端层；前端模块 T3、语义收口 T6 随层跟进）：
--    表 workspace→engineering；conversation/project/notebook/memory 四表归属列 workspace_id→engineering_id；
--    索引 idx_memory_workspace→idx_memory_engineering。外键策略逐条不变（SET NULL×3／memory CASCADE）
--    ——SQLite ≥3.25 的 RENAME 在 foreign_keys=ON 下同步改写各表 REFERENCES 子句，行为由迁移单测锁定。
--    历史迁移 079/080/081/082 原文不回改（迁移文件是不可变历史）。
-- ② 任务实体（目标态；parent_id/stage_no/kind/plan 四列 T1 随表预留、T7 才启用语义）：
--    task／task_comment／task_status_log 三表＋conversation.task_id 反向指针（SET NULL=删任务解绑会话）。
-- ③ 归属列 ALTER … ADD COLUMN … REFERENCES 沿 079/081 先例。
ALTER TABLE workspace RENAME TO engineering;
ALTER TABLE conversation RENAME COLUMN workspace_id TO engineering_id;
ALTER TABLE project RENAME COLUMN workspace_id TO engineering_id;
ALTER TABLE notebook RENAME COLUMN workspace_id TO engineering_id;
ALTER TABLE memory RENAME COLUMN workspace_id TO engineering_id;
DROP INDEX IF EXISTS idx_memory_workspace;
CREATE INDEX IF NOT EXISTS idx_memory_engineering ON memory(engineering_id, status);

CREATE TABLE IF NOT EXISTS task (
  id TEXT PRIMARY KEY,
  engineering_id TEXT NOT NULL REFERENCES engineering(id) ON DELETE CASCADE,
  title TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  acceptance TEXT NOT NULL DEFAULT '[]',
  status TEXT NOT NULL DEFAULT 'todo' CHECK (status IN ('todo','in_progress','waiting','done','cancelled')),
  waiting_kind TEXT NOT NULL DEFAULT '' CHECK (waiting_kind IN ('','question','approval','decision','deliverable','failed')),
  assignee_type TEXT NOT NULL CHECK (assignee_type IN ('agent','project')),
  assignee_id TEXT NOT NULL,
  confirm_mode TEXT NOT NULL DEFAULT 'manual' CHECK (confirm_mode IN ('manual','auto')),
  work_dir TEXT NOT NULL DEFAULT '',
  conversation_id TEXT NOT NULL DEFAULT '',
  deliverable TEXT NOT NULL DEFAULT '',
  wake_count INTEGER NOT NULL DEFAULT 0,
  parent_id TEXT REFERENCES task(id) ON DELETE CASCADE,
  stage_no INTEGER NOT NULL DEFAULT 0,
  kind TEXT NOT NULL DEFAULT '',
  plan TEXT NOT NULL DEFAULT '',
  position REAL NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  done_at TEXT NOT NULL DEFAULT '',
  cancelled_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_task_eng_status ON task(engineering_id, status);
CREATE INDEX IF NOT EXISTS idx_task_parent ON task(parent_id);

-- 任务评论（时间线「评论」条目；trigger 触发运行的语义随 REQ-637 任务运行接线）
CREATE TABLE IF NOT EXISTS task_comment (
  id TEXT PRIMARY KEY,
  task_id TEXT NOT NULL REFERENCES task(id) ON DELETE CASCADE,
  content TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_task_comment_task ON task_comment(task_id, created_at);

-- 任务状态记录（时间线「状态记录」条目；状态只经转移表 NextStatus 改写，每次转移落一行）
CREATE TABLE IF NOT EXISTS task_status_log (
  id TEXT PRIMARY KEY,
  task_id TEXT NOT NULL REFERENCES task(id) ON DELETE CASCADE,
  from_status TEXT NOT NULL,
  to_status TEXT NOT NULL,
  waiting_kind TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '',
  run_id TEXT NOT NULL DEFAULT '',
  actor TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_task_status_log_task ON task_status_log(task_id, created_at);

-- 会话→任务反向指针（运行联动、项目页徽标、智能体页过滤的唯一判据；删任务=会话解绑不删会话）
ALTER TABLE conversation ADD COLUMN task_id TEXT NULL REFERENCES task(id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS idx_conversation_task ON conversation(task_id);
