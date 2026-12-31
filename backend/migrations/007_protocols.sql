-- 已登记线路和历史调用此前只使用 Responses。新增列的默认值保留原密钥、代次和会话，
-- 不改写密文与预留。运营首次选择新协议前先升级所有实例，避免旧网关误用原有认证头。
ALTER TABLE upstream_routes
 ADD COLUMN protocol text NOT NULL DEFAULT 'responses'
 CHECK(protocol IN ('responses','chat','messages')),
 ADD CONSTRAINT compact_requires_responses CHECK(NOT compact OR protocol='responses');

-- endpoint 保留客户实际请求路径。单独保存冻结时选中的上游协议，用于后台核账，
-- 后续线路换协议时历史记录保持不变。回滚时保留该列和审计，不能把新协议线路交给旧网关。
ALTER TABLE requests
 ADD COLUMN upstream_protocol text NOT NULL DEFAULT 'responses'
 CHECK(upstream_protocol IN ('responses','chat','messages'));

-- 按次冻结本次调用真实传出的输出上限（Token），供自动结算和人工核对执行同一边界。
-- 旧请求没有保存客户端的较小上限，保留 NULL，核对时沿用冻结价格版本的模型输出上限和原冻结额。
ALTER TABLE billing_reservations
 ADD COLUMN output_limit integer CHECK(output_limit BETWEEN 1 AND 10000000);
