-- 将报价首次可售、发布时的收件资格与分批投递分开。升级前先停旧发布者和邮件任务，
-- 已投递的 010 收件箱与冷却时间原样保留，旧事件不重新分发。降级前先排空待分发事件，
-- 保留这里的版本及历史，避免同一报价反复提醒。应用恢复时由允许源和授权池补齐当前在售基线。
CREATE TABLE price_activations (
 price_id integer PRIMARY KEY REFERENCES model_prices,
 -- NULL 仅用于升级后尚未真正可售的报价。已上架标记跨越 30 天通知清理周期，永久保留。
 first_live_at timestamptz
);
CREATE INDEX price_waiting_for_sale ON price_activations(price_id) WHERE first_live_at IS NULL;
-- 只有旧提醒或真实请求能证实历史版本曾可售。不能把停用时写入的 offered=true 当作成交证据。
INSERT INTO price_activations(price_id,first_live_at)
 SELECT price_id,min(seen) FROM (
  SELECT price_id,created AS seen FROM price_alert_events
  UNION ALL
  SELECT r.price_id,r.created FROM requests r JOIN model_prices p ON p.id=r.price_id WHERE p.provider IS NOT NULL
 ) proof GROUP BY price_id;

-- 资格变更才推进代次，发布事务只短暂共享锁定同一行，不必遍历收件人。使用业务代次而非
-- 数据库事务号或应用时钟，逻辑备份恢复和并发提交都不改变某次发布应选中的账号。
CREATE TABLE price_alert_clock (
 singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),
 revision bigint NOT NULL CHECK(revision>0)
);
INSERT INTO price_alert_clock(revision) VALUES(1);
CREATE TABLE price_alert_windows (
 uid integer NOT NULL REFERENCES price_alert_settings,
 start_rev bigint NOT NULL CHECK(start_rev>0),
 end_rev bigint CHECK(end_rev>start_rev),
 -- [start_rev,end_rev) 内可收站内提醒。NULL 结束代次表示仍有效，空邮件代次表示当时未选邮件。
 mail_revision integer CHECK(mail_revision>0),
 PRIMARY KEY(uid,start_rev)
);
CREATE UNIQUE INDEX price_alert_open_window ON price_alert_windows(uid) WHERE end_rev IS NULL;
CREATE INDEX price_alert_closed_window ON price_alert_windows(end_rev) WHERE end_rev IS NOT NULL;
INSERT INTO price_alert_windows(uid,start_rev,mail_revision)
 SELECT a.uid,1,CASE WHEN a.email THEN a.revision END
 FROM price_alert_settings a JOIN users u ON u.id=a.uid WHERE a.enabled AND NOT u.banned;

-- 开关更改和封禁都要记录。先取得代次行再用新语句快照读取另一张表，
-- 防止并发退订、解禁覆盖彼此。单独更新邮件冷却时间不应改变收件资格。
CREATE FUNCTION change_price_alert_window() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
 account integer;
 epoch bigint;
BEGIN
 IF TG_TABLE_NAME='users' THEN
  account:=NEW.id;
 ELSE
  account:=NEW.uid;
  IF TG_OP='UPDATE' AND (NEW.enabled,NEW.email,NEW.revision)=(OLD.enabled,OLD.email,OLD.revision) THEN
   RETURN NULL;
  END IF;
 END IF;
 UPDATE price_alert_clock SET revision=revision+1 RETURNING revision INTO STRICT epoch;
 UPDATE price_alert_windows SET end_rev=epoch WHERE uid=account AND end_rev IS NULL;
 INSERT INTO price_alert_windows(uid,start_rev,mail_revision)
  SELECT a.uid,epoch,CASE WHEN a.email THEN a.revision END
  FROM price_alert_settings a JOIN users u ON u.id=a.uid
  WHERE a.uid=account AND a.enabled AND NOT u.banned;
 RETURN NULL;
END $$;
CREATE TRIGGER price_alert_options AFTER INSERT OR UPDATE OF enabled,email,revision ON price_alert_settings
 FOR EACH ROW EXECUTE FUNCTION change_price_alert_window();
CREATE TRIGGER price_alert_ban AFTER UPDATE OF banned ON users
 FOR EACH ROW WHEN (OLD.banned IS DISTINCT FROM NEW.banned) EXECUTE FUNCTION change_price_alert_window();

-- 非空 audience_rev 表示待分发。每批将收件和最后处理的客户编号一起提交，
-- 崩溃重启只需从游标继续。原有收件箱的复合主键仍是单账号单版本的最后保护。
ALTER TABLE price_alert_events ADD COLUMN audience_rev bigint CHECK(audience_rev>0),
 ADD COLUMN fanout_after integer NOT NULL DEFAULT 0 CHECK(fanout_after>=0);
CREATE INDEX price_alert_work ON price_alert_events(created,price_id) WHERE audience_rev IS NOT NULL;
CREATE INDEX price_alert_watermark ON price_alert_events(audience_rev) WHERE audience_rev IS NOT NULL;

-- 低余额提醒与资金解冻分开领取。旧账号无需等待，已提醒标志仍然有效。
ALTER TABLE users ADD COLUMN balance_notice_after timestamptz NOT NULL DEFAULT '-infinity';
CREATE INDEX balance_notice_ready ON users(balance_notice_after,id) WHERE NOT reminded AND NOT banned AND low_balance>0;
-- 客户按最近兑换时间翻页，未使用的兑换码不参与排序。
CREATE INDEX redeemed_by_user ON redemption_codes(uid,redeemed DESC,id DESC) WHERE uid IS NOT NULL;
