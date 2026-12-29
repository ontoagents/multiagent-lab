-- REQ-633-3e1c/M441：外部运行时文件系统访问开关（agent.external_fs_access）。
-- 默认 0（关）——开则外部 ACP 后端（deepseek-harness-acp 等）以绑定目录为工作目录
-- （workspace-write 预设）直接读写，越权动作经 request_permission 回平台审批；
-- 关（存量）=无 cwd、权限沿 read-only→审批闭环口径。界面标注「外部运行时可读写该目录」。
ALTER TABLE agent ADD COLUMN external_fs_access BOOLEAN NOT NULL DEFAULT 0;
