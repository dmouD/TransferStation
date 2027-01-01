// 提醒回归使用真实迁移和只在回环可见的临时账号。测试报价均为本地固定值，
// 不请求真实目录、不发送邮件。前台费率与旧版账单保留原记录，不因提醒增减。
package station

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type alertFixture struct {
	*Server
	testing *testing.T
	h       http.Handler
}

// newAlertFixture 创建有相同型号的两家商家和一条未授权数据。没有任何账号默认接收通知。
func newAlertFixture(t *testing.T) *alertFixture {
	t.Helper()
	s := fixture(t, func(http.ResponseWriter, *http.Request) { t.Error("低价提醒调用了上游") })
	s.providerKeys = map[string]string{"north": "rp-mock-north", "south": "rp-mock-south"}
	f := &alertFixture{s, t, s.API()}
	f.exec(`INSERT INTO users(email,password,admin) VALUES ('op@example.test','disabled',true),('ada@example.test','disabled',false),('bob@example.test','disabled',false);
INSERT INTO wallets(uid,balance) VALUES (1,0),(2,0),(3,0);
INSERT INTO providers(id,name,description,active) VALUES ('north','北辰','private-info',true),('south','南星','',true),('other','未配置商家','',true);
INSERT INTO models(model,active) VALUES('lab/demo',true);
INSERT INTO channel_models VALUES('router','lab/demo');
INSERT INTO model_prices(model,input,cached,output,context_limit,output_limit,compact,buy_input,buy_cached,buy_output,currency,fx)
 VALUES('lab/demo',5000000,0,10000000,2000,1000,false,0,0,0,'CNY',1000000)`)
	for i, session := range []string{"op", "ada", "bob"} {
		f.exec("INSERT INTO sessions VALUES($1,$2,now()+interval '1 hour')", s.digest("session", session), i+1)
	}
	return f
}

func (f *alertFixture) exec(q string, args ...any) {
	f.testing.Helper()
	if _, err := f.db.Exec(context.Background(), q, args...); err != nil {
		f.testing.Fatal(err)
	}
}

func (f *alertFixture) check(invariant, q string, args ...any) {
	f.testing.Helper()
	var ok bool
	if err := f.db.QueryRow(context.Background(), "SELECT "+q, args...).Scan(&ok); err != nil || !ok {
		f.testing.Fatalf("提醒不变量失败 %s，错误 %v", invariant, err)
	}
}

type alertBody struct {
	Enabled, Email bool
	Revision       int
	Items          []struct {
		Model, Provider, Name string
		Reserve, Previous     int64
		Current, Unread       bool
	}
}

// request 经过真实会话和路由，响应中只允许公开的用户侧报价信息。
func (f *alertFixture) request(session, body string, status int) alertBody {
	f.testing.Helper()
	w := call(f.h, "/api/price-alerts", session, body)
	if w.Code != status {
		f.testing.Fatalf("提醒接口期望 %d，得到 %d", status, w.Code)
	}
	var result alertBody
	if status == 200 {
		for _, private := range []string{"private-info", "buy_", "key_", "rp-", "fx", "email_revision", "@example.test", "upstream", "uid", "next_attempt"} {
			if strings.Contains(w.Body.String(), private) {
				f.testing.Errorf("提醒返回了受限数据 %s", private)
			}
		}
		if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Items == nil {
			f.testing.Fatal("提醒响应不符合契约，items 应为数组")
		}
	}
	return result
}

// newPrice 在价格事务结束后显式运行后台投递，供收件箱和邮件用例校验最终状态。
func (f *alertFixture) newPrice(provider string, input, output int, active bool, rollback bool) int {
	f.testing.Helper()
	version := f.publishOnly(provider, input, output, active, rollback)
	drainAlerts(f.testing, f.Server)
	return version
}

// drainAlerts 这些用例的账号数小于单轮投递限额，不需要靠睡眠等待后台调度。
func drainAlerts(t *testing.T, s *Server) {
	t.Helper()
	if err := s.fanoutPriceAlerts(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// publishOnly 以已锁定的型号调用运营与商家共用的发布入口，不执行后台任务，故障时整笔事务回滚。
func (f *alertFixture) publishOnly(provider string, input, output int, active bool, rollback bool) int {
	f.testing.Helper()
	ctx := context.Background()
	var version int
	abort := errors.New("模拟发布回滚")
	err := pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT FROM models WHERE model='lab/demo' FOR UPDATE"); err != nil {
			return err
		}
		var err error
		version, err = f.publishPriceVersion(ctx, tx, adminInput{
			Model: "lab/demo", Provider: provider, Input: int64(input), Output: int64(output), ContextLimit: 2000, OutputLimit: 1000,
			Currency: "CNY", FX: 1000000, Active: active,
		})
		if err != nil {
			return err
		}
		if rollback {
			return abort
		}
		return nil
	})
	if err != nil && !errors.Is(err, abort) {
		f.testing.Fatal(err)
	}
	return version
}

// TestPriceAlertAccess 覆盖默认关闭、匿名拦截、跨用户隔离、写入版本冲突和关闭后不补发。
// 不允许仅通过伪造 uid 或邮箱字段来获得其他账号的提醒或向指定地址发信。
func TestPriceAlertAccess(t *testing.T) {
	f := newAlertFixture(t)
	f.request("", "", 401)
	for _, body := range []string{`{"enabled":true}`, `{"enabled":true,"email":null,"revision":0}`, `{"enabled":false,"email":true,"revision":0}`, `{"enabled":true,"email":true,"uid":3,"revision":0}`, `{"enabled":true,"email":"bob@example.test","revision":0}`, `{"enabled":true,"email":true,"revision":99999999999}`} {
		f.request("ada", body, 400)
	}
	if got := f.request("ada", "", 200); got.Enabled || got.Email || got.Revision != 0 || len(got.Items) != 0 {
		t.Fatal("新账号应默认关闭，收件箱为空")
	}
	first := f.newPrice("north", 1000000, 10000000, true, false)
	subscribe := `{"enabled":true,"email":false,"revision":0}`
	got := f.request("ada", subscribe, 200)
	if !got.Enabled || got.Email || got.Revision != 1 || len(got.Items) != 0 {
		t.Fatal("首次开启应只订阅未来的站内通知")
	}
	f.request("ada", subscribe, 409)
	// 已生效的价格再次进入记录函数，不得为刚开启的用户补发。
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error { return f.activateOffers(ctx, tx, "north", "lab/demo", first) }); err != nil {
		t.Fatal(err)
	}
	f.newPrice("south", 2000000, 1000000, true, true)
	if got = f.request("ada", "", 200); len(got.Items) != 0 {
		t.Fatal("历史版本或回滚事务产生了站内通知")
	}
	f.request("bob", subscribe, 200)
	f.exec("UPDATE users SET banned=true WHERE id=3")
	f.newPrice("south", 2000000, 1000000, true, false)
	f.exec("UPDATE users SET banned=false WHERE id=3")
	if got = f.request("bob", "", 200); len(got.Items) != 0 {
		t.Fatal("封禁账号收到消息或读到了其他账号的消息")
	}
	got = f.request("ada", "", 200)
	if len(got.Items) != 1 || got.Items[0].Model != "lab/demo" || got.Items[0].Provider != "south" || got.Items[0].Name != "南星" || got.Items[0].Reserve != 5000 || got.Items[0].Previous != 12000 || !got.Items[0].Current {
		t.Fatal("收件箱缺少新上架的整笔最低预留或泄露了其他历史记录")
	}
	f.request("ada", `{"enabled":false,"email":false,"revision":1}`, 200)
	f.request("ada", `{"enabled":true,"email":true,"revision":1}`, 409)
	f.newPrice("south", 1500000, 1000000, true, false)
	f.request("ada", `{"enabled":true,"email":true,"revision":2}`, 200)
	got = f.request("ada", "", 200)
	if len(got.Items) != 1 || got.Items[0].Current || got.Items[0].Reserve != 5000 {
		t.Fatal("关闭后补发或覆盖了原预留")
	}
	if len(f.request("bob", "", 200).Items) != 1 {
		t.Fatal("用户开关互相影响")
	}
	f.check("没有修改用户余额、自动订阅或触发推理", `NOT EXISTS(SELECT FROM wallets WHERE held<>0 OR balance<>0)
 AND NOT EXISTS(SELECT FROM provider_subscriptions) AND NOT EXISTS(SELECT FROM requests) AND NOT EXISTS(SELECT FROM wallet_transactions)`)
}

// TestPriceAlertStrictMinimum 平台基础价为 20000 微元。完整预留先合计后取整，不能只比较输入单价，
// 也不能把平台同价、卸载重挂、涨价、相同版本重复、不可售商家或只有采购价变动的报价视为新低。
func TestPriceAlertStrictMinimum(t *testing.T) {
	f := newAlertFixture(t)
	f.request("ada", `{"enabled":true,"email":false,"revision":0}`, 200)
	f.newPrice("other", 1, 1, true, false)
	f.newPrice("north", 5000000, 10000000, true, false)
	f.newPrice("north", 1000000, 10000000, true, false)
	f.newPrice("north", 1000000, 10000000, false, false)
	f.newPrice("north", 1000000, 10000000, true, false)
	f.newPrice("north", 1100000, 10000000, true, false)
	f.newPrice("south", 500000, 15000000, true, false)
	f.newPrice("south", 2000000, 1000002, true, false)
	f.newPrice("south", 2000000, 1000001, true, false)
	f.newPrice("north", 2000000, 1000001, true, false)
	f.newPrice("north", 2000000, 1000000, true, false)
	got := f.request("ada", "", 200)
	if len(got.Items) != 3 {
		t.Fatalf("严格更低的报价应触发三次，实际 %d", len(got.Items))
	}
	for i, pair := range [][2]int64{{5000, 5001}, {5001, 12200}, {12000, 20000}} {
		row := got.Items[i]
		if row.Reserve != pair[0] || row.Previous != pair[1] {
			t.Fatalf("第 %d 条错误，实际 %d 与 %d", i, row.Reserve, row.Previous)
		}
	}
	f.check("只写入三个新低事件", `(SELECT count(*)=3 FROM price_alert_events)`)
}

// TestPriceAlertRouteScope 托管商家有独立池后，停用、允许源移除及模型范围不符都不能借旧池发通知。
func TestPriceAlertRouteScope(t *testing.T) {
	f := newAlertFixture(t)
	f.request("ada", `{"enabled":true,"email":false,"revision":0}`, 200)
	f.routes.origins = []string{"https://route.example.test"}
	f.exec(`INSERT INTO upstream_routes(id,provider,origin,key_ciphertext,key_digest,priority,weight)
 VALUES('n','north','https://route.example.test',repeat('x',40)::bytea,repeat('a',64),1,1)`)
	f.newPrice("north", 1000000, 10000000, true, false)
	f.exec("UPDATE upstream_routes SET active=true,models=ARRAY['other']")
	f.newPrice("north", 1000000, 9000000, true, false)
	f.exec("UPDATE upstream_routes SET models='{}',origin='https://outside.example.test'")
	f.newPrice("north", 1000000, 8000000, true, false)
	f.exec("UPDATE upstream_routes SET origin='https://route.example.test'")
	f.exec("UPDATE models SET active=false")
	f.newPrice("north", 1000000, 7000000, true, false)
	f.exec("UPDATE models SET active=true")
	f.exec("UPDATE providers SET active=false WHERE id='north'")
	f.newPrice("north", 1000000, 6000000, true, false)
	f.exec("UPDATE providers SET active=true WHERE id='north'")
	f.newPrice("north", 1000000, 5000000, true, false)
	got := f.request("ada", "", 200)
	if len(got.Items) != 1 || got.Items[0].Reserve != 7000 {
		t.Fatal("独立池、型号或商家停用后仍触发了提醒")
	}
}

// TestPriceAlertLargeWindow 平台扩容后只与新规格比较。输入乘积超过 int64，但除以百万
// 后的整笔预留仍是合法微元。沿用真实运营发布入口，保证没有用机器字长或浮点数比较报价。
func TestPriceAlertLargeWindow(t *testing.T) {
	f := newAlertFixture(t)
	f.newPrice("north", 1000000, 10000000, true, false)
	f.request("ada", `{"enabled":true,"email":false,"revision":0}`, 200)
	for _, action := range []struct{ path, body string }{
		{"/api/admin/price", `{"model":"lab/demo","active":true,"input":1500000000000,"output":1,"currency":"CNY","fx":1000000,"contextlimit":10000000,"outputlimit":1000000}`},
		{"/api/admin/offer", `{"provider":"north","model":"lab/demo","active":true,"input":1000000000000,"output":1,"currency":"CNY","fx":1000000}`},
	} {
		if w := call(f.h, action.path, "op", action.body); w.Code != 200 {
			t.Fatalf("%s 发布大规格报价返回 %d", action.path, w.Code)
		}
	}
	got := f.request("ada", "", 200)
	if len(got.Items) != 1 || got.Items[0].Reserve != 10000000000001 || got.Items[0].Previous != 15000000000001 {
		t.Fatal("预留乘积溢出或混入了旧规格")
	}
}

// TestPriceAlertRejectedListing 已启用双渠道的买家也看不到驳回报价，运营的说明仅供当事方查看。
func TestPriceAlertRejectedListing(t *testing.T) {
	d := listingFixture(t)
	d.must("/api/price-alerts", listingBuyer, enableMail, 200)
	listingResponse(d, listingSubmit, firstListing, "pending")
	listingResponse(d, listingReview, `{"id":1,"action":"reject","reason":"需要核对采购说明"}`, "rejected")
	d.check("NOT EXISTS(SELECT FROM price_alert_events) AND NOT EXISTS(SELECT FROM price_alert_inbox)")
	if err := d.s.sendPriceAlerts(context.Background(), func(string, string) error { t.Error("已驳回的报价触发了邮件"); return nil }); err != nil {
		t.Fatal(err)
	}
}

// TestPriceAlertReadWindow 近期最多展示 50 条，30 天后只清理提醒，原有价格版本仍可用于核账。
func TestPriceAlertReadWindow(t *testing.T) {
	f := newAlertFixture(t)
	f.request("ada", `{"enabled":true,"email":false,"revision":0}`, 200)
	for i := range 51 {
		f.newPrice("north", 1000000, 10000000-i*1000, true, false)
	}
	got := f.request("ada", "", 200)
	if len(got.Items) != 50 || got.Items[0].Reserve != 11950 || got.Items[49].Reserve != 11999 {
		t.Fatalf("收件箱最近 50 条截取错误，实际条数 %d", len(got.Items))
	}
	f.exec("UPDATE price_alert_events SET created=now()-interval '31 days'")
	if err := f.deliverPriceAlerts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.request("ada", "", 200).Items) != 0 {
		t.Fatal("超出期限的通知未隐藏")
	}
	f.check("过期清理不得删除原始报价", `NOT EXISTS(SELECT FROM price_alert_inbox) AND NOT EXISTS(SELECT FROM price_alert_events) AND (SELECT count(*)=52 FROM model_prices)`)
}

// TestPriceAlertReadState 核对会话附带和轻量接口显示相同的未读状态。确认页面上看到的
// 最新事件不能勾掉稍后到达的事件、替别人已读、改变开关代次或消费待发送的邮件。
func TestPriceAlertReadState(t *testing.T) {
	f := newAlertFixture(t)
	check := func(who string, enabled, unread bool) {
		t.Helper()
		for _, path := range []string{"/api/me", "/api/price-alerts/status"} {
			var data map[string]any
			w := call(f.h, path, who, "")
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &data) != nil {
				t.Fatalf("读取 %s 状态失败 %d", path, w.Code)
			}
			if path == "/api/me" {
				data, _ = data["user"].(map[string]any)
			}
			if data["alerts_enabled"] != enabled || data["alerts_unread"] != unread {
				t.Fatalf("%s 用户 %s 期望开关 %t 未读 %t", path, who, enabled, unread)
			}
		}
	}
	const mark = "/api/price-alerts/read"
	check("ada", false, false)
	if call(f.h, mark, "", `{"price_id":1}`).Code != 401 || call(f.h, mark, "ada", `{"price_id":0}`).Code != 400 {
		t.Fatal("未认证或无效的确认没有被拒绝")
	}
	f.request("ada", `{"enabled":true,"email":true,"revision":0}`, 200)
	check("ada", true, false)
	first := f.newPrice("north", 1000000, 1000000, true, false)
	check("ada", true, true)
	check("bob", false, false)
	f.request("bob", `{"enabled":true,"email":true,"revision":0}`, 200)
	next := f.newPrice("north", 900000, 900000, true, false)
	read := func(who string, id int) {
		t.Helper()
		if w := call(f.h, mark, who, fmt.Sprintf(`{"price_id":%d}`, id)); w.Code != 200 {
			t.Fatalf("标记已读失败 %d", w.Code)
		}
	}
	read("bob", first)
	read("ada", first)
	read("ada", first)
	check("ada", true, true)
	check("bob", true, true)
	box := f.request("ada", "", 200)
	if len(box.Items) != 2 || !box.Items[0].Unread || box.Items[1].Unread {
		t.Fatal("旧提醒的已读确认影响了新到的提醒")
	}
	read("ada", next)
	check("ada", true, false)
	check("bob", true, true)
	f.check("已读不能更改邮件队列或代次", `(SELECT count(*)=3 FROM price_alert_inbox WHERE mail_revision=1 AND next_attempt IS NOT NULL)
 AND (SELECT count(*)=2 FROM price_alert_inbox WHERE uid=2 AND read_at IS NOT NULL)
 AND (SELECT read_at IS NULL FROM price_alert_inbox WHERE uid=3)`)
	f.request("bob", `{"enabled":false,"email":false,"revision":1}`, 200)
	check("bob", false, false)
}
