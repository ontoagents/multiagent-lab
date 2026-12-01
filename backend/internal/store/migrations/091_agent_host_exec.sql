-- REQ-630-041f/M438：主机命令执行显式开关（agent.host_exec）。
-- 默认 0（关）——存量 Agent 零变化；进程内装配 run_command 的三前置之一
-- （开关✅/绑定目录✅/审批 danger|all✅，缺一不装配；沙箱执行世界 SANDBOX_EXEC_WORLD=1
-- 既有口径完全不变——世界内不看本开关）。**主机形态不是沙箱**：只靠开关+审批+cmdGuard 兜底。
ALTER TABLE agent ADD COLUMN host_exec BOOLEAN NOT NULL DEFAULT 0;
