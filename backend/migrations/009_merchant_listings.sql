-- 商家提交的是提案。审批通过前或排期到达前不创建 model_prices 版本，现有价格视图、
-- 会话和账单继续引用原版本。历史商家没有默认属主，迁移不生成任何提案或新计费数据。
CREATE TABLE merchant_proposals (
 id serial PRIMARY KEY,
 application_id int NOT NULL REFERENCES merchant_applications,
 model text NOT NULL REFERENCES models,
 -- 提交时冻结平台规格版本和本站原报价版本。首次上架没有后者，不能把 0 当价格版本。
 base_id int NOT NULL REFERENCES model_prices,
 base_compact boolean NOT NULL,
 current_id int REFERENCES model_prices,
 kind text NOT NULL CHECK(kind IN ('listing','relist','increase','decrease','delist')),
 -- 每百万 Token 的人民币微元。定时任务再次核对版本与授权，不接受客户端计算的涨幅。
 input bigint NOT NULL CHECK(input BETWEEN 1 AND 9000000000000000),
 cached bigint NOT NULL CHECK(cached BETWEEN 0 AND input),
 output bigint NOT NULL CHECK(output BETWEEN 1 AND 9000000000000000),
 requires_review boolean NOT NULL,
 delay_hours smallint NOT NULL CHECK(delay_hours IN (0,3)),
 status text NOT NULL CHECK(status IN ('pending','scheduled','published','rejected','withdrawn','cancelled','stale')),
 created timestamptz NOT NULL DEFAULT clock_timestamp(),
 reviewed_by int REFERENCES users,
 reviewed_at timestamptz,
 effective_at timestamptz,
 published_at timestamptz,
 price_id int UNIQUE REFERENCES model_prices,
 closed_by int REFERENCES users,
 reason text NOT NULL DEFAULT '' CHECK(length(reason)<=500),
 CHECK((kind='listing')=(current_id IS NULL)),
 CHECK(kind NOT IN ('listing','relist') OR requires_review),
 CHECK(kind<>'increase' OR delay_hours=3),
 CHECK(kind NOT IN ('listing','decrease','delist') OR delay_hours=0),
 CHECK((reviewed_at IS NULL)=(reviewed_by IS NULL)),
 CHECK(status<>'pending' OR (requires_review AND effective_at IS NULL AND reviewed_by IS NULL)),
 CHECK(status NOT IN ('scheduled','published') OR
       (effective_at IS NOT NULL AND (NOT requires_review OR reviewed_by IS NOT NULL))),
 CHECK(effective_at IS NULL OR effective_at>=coalesce(reviewed_at,created)+delay_hours*interval '1 hour'),
 CHECK((status='published')=(price_id IS NOT NULL)),
 CHECK((status='published')=(published_at IS NOT NULL)),
 CHECK(published_at IS NULL OR published_at>=effective_at)
);

-- 同一次授权的同一型号只有一个在途提案。商家先撤回才能重新提交，审核员不会误批修改后的内容。
CREATE UNIQUE INDEX merchant_proposal_open ON merchant_proposals(application_id,model)
 WHERE status IN ('pending','scheduled');
CREATE INDEX merchant_proposal_due ON merchant_proposals(effective_at,id) WHERE status='scheduled';
CREATE INDEX merchant_proposal_history ON merchant_proposals(application_id,id DESC);
CREATE INDEX merchant_proposal_review ON merchant_proposals(status,id DESC);
CREATE INDEX merchant_proposal_reference ON merchant_proposals(model) WHERE status IN ('pending','scheduled');

-- 仅运营能为首次上架和重新上架填写采购条件。独立保存以免商家查询带回采购成本。
-- 采购单价为对应币种的百万分之一/百万 Token，fx 为每单位采购币种折合的人民币微元。
CREATE TABLE merchant_procurement (
 proposal_id int PRIMARY KEY REFERENCES merchant_proposals,
 currency text NOT NULL CHECK(currency IN ('CNY','USD')),
 fx bigint NOT NULL CHECK(fx BETWEEN 1 AND 9000000000000000 AND (currency<>'CNY' OR fx=1000000)),
 buy_input bigint NOT NULL CHECK(buy_input BETWEEN 0 AND 9000000000000000),
 buy_cached bigint NOT NULL CHECK(buy_cached BETWEEN 0 AND 9000000000000000),
 buy_output bigint NOT NULL CHECK(buy_output BETWEEN 0 AND 9000000000000000),
 compact boolean NOT NULL
);

-- 回退需先停写并清点待审、排期和历史版本。不得删提案或覆盖有效报价去适配旧版服务。
