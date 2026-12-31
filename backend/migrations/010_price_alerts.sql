-- 低价上架提醒独立于商家订阅、密钥和计费。旧账号没有设置行时视为两个开关都关闭，
-- 也不回填任何历史报价。切换开关递增 revision，旧代次的待发邮件不得在重新开启后补发。
CREATE TABLE price_alert_settings (
 uid integer PRIMARY KEY REFERENCES users,
 enabled boolean NOT NULL,
 email boolean NOT NULL CHECK (NOT email OR enabled),
 revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
 -- 账号级冷却跨实例、跨开关周期生效。首次启用可以立即接收新上架通知。
 mail_after timestamptz NOT NULL DEFAULT '-infinity'
);
CREATE INDEX price_alert_recipients ON price_alert_settings(mail_after,uid) WHERE email;

-- 每个真正生效的商家报价至多产生一条事件。金额为标准倍率的整笔最高预留，单位人民币微元。
-- previous 为同规格下此前可比较的最低预留。商家展示名与事件一起冻结，不保存采购价或授权。
CREATE TABLE price_alert_events (
 price_id integer PRIMARY KEY REFERENCES model_prices,
 name text NOT NULL,
 reserve bigint NOT NULL CHECK (reserve > 0),
 previous bigint NOT NULL CHECK (previous > reserve AND previous <= 9000000000000000),
 created timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX price_alert_expiry ON price_alert_events(created);

-- 只在发布事务内为已开启提醒的用户投递，复合主键避免同一用户重复收件。
-- 邮件目标从发送时的账号读取。非空 next_attempt 表示待发送，mail_revision 是投递时的设置代次。
-- 清理 30 天前的事件会同时清理站内收件记录，绝不反向删除价格版本或账单。
CREATE TABLE price_alert_inbox (
 uid integer NOT NULL REFERENCES price_alert_settings,
 price_id integer NOT NULL REFERENCES price_alert_events ON DELETE CASCADE,
 mail_revision integer CHECK (mail_revision > 0),
 attempts integer NOT NULL DEFAULT 0 CHECK (attempts BETWEEN 0 AND 3),
 next_attempt timestamptz,
 -- 每人独立确认已读。站内阅读不会取消或重新安排用户已选择的邮件摘要。
 read_at timestamptz,
 PRIMARY KEY (uid,price_id),
 CHECK (next_attempt IS NULL OR (mail_revision IS NOT NULL AND attempts < 3))
);
CREATE INDEX price_alert_event_inboxes ON price_alert_inbox(price_id);
CREATE INDEX price_alert_due ON price_alert_inbox(uid,mail_revision,next_attempt) WHERE next_attempt IS NOT NULL;
CREATE INDEX price_alert_unread ON price_alert_inbox(uid,price_id) WHERE read_at IS NULL;
-- 回退先停止邮件任务和新价发布。保留通知代次与冷却时间，恢复后不得重放旧报价触发提醒。
