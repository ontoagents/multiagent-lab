-- 099 任务清单归属运行（REQ-668-79d0/M478-79d0）
-- conversation.todo_json 记最近一次写入它的运行 id：新用户轮开跑即把上一轮清单视为封存——
-- todo_write 的 patch 模式不再继承封存清单（新项不再叠加在旧待办上）、任务交付卡兜底
-- unfinished 只读本轮清单。''=归属未知（本迁移前的存量清单/非运行期写入）：新用户轮按封存
-- 处理，续跑（Resume/取消暂停/定时续跑）沿用。
ALTER TABLE conversation ADD COLUMN todo_run_id TEXT NOT NULL DEFAULT '';
