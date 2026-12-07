-- REQ-632-98e1/M440：平台基础 harness 提示词开关（agent.use_base_prompt）。
-- 默认 1（开）——存量 Agent 系统提示词前置平台内置四段（环境/工具纪律/输出纪律/平台资产入口，
-- 带 harness_prompt_version）；instructionSegments 新增 source=base_prompt 段可见；关闭=行为回归
-- 存量（用户指令逐字不变）。AGENTS.md 链不依赖本开关（有绑定目录即注入，source=agentsmd）。
ALTER TABLE agent ADD COLUMN use_base_prompt BOOLEAN NOT NULL DEFAULT 1;
