-- 商家是固定 RouterAPI 工作空间内获准销售的商业主体。这里只存稳定标识和展示资料，
-- 不存工作空间凭据、供应商 URL 或调度规则。商家暂停后保留订阅，客户仍可退订。
CREATE TABLE providers(
 id text PRIMARY KEY CHECK(id ~ '^[a-z][a-z0-9_-]{0,31}$' AND id <> 'station'),
 name text UNIQUE NOT NULL CHECK(length(name) BETWEEN 1 AND 48),
 description text NOT NULL DEFAULT '' CHECK(length(description) <= 300),
 active boolean NOT NULL DEFAULT false,
 created timestamptz NOT NULL DEFAULT now()
);
-- 同一客户对同一商家最多订阅一次。订阅仅授权参与比价，不产生周期费用。
CREATE TABLE provider_subscriptions(
 uid int NOT NULL REFERENCES users, provider text NOT NULL REFERENCES providers,
 created timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(uid,provider)
);
CREATE INDEX subscribers_by_provider ON provider_subscriptions(provider);

-- 旧密钥保留标准价，旧价格和历史绑定的 NULL 均表示原来的默认工作空间密钥。
-- 新报价沿用 model_prices 的金额单位、上界校验和不可变版本。请求仍只锁定一个 price_id。
ALTER TABLE api_keys ADD COLUMN market boolean NOT NULL DEFAULT false;
ALTER TABLE response_bindings ADD COLUMN provider text REFERENCES providers;
ALTER TABLE model_prices ADD COLUMN provider text REFERENCES providers,
 ADD COLUMN offered boolean NOT NULL DEFAULT true,
 ADD CONSTRAINT standard_always_offered CHECK(provider IS NOT NULL OR offered);
CREATE INDEX latest_offer ON model_prices(provider,model,id DESC);
-- 先取每家每种型号的最后一个版本，再判断是否在售。下架不允许旧版本重新生效。
CREATE VIEW current_prices AS
 SELECT DISTINCT ON(provider,model) * FROM model_prices ORDER BY provider,model,id DESC;

-- 目录与付费请求共用同一个销售范围。商家发布时复制标准型号的上限，平台改上限后
-- 旧报价暂时失效，待运营核对后另发版本，确保各商家按相同 Token 数量比较。
CREATE VIEW sellable_offers AS
 SELECT p.* FROM current_prices p
 JOIN current_prices base ON base.provider IS NULL AND base.model=p.model
 JOIN providers v ON v.id=p.provider AND v.active
 JOIN models m ON m.model=p.model AND m.active
 JOIN channel_models cm ON cm.model=p.model AND cm.channel='router'
 JOIN channels ch ON ch.id=cm.channel AND ch.active
 WHERE p.offered AND p.context_limit=base.context_limit AND p.output_limit=base.output_limit
 AND (NOT p.compact OR base.compact);
-- 启用商家前先升级全部实例。旧程序的价格查询不区分商家，发布第一条商家报价后
-- 不可直接回滚二进制。保留价格、请求和审计历史，恢复步骤见 docs/更新指南.md。
