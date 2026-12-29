-- 098 工程默认团队（REQ-661-4ae7/M469-4ae7，场景方案 §5.10）
-- 工程加一个可选项「默认团队」（指向一个项目）：建任务时工作目录为空、且该团队绑定了目录，则把
-- 团队目录预填为任务的工作目录（写时复制）；编排器的可指派清单把该团队及其成员置顶。
-- 引用列裸 TEXT 无 FK——沿 079/095 三个默认值列的 house style；团队被删除时由 DeleteProject
-- 同轮清空引用（不留悬空 id）。
ALTER TABLE engineering ADD COLUMN default_project_id TEXT NOT NULL DEFAULT '';
