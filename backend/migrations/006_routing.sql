-- 扩展已发布的密钥和账单，旧密钥继续按原模式择价，旧请求与响应指向历史工作空间。
-- revision 与模型权限在同一行比较，避免目录预检期间规则变更后按旧限制冻结。
ALTER TABLE api_keys
 ADD COLUMN routing jsonb NOT NULL DEFAULT '{}'::jsonb CHECK(jsonb_typeof(routing)='object'),
 ADD COLUMN routing_revision integer NOT NULL DEFAULT 0 CHECK(routing_revision>=0);

-- 历史行的空策略表示未采集，不能当作发生过自动切换。内部线路号与凭据代次仅供运营追溯。
-- 不把凭据、地址、提示词或完整的客户规则复制到请求。NULL 线路号表示原环境授权。
ALTER TABLE requests
 ADD COLUMN route_id text REFERENCES upstream_routes(id),
 ADD COLUMN route_generation integer NOT NULL DEFAULT 0,
 ADD COLUMN route_strategy text NOT NULL DEFAULT '' CHECK(route_strategy IN ('','standard','price','priority','quality')),
 ADD COLUMN route_reason text NOT NULL DEFAULT '' CHECK(route_reason IN ('','standard','price','priority','quality','fallback','bound')),
 ADD COLUMN route_revision integer NOT NULL DEFAULT 0,
 ADD COLUMN route_switched boolean NOT NULL DEFAULT false,
 -- 技术结果在首次结束时写一次，NULL 表示不纳入近期质量。人工补账不改写当时的信号。
 ADD COLUMN route_ok boolean;
CREATE INDEX requests_route_recent ON requests(route_id,route_generation,created DESC) WHERE route_id IS NOT NULL;
CREATE INDEX requests_price_recent ON requests(price_id,created DESC);

-- 前序响应在同一客户、型号与商家之外还需命中原线路和凭据代次。旧绑定仅可由原环境池使用。
ALTER TABLE response_bindings
 ADD COLUMN route_id text REFERENCES upstream_routes(id),
 ADD COLUMN route_generation integer NOT NULL DEFAULT 0;

-- 仅保存当前线路代次的被动故障状态。GET 成功不能抹去 POST 连续失败，反之亦然。
-- 每个线路号至多一行，旧凭据的在途结果不得覆盖新代次的健康状态。失败窗口、冷却时间以数据库时钟为准。
CREATE TABLE route_health(
 route_id text PRIMARY KEY REFERENCES upstream_routes(id),
 generation integer NOT NULL CHECK(generation>0),
 catalog_failures integer NOT NULL DEFAULT 0 CHECK(catalog_failures>=0),
 call_failures integer NOT NULL DEFAULT 0 CHECK(call_failures>=0),
 catalog_at timestamptz,
 call_at timestamptz,
 cooldown_until timestamptz
);
-- 启用新限制或直连线路后，旧网关无法执行这些约束。恢复应保留所有新表和密钥材料，
-- 在暂停写入、排空在途请求并核账后使用能读取此版本的程序。
