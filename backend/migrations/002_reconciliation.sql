-- 退款按原消费日期冲减使用收入，保留历史总消费和当时采购成本。退款来自唯一资金流水，升级时无需重新结算。
CREATE INDEX ledger_refunds ON wallet_transactions(reference) WHERE kind='refund';
CREATE INDEX requests_review_owner ON requests(uid,created) WHERE state IN ('review','loss');
CREATE INDEX requests_settled_recent ON requests(created DESC) WHERE status=200;
-- 对账只保存异常钱包数量与执行时间，排查时通过财务流水查询，不将客户个资写入邮件。
CREATE TABLE account_checks(
 day date PRIMARY KEY, mismatches int NOT NULL CHECK(mismatches>=0),
 checked timestamptz NOT NULL DEFAULT now()
);
