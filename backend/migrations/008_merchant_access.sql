-- 商家入驻仅授予本账号提交报价的资格。既有商家、上游授权和历史客户不会自动建立关联。
-- 每次申请产生独立的授权代次 id。撤销后保留原归属和审计，新申请不得恢复旧代次的待发布报价。
-- 业务说明只供申请人和审核人员查看。有效上游凭据、商家对外简介、采购成本均不属于本表。
CREATE TABLE merchant_applications (
 id serial PRIMARY KEY,
 uid int NOT NULL REFERENCES users,
 name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 48),
 description text NOT NULL CHECK (length(btrim(description)) BETWEEN 1 AND 300),
 authorized boolean NOT NULL CHECK (authorized),
 status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','rejected','withdrawn','revoked')),
 provider text REFERENCES providers,
 reason text NOT NULL DEFAULT '' CHECK (length(reason)<=300),
 created timestamptz NOT NULL DEFAULT now(),
 withdrawn timestamptz,
 reviewed timestamptz,
 reviewed_by int REFERENCES users,
 revoked timestamptz,
 revoked_by int REFERENCES users,
 -- 审核、撤销必须由其他账号执行。撤销保留原审核人的记录，不把撤销原因误写成拒绝原因。
 CHECK (reviewed_by<>uid AND revoked_by<>uid),
 CHECK ((provider IS NOT NULL)=(status IN ('approved','revoked'))),
 CHECK ((withdrawn IS NOT NULL)=(status='withdrawn')),
 CHECK ((reviewed IS NOT NULL)=(status IN ('approved','rejected','revoked'))),
 CHECK ((reviewed_by IS NOT NULL)=(reviewed IS NOT NULL)),
 CHECK ((revoked IS NOT NULL)=(status='revoked')),
 CHECK ((revoked_by IS NOT NULL)=(revoked IS NOT NULL)),
 CHECK (CASE WHEN status IN ('rejected','revoked') THEN btrim(reason)<>'' ELSE reason='' END)
);

-- 唯一约束在多实例并发申请或抢占同一授权池时兜底。退出、拒绝或撤销只释放有效资格。
CREATE UNIQUE INDEX merchant_user_open ON merchant_applications(uid) WHERE status IN ('pending','approved');
CREATE UNIQUE INDEX merchant_provider_owner ON merchant_applications(provider) WHERE status='approved';
CREATE INDEX merchant_application_history ON merchant_applications(uid,id DESC);
CREATE INDEX merchant_application_queue ON merchant_applications(status,id DESC);
-- 回退时须先停止受理和发布任务，保留每代申请及其关联报价，不能通过删除记录来释放商家。
