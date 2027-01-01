// 成本对账回归使用隔离 PostgreSQL、Redis 和本机上游替身。只在测试 schema 内移动流水时间，
// 让请求、结算和退款跨越上海午夜，核对真实管理接口、钱包与长期汇总的口径。
package station

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
)

// TestReconcileRefundDay 将一笔平台请求延迟至次日核对，再于第三日退款。
// 即便核对日没有其他业务、后来增加另一商家的流水或原请求已清理，退款仍属于发起日。
func TestReconcileRefundDay(t *testing.T) {
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			io.WriteString(w, `{"data":[{"id":"demo"},{"id":"second"}]}`)
			return
		}
		// 已交付但未报用量，待人工核对，便于在结算前确定预扣日。
		fmt.Fprintf(w, `{"id":"resp_%s","status":"completed"}`, token(9))
	})
	const report = "/api/admin/data/reconcile"
	d.must(report, "route-reader", "", 403)
	d.s.providerKeys = map[string]string{"north": "rp-north"}
	d.must("/api/admin/provider", "route-op", `{"provider":"north","name":"北方","active":true}`, 200)
	d.must("/api/admin/price", "route-op", `{"model":"second","input":2000000,"output":4000000,"currency":"CNY","fx":1000000,"contextlimit":2000,"outputlimit":100,"active":true}`, 200)
	d.must("/api/admin/offer", "route-op", `{"provider":"north","model":"second","input":2000000,"output":4000000,"buyinput":500000,"buyoutput":1000000,"currency":"CNY","fx":1000000,"active":true}`, 200)
	d.must("/api/subscriptions", "route-reader", `{"provider":"north","subscribed":true}`, 200)
	var market struct{ Secret string }
	key := d.must("/api/account/create", "route-reader", `{"name":"north","market":true,"models":["second"]}`, 200)
	if err := json.Unmarshal(key.Body.Bytes(), &market); err != nil || market.Secret == "" {
		t.Fatal("商家密钥创建失败")
	}

	// 实际走预扣、核对和退款事务。确认原始时间戳相同后才模拟历史日期。
	refund := func(key, model string, amount int, start, settled, returned string) {
		t.Helper()
		w := d.must("/v1/responses", key, fmt.Sprintf(`{"model":%q,"input":"test"}`, model), 200)
		id := w.Header().Get("X-Request-Id")
		d.check(`r.created=h.created AND r.state='review' FROM requests r
 JOIN wallet_transactions h ON h.reference=r.id AND h.uid=r.uid AND h.kind='hold' WHERE r.id=$1`, id)
		d.exec(`WITH shifted AS (UPDATE requests SET created=$2::text::timestamptz WHERE id=$1 RETURNING id,created)
 UPDATE wallet_transactions SET created=shifted.created FROM shifted WHERE reference=shifted.id AND kind='hold'`, id, start)
		d.must("/api/admin/resolve", "route-op", fmt.Sprintf(`{"reference":%q,"input":8,"output":1}`, id), 200)
		body := fmt.Sprintf(`{"id":802,"reference":%q,"amount":%d,"reason":"测试退款"}`, id, amount)
		d.must("/api/admin/refund", "route-op", body, 200)
		d.must("/api/admin/refund", "route-op", body, 409)
		d.exec(`UPDATE wallet_transactions SET created=CASE WHEN kind='settled' THEN $2::text::timestamptz ELSE $3::text::timestamptz END
 WHERE reference=$1 AND kind IN ('settled','refund')`, id, settled, returned)
	}

	// UTC 同一日的 15:59:59 和 16:00:00 分属上海两个账期。核对日、退款日都没有收入时也不能漏退。
	refund(d.key(false, ""), "demo", 10, "2026-12-31 15:59:59Z", "2026-12-31 16:00:00Z", "2027-01-01 16:00:00Z")
	type daily struct {
		Day, Note                  string
		Fee, Refunds, Cost, Tokens int64
		// 未录入实付时两项应为 null，使用 json.Number 避免与真实的零微元混淆。
		Actual, Margin json.Number
	}
	checkDays := func(want ...daily) {
		t.Helper()
		var result struct{ Items []daily }
		if err := json.Unmarshal(d.must(report, "route-op", "", 200).Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Items) != len(want) {
			t.Fatalf("对账行数有误，得到 %+v，期望 %+v", result.Items, want)
		}
		for i, row := range result.Items {
			if row != want[i] {
				t.Errorf("退款归属或毛利有误，得到 %+v，期望 %+v", row, want[i])
			}
		}
	}
	first := daily{Day: "2026-12-31", Fee: 10, Refunds: 10, Tokens: 9}
	checkDays(first)

	// 新账期登记实付 6 微元，另一型号当天核对并退款。实际成本和历史用量要保留，毛利只冲减本日退款。
	d.must("/api/admin/reconcile", "route-op", `{"day":"2027-01-01","amount":6,"routertokens":9,"reason":"已核对"}`, 200)
	refund(market.Secret, "second", 20, "2026-12-31 16:01:00Z", "2026-12-31 16:02:00Z", "2026-12-31 16:03:00Z")
	second := daily{Day: "2027-01-01", Fee: 20, Refunds: 20, Cost: 5, Tokens: 9, Actual: "6", Margin: "-6", Note: "已核对"}
	checkDays(second, first)
	d.exec("DELETE FROM requests WHERE state='settled'")
	checkDays(second, first)
	d.check("balance=9000000 AND held=0 FROM wallets WHERE uid=802")
	d.check("count(*)=2 AND sum(amount)=30 FROM wallet_transactions WHERE kind='refund'")
	d.check("count(*)=2 FROM audit_logs WHERE action='refund'")
	d.check("fee=0 AND cost=5 AND liability=9000000 FROM (" + adminQueries["summary"] + ") AS totals")
}

// TestReconcileUnmatchedRefund 模拟历史数据中缺失预扣或日汇总的情形。
// 同请求号的其他用户预扣不能用于归属，本人预扣仍在时也不能因缺少日汇总静默丢掉退款。
func TestReconcileUnmatchedRefund(t *testing.T) {
	d := newDispatchFixture(t, http.NotFound)
	d.exec(`INSERT INTO wallet_transactions(uid,kind,amount,balance,held,reference,created) VALUES
 (801,'hold',0,100,50,'wrong-user','2026-12-31 00:00:00+08'),
 (802,'refund',7,100,0,'wrong-user','2027-01-01 00:00:00+08'),
 (802,'hold',0,100,50,'no-summary','2027-01-02 00:00:00+08'),
 (802,'refund',8,100,0,'no-summary','2027-01-03 00:00:00+08')`)
	d.check(`count(*)=2 AND count(*) FILTER (WHERE day IS NULL AND refunds=7 AND note='原预扣流水缺失，请核对退款归属')=1
 AND count(*) FILTER (WHERE day='2027-01-02' AND refunds=8 AND margin IS NULL)=1 FROM (` + adminQueries["reconcile"] + `) AS report`)
}
