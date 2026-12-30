-- 初始版本只新增对象。上线后向前追加迁移，回滚到空库须先导出客户和资金数据。
-- 帐号权限独立于 RouterAPI，管理员只通过本机命令创建。密码、会话令牌、兑换码不保存明文。
CREATE TABLE users (
 id serial PRIMARY KEY, email text UNIQUE NOT NULL, password text NOT NULL, admin boolean NOT NULL DEFAULT false,
 banned boolean NOT NULL DEFAULT false, concurrency int NOT NULL DEFAULT 2 CHECK(concurrency BETWEEN 1 AND 500),
 rpm int NOT NULL DEFAULT 30 CHECK(rpm BETWEEN 1 AND 10000),
 low_balance bigint NOT NULL DEFAULT 5000000 CHECK(low_balance>=0), reminded boolean NOT NULL DEFAULT false,
 created timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE sessions(token text PRIMARY KEY, uid int NOT NULL REFERENCES users, expires timestamptz NOT NULL);
CREATE TABLE email_codes(email text PRIMARY KEY, digest text NOT NULL, expires timestamptz NOT NULL);
CREATE TABLE settings (
 id boolean PRIMARY KEY DEFAULT true CHECK(id), registration text NOT NULL DEFAULT 'invite' CHECK(registration IN ('invite','open','closed')),
 announcement text NOT NULL DEFAULT '', purchase text NOT NULL DEFAULT '', site text NOT NULL DEFAULT 'TransferStation',
 capacity int NOT NULL DEFAULT 10 CHECK(capacity BETWEEN 1 AND 500), key_limit int NOT NULL DEFAULT 5 CHECK(key_limit BETWEEN 1 AND 100),
 key_concurrency int NOT NULL DEFAULT 2 CHECK(key_concurrency BETWEEN 1 AND 500),
 alert_count int NOT NULL DEFAULT 5 CHECK(alert_count BETWEEN 1 AND 10000)
);
INSERT INTO settings DEFAULT VALUES;
CREATE TABLE invitations(email text PRIMARY KEY);
CREATE TABLE blocked_ips(ip inet PRIMARY KEY);
CREATE TABLE audit_logs(id bigserial PRIMARY KEY, actor int NOT NULL REFERENCES users, action text NOT NULL, target text NOT NULL, created timestamptz NOT NULL DEFAULT now());
-- balance 包含在途冻结资金。金额一律为人民币微元，非负约束是资金安全的最后一道防线。
CREATE TABLE wallets(uid int PRIMARY KEY REFERENCES users,balance bigint NOT NULL DEFAULT 0, held bigint NOT NULL DEFAULT 0,
 CHECK(balance>=held AND held>=0 AND balance<=9000000000000000));
CREATE TABLE wallet_transactions(id bigserial PRIMARY KEY,uid int NOT NULL REFERENCES users,kind text NOT NULL,amount bigint NOT NULL,
 balance bigint NOT NULL, held bigint NOT NULL, reference text NOT NULL, reason text NOT NULL DEFAULT '',created timestamptz NOT NULL DEFAULT now(),
 UNIQUE(kind,reference));
CREATE INDEX ledger_owner ON wallet_transactions(uid,id DESC);
-- 外部付款凭证全局唯一，批量发码也是一笔确认订单，能单独跟踪每个码的去向。
CREATE TABLE payment_orders(reference text PRIMARY KEY,amount bigint NOT NULL CHECK(amount>0),quantity int NOT NULL CHECK(quantity BETWEEN 1 AND 100), created timestamptz NOT NULL DEFAULT now());
CREATE TABLE redemption_codes(id bigserial PRIMARY KEY,reference text NOT NULL REFERENCES payment_orders, digest text UNIQUE NOT NULL,
 uid int REFERENCES users, redeemed timestamptz, void boolean NOT NULL DEFAULT false, CHECK(NOT void OR uid IS NULL));
CREATE TABLE pricing_groups(id int PRIMARY KEY,name text UNIQUE NOT NULL,multiplier int NOT NULL CHECK(multiplier BETWEEN 1 AND 100000));
-- 倍率用万分比表示，避免使用浮点金额。
INSERT INTO pricing_groups VALUES (1,'标准',10000);
CREATE TABLE api_keys(id serial PRIMARY KEY,uid int NOT NULL REFERENCES users,digest text UNIQUE NOT NULL,name text NOT NULL,
 prefix text NOT NULL, active boolean NOT NULL DEFAULT true,deleted boolean NOT NULL DEFAULT false,group_id int NOT NULL DEFAULT 1 REFERENCES pricing_groups,
 quota bigint NOT NULL DEFAULT 0 CHECK(quota>=0),spent bigint NOT NULL DEFAULT 0,held bigint NOT NULL DEFAULT 0,
 created timestamptz NOT NULL DEFAULT now(),last_used timestamptz,CHECK(spent>=0 AND held>=0 AND (quota=0 OR spent+held<=quota)));
CREATE INDEX key_owner ON api_keys(uid);
-- 地址和 rp- 密钥由部署环境提供，后台只切换已批准的路由，避免任意地址接收内部密钥。
CREATE TABLE channels(id text PRIMARY KEY,active boolean NOT NULL DEFAULT true);
INSERT INTO channels VALUES ('router');
CREATE TABLE models(model text PRIMARY KEY, active boolean NOT NULL);
CREATE TABLE channel_models(channel text REFERENCES channels,model text REFERENCES models,PRIMARY KEY(channel,model));
-- 每次调整都插入版本。单价为微元（采购为对应币种的百万分之一）/百万 Token，汇率为每单位采购币种对应的人民币微元。
CREATE TABLE model_prices(id serial PRIMARY KEY,model text NOT NULL REFERENCES models, input bigint NOT NULL,cached bigint NOT NULL,output bigint NOT NULL,
 buy_input bigint NOT NULL,buy_cached bigint NOT NULL,buy_output bigint NOT NULL,currency text NOT NULL,fx bigint NOT NULL,
 context_limit int NOT NULL,output_limit int NOT NULL,compact boolean NOT NULL,created timestamptz NOT NULL DEFAULT now(),
 CHECK(input>0 AND cached BETWEEN 0 AND input AND output>0 AND buy_input>=0 AND buy_cached>=0 AND buy_output>=0 AND fx>0),
 CHECK(context_limit BETWEEN 1 AND 10000000 AND output_limit BETWEEN 1 AND context_limit));
CREATE INDEX latest_price ON model_prices(model,id DESC);
-- 请求状态同时作为结算幂等标记。pending 包括已发出但因进程意外退出未能获得最终用量的请求。
CREATE TABLE requests(id text PRIMARY KEY,uid int NOT NULL REFERENCES users,key_id int NOT NULL REFERENCES api_keys,
 price_id int NOT NULL REFERENCES model_prices, multiplier int NOT NULL,model text NOT NULL,endpoint text NOT NULL,
 state text NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','review','settled','released','loss')),
 status int NOT NULL DEFAULT 0, upstream_id text NOT NULL DEFAULT '',elapsed int NOT NULL DEFAULT 0,
 input int, cached int, output int, fee bigint NOT NULL DEFAULT 0,cost bigint, created timestamptz NOT NULL DEFAULT now());
CREATE INDEX requests_owner ON requests(uid,created DESC);
CREATE INDEX requests_age ON requests(created);
CREATE INDEX requests_recovery ON requests(created) WHERE state IN ('pending','review');
CREATE TABLE billing_reservations(request_id text PRIMARY KEY REFERENCES requests ON DELETE CASCADE,amount bigint NOT NULL CHECK(amount>0));
-- 响应编号在共享工作空间下必须唯一，冲突时拒绝后续引用，不能把归属转交给后来者。
CREATE TABLE response_bindings(digest text PRIMARY KEY,uid int REFERENCES users,model text NOT NULL,created timestamptz NOT NULL DEFAULT now());
-- 供应商账单与 RouterAPI 导出按自然日汇总核对。保留每日结算汇总以免请求明细到期影响长期财务统计。
CREATE TABLE reconciliation_records(day date PRIMARY KEY,actual bigint NOT NULL CHECK(actual>=0),router_tokens bigint NOT NULL CHECK(router_tokens>=0),note text NOT NULL);
CREATE TABLE daily_usage(day date PRIMARY KEY, tokens bigint NOT NULL, cost bigint NOT NULL, fee bigint NOT NULL);
