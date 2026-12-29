-- 096_direct_conversation_fallback（REQ-638-cf06/M446-cf06，124 号 §4.7 拍板③）：存量直挂对话回落——
-- scope=agent 且归属工程且未绑定任务的会话 engineering_id 置空，回落为普通智能体会话（出现在智能体页，
-- 数据不丢、不做兼容界面）。任务绑定会话（task_id 非空）与项目会话不受影响；旧「工作区直挂」形态自本
-- 迁移起不存在（T6 摘 REQ-583 追赶入口与直挂标注）。
UPDATE conversation SET engineering_id = NULL
 WHERE scope = 'agent' AND engineering_id IS NOT NULL AND task_id IS NULL;
