-- 显式截断和完整响应都可能交付 HTTP 200，也都可能因计量缺失进入待核。
-- limited 只标识上游确认的输出上限或内容过滤。它不授权扣款，也不代表客户端已收到终帧。
-- 旧记录缺少原始终态，尤其不能从 502 或已结算反推截断。默认 false 仅表示未记录截断。
-- 该列随请求明细清理，不改动流水和日汇总。回退应用时保留列，旧版本会将新截断误计为完成。
ALTER TABLE requests ADD COLUMN limited boolean NOT NULL DEFAULT false;
