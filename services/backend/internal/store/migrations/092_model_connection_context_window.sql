-- REQ-631-2cea/M439：模型连接上下文窗口声明（context_window_tokens）。
-- NULL=未声明（按模型名前缀预设表回落，未知→128k）；声明后 standard 档预算
-- = min(0.8×W, W−输出预留−64k) 且下限 24000（不劣于存量 24k 固定值）。
ALTER TABLE model_connection ADD COLUMN context_window_tokens INTEGER;
