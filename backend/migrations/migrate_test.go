// 迁移回归使用独立 schema，模拟上一版本已有客户密钥的数据库，禁止读取生产连接配置。
package migrations

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestUpgradeKeyModels 覆盖空库、002、003、商家比价的 004、独立调度的 006、多协议 007、商家自助的 010 和 011。重启不能重置
// 旧密钥权限、在途冻结与前序响应归属，也不能把授权自动导入独立线路表。
func TestUpgradeKeyModels(t *testing.T) {
	for _, version := range []string{"empty", "002", "003", "004", "006", "007", "010", "011"} {
		t.Run(version, func(t *testing.T) { upgradeExisting(t, version) })
	}
}

// upgradeExisting 为每个历史版本准备独立的临时数据，升级前后都只使用测试连接。
func upgradeExisting(t *testing.T, version string) {
	dsn := os.Getenv("TS_TEST_PG")
	if dsn == "" {
		t.Skip("需使用隔离的 TS_TEST_PG")
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil || config.ConnConfig.Host != "127.0.0.1" || strings.Contains(dsn, "search_path") {
		t.Fatal("仅使用回环测试库")
	}
	ctx := context.Background()
	schema := fmt.Sprintf("upgrade_%d", time.Now().UnixNano())
	config.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	name := pgx.Identifier{schema}.Sanitize()
	exec("CREATE SCHEMA " + name)
	defer exec("DROP SCHEMA " + name + " CASCADE")
	check := func(invariant, query string, args ...any) {
		t.Helper()
		var ok bool
		if err := pool.QueryRow(ctx, query, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("版本 %s 迁移后未满足 %s，错误 %v", version, invariant, err)
		}
	}
	entries, err := files.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	versions := make([]string, 0, len(entries))
	for _, entry := range entries {
		versions = append(versions, entry.Name())
	}
	migrate := func() {
		t.Helper()
		if err := Run(ctx, pool); err != nil {
			t.Fatal(err)
		}
		check("全部迁移各执行一次", "SELECT array_agg(version ORDER BY version)=$1 FROM schema_migrations", versions)
		check("既有主体不被自动认领，无提案或采购草稿", `SELECT
 NOT EXISTS(SELECT FROM merchant_applications) AND NOT EXISTS(SELECT FROM merchant_proposals)
 AND NOT EXISTS(SELECT FROM merchant_procurement)`)
		previous := 0
		if version == "011" {
			previous = 1
		}
		check("提醒数据不增加也不丢失", `SELECT (SELECT count(*) FROM price_alert_settings)=$1
 AND (SELECT count(*) FROM price_alert_events)=$1 AND (SELECT count(*) FROM price_alert_inbox)=$1`, previous)
		if version != "empty" && version >= "006" {
			check("模拟密文不变，历史线路与请求保持原协议", `SELECT
 (SELECT count(*)=1 FROM upstream_routes) AND EXISTS(SELECT FROM upstream_routes
 WHERE id='primary' AND protocol='responses' AND active AND compact AND generation=2 AND revision=3
 AND key_ciphertext=repeat('x',40)::bytea) AND NOT EXISTS(SELECT FROM requests WHERE id<>'inflight' AND upstream_protocol<>'responses')`)
			if version >= "007" {
				check("多协议在途记录已保留", `SELECT EXISTS(SELECT FROM requests r JOIN billing_reservations b ON r.id=b.request_id
 WHERE r.id='inflight' AND r.upstream_protocol='messages' AND r.endpoint='/v1/chat/completions' AND b.output_limit=100)`)
			}
			return
		}
		check("独立线路及健康表未自动填入配置", "SELECT NOT EXISTS(SELECT FROM upstream_routes) AND NOT EXISTS(SELECT FROM route_health)")
	}
	if version == "empty" {
		// 连 schema_migrations 都不预建，验证首次部署与随后的重启不需要预置客户、商家或上游。
		for range 2 {
			migrate()
			check("空库没有演示客户、订阅、授权或交易", `SELECT NOT EXISTS(SELECT FROM users)
 AND NOT EXISTS(SELECT FROM api_keys) AND NOT EXISTS(SELECT FROM providers) AND NOT EXISTS(SELECT FROM provider_subscriptions)
 AND NOT EXISTS(SELECT FROM requests) AND NOT EXISTS(SELECT FROM response_bindings) AND NOT EXISTS(SELECT FROM wallet_transactions)`)
		}
		return
	}
	exec("CREATE TABLE schema_migrations(version text PRIMARY KEY)")
	before := []string{"001_base.sql", "002_reconciliation.sql"}
	if version >= "003" {
		before = append(before, "003_key_models.sql")
	}
	if version >= "004" {
		before = append(before, "004_provider_market.sql")
	}
	if version >= "006" {
		before = append(before, "005_upstream_routes.sql", "006_routing.sql")
	}
	if version >= "007" {
		before = append(before, "007_protocols.sql")
	}
	if version >= "010" {
		before = append(before, "008_merchant_access.sql", "009_merchant_listings.sql", "010_price_alerts.sql")
	}
	if version >= "011" {
		before = append(before, "011_request_limited.sql")
	}
	for _, v := range before {
		data, err := files.ReadFile(v)
		if err != nil {
			t.Fatal(err)
		}
		exec(string(data))
		exec("INSERT INTO schema_migrations VALUES($1)", v)
	}
	exec(`INSERT INTO users(email,password) VALUES('existing@example.test','disabled');
 INSERT INTO api_keys(uid,digest,name,prefix,quota,spent,held) VALUES(1,'fake','existing','test',1000,100,50)`)
	// 标准密钥此前已结算 100 微元且明细到期，长期流水仍保留。新标准请求按完整上下文预留 50 微元。
	exec(`INSERT INTO wallets(uid,balance,held) VALUES(1,500,50);
 INSERT INTO wallet_transactions(uid,kind,amount,balance,held,reference)
 VALUES(1,'adjust',600,600,0,'deposit'),(1,'settled',-100,500,0,'expired-detail'),(1,'hold',0,500,50,'prior');
 INSERT INTO models VALUES('demo',true);
 INSERT INTO channel_models VALUES('router','demo');
 INSERT INTO model_prices(model,input,cached,output,buy_input,buy_cached,buy_output,currency,fx,context_limit,output_limit,compact)
 VALUES('demo',20000,5000,100000,0,0,0,'CNY',1000000,2000,100,true);
 INSERT INTO requests(id,uid,key_id,price_id,multiplier,model,endpoint) VALUES('prior',1,1,1,10000,'demo','/v1/responses');
 INSERT INTO billing_reservations VALUES('prior',50);
 INSERT INTO response_bindings(digest,uid,model) VALUES('before',1,'demo')`)
	initial := []string{}
	if version >= "003" {
		initial = []string{"demo"}
		exec("UPDATE api_keys SET allowed_models=ARRAY['demo'] WHERE id=1")
	}
	if version >= "004" {
		// 比价密钥已有一笔成功扣款 45 微元，历史 HTTP 200 不应被补录成新路由的成功样本。
		// 下一笔按商家旧报价预留 75 微元。上游尚未返回时运营发布新价，迁移期间
		// 原始预扣和响应仍属于 north 的环境授权，不能被改成新报价或其他独立线路。
		exec(`INSERT INTO providers(id,name,active) VALUES('north','北方',true);
 INSERT INTO provider_subscriptions(uid,provider) VALUES(1,'north');
 INSERT INTO api_keys(uid,digest,name,prefix,quota,spent,held,allowed_models,market)
 VALUES(1,'fake-market','comparison','test',2500,45,75,ARRAY['demo'],true);
 INSERT INTO model_prices(provider,model,input,cached,output,buy_input,buy_cached,buy_output,currency,fx,context_limit,output_limit,compact)
 VALUES('north','demo',30000,10000,150000,0,0,0,'CNY',1000000,2000,100,true);
 INSERT INTO wallet_transactions(uid,kind,amount,balance,held,reference)
 VALUES(1,'adjust',45,545,50,'another-deposit'),(1,'hold',0,545,125,'paid'),(1,'settled',-45,500,50,'paid');
 INSERT INTO requests(id,uid,key_id,price_id,multiplier,model,endpoint,state,status,elapsed,input,cached,output,fee,cost)
 VALUES('paid',1,2,2,10000,'demo','/v1/responses','settled',200,111,1000,0,100,45,0);
 INSERT INTO billing_reservations VALUES('paid',75);
 UPDATE wallets SET held=125 WHERE uid=1;
 INSERT INTO wallet_transactions(uid,kind,amount,balance,held,reference) VALUES(1,'hold',0,500,125,'inflight');
 INSERT INTO requests(id,uid,key_id,price_id,multiplier,model,endpoint) VALUES('inflight',1,2,2,10000,'demo','/v1/responses');
 INSERT INTO billing_reservations VALUES('inflight',75);
 INSERT INTO response_bindings(digest,uid,model,provider) VALUES('prior-market',1,'demo','north');
 INSERT INTO model_prices(provider,model,input,cached,output,buy_input,buy_cached,buy_output,currency,fx,context_limit,output_limit,compact)
 VALUES('north','demo',40000,10000,150000,0,0,0,'CNY',1000000,2000,100,true)`)
	}
	if version >= "006" {
		// 验证迁移只标注已有协议，不需要获得解密主密钥，也不能替运营重置原来的启停和版本。
		exec(`INSERT INTO upstream_routes(id,provider,origin,key_ciphertext,key_digest,priority,weight,active,compact,generation,revision)
 VALUES('primary','station','https://example.test',repeat('x',40)::bytea,repeat('1',64),1,1,true,true,2,3)`)
	}
	if version >= "007" {
		// 在途请求在 007 已冻结协议和输出上限，新增的商家角色及报价任务均不能改动它们。
		exec(`UPDATE requests SET upstream_protocol='messages',endpoint='/v1/chat/completions' WHERE id='inflight';
 UPDATE billing_reservations SET output_limit=100 WHERE request_id='inflight'`)
	}
	inflightState := "pending"
	if version == "011" {
		// 旧收件已读且发过一次邮件。已有收件资格应延续，不能重置冷却或重新扇出。
		exec(`INSERT INTO price_alert_settings(uid,enabled,email,revision,mail_after) VALUES (1,true,true,4,now()+interval '10 minutes');
 INSERT INTO price_alert_events(price_id,name,reserve,previous) VALUES (2,'北方',75,100);
 INSERT INTO price_alert_inbox(uid,price_id,mail_revision,attempts,read_at) VALUES (1,2,4,1,now())`)
	}
	if version == "010" {
		// 旧版缺少明确的截断证据。迁移不能重分类历史 502，待核资金也不能被释放。
		inflightState = "review"
		exec("UPDATE requests SET status=502,state='review' WHERE id='inflight'")
	}
	// 初次升级不替客户开启新策略，随后保存的显式设置也不能因服务重启丢失。
	routing := "{}"
	for pass := range 2 {
		migrate()
		check("未从旧状态码推断截断", "SELECT NOT EXISTS(SELECT FROM requests WHERE limited IS DISTINCT FROM false)")
		if version == "011" {
			check("旧收件、有效资格与实际在售证据保持原状", `SELECT
 (SELECT count(*)=1 AND bool_and(first_live_at IS NOT NULL AND price_id=2) FROM price_activations)
 AND (SELECT count(*)=1 AND bool_and(uid=1 AND end_rev IS NULL AND mail_revision=4) FROM price_alert_windows)
 AND (SELECT mail_after>now() FROM price_alert_settings WHERE uid=1)
 AND (SELECT attempts=1 AND read_at IS NOT NULL AND next_attempt IS NULL FROM price_alert_inbox WHERE uid=1 AND price_id=2)
 AND (SELECT audience_rev IS NULL FROM price_alert_events WHERE price_id=2)`)
		}
		if version == "010" {
			check("旧版异常仍保留待核及原状态", "SELECT status=502 AND state='review' FROM requests WHERE id='inflight'")
		}
		check("标准密钥、模型范围、旧价预留和原会话", `SELECT allowed_models=$1 AND id=1 AND uid=1 AND active AND NOT deleted
  AND NOT market AND quota=1000 AND spent=100 AND held=50 AND digest='fake' AND routing='{}' AND routing_revision=0
  AND EXISTS(SELECT FROM requests r JOIN billing_reservations b ON b.request_id=r.id
  JOIN current_prices p ON p.id=r.price_id WHERE r.id='prior' AND r.state='pending' AND p.provider IS NULL AND p.offered AND b.amount=50 AND b.output_limit IS NULL)
  AND EXISTS(SELECT FROM response_bindings WHERE digest='before' AND uid=1 AND provider IS NULL)
 FROM api_keys WHERE name='existing'`, initial)
		check("原绑定保持环境授权，未补造历史质量样本或调度记录", `SELECT NOT EXISTS(SELECT FROM requests WHERE
 route_id IS NOT NULL OR route_generation<>0 OR route_revision<>0 OR route_strategy<>'' OR route_reason<>'' OR route_switched OR route_ok IS NOT NULL)
 AND NOT EXISTS(SELECT FROM response_bindings WHERE route_id IS NOT NULL OR route_generation<>0)`)
		check("余额、密钥冻结、预留与流水一致", `SELECT balance=500 AND balance=(SELECT sum(amount) FROM wallet_transactions WHERE uid=1)
 AND held=(SELECT sum(held) FROM api_keys WHERE uid=1)
 AND held=(SELECT sum(amount) FROM billing_reservations b JOIN requests r ON r.id=b.request_id WHERE state IN ('pending','review'))
 AND held=(SELECT held FROM wallet_transactions WHERE uid=1 ORDER BY id DESC LIMIT 1) FROM wallets WHERE uid=1`)
		if version >= "004" {
			check("比价密钥额度、模型范围与策略版本", `SELECT uid=1 AND id=2 AND active AND NOT deleted AND market
 AND quota=2500 AND spent=45 AND held=75 AND digest='fake-market' AND allowed_models=ARRAY['demo']
 AND routing=$1::jsonb AND routing_revision=$2 FROM api_keys WHERE name='comparison'`, routing, pass)
			check("原商家订阅、前序绑定和新旧两个报价", `SELECT EXISTS(SELECT FROM provider_subscriptions WHERE uid=1 AND provider='north')
 AND EXISTS(SELECT FROM response_bindings WHERE digest='prior-market' AND uid=1 AND model='demo' AND provider='north')
 AND EXISTS(SELECT FROM sellable_offers WHERE provider='north' AND id=3 AND input=40000)
 AND EXISTS(SELECT FROM requests WHERE id='paid' AND state='settled' AND price_id=2 AND fee=45 AND status=200 AND elapsed=111)
 AND EXISTS(SELECT FROM requests r JOIN billing_reservations b ON b.request_id=r.id JOIN model_prices p ON p.id=r.price_id
 WHERE r.id='inflight' AND r.uid=1 AND r.key_id=2 AND r.state=$1 AND b.amount=75 AND p.provider='north' AND p.id=2 AND p.input=30000)`, inflightState)
		} else {
			check("原标准客户未新增订阅或报价", "SELECT NOT EXISTS(SELECT FROM sellable_offers) AND NOT EXISTS(SELECT FROM provider_subscriptions)")
		}
		if pass == 0 {
			initial = []string{"demo"}
			exec("UPDATE api_keys SET allowed_models=ARRAY['demo'] WHERE id=1")
			if version >= "004" {
				routing = `{"strategy":"priority","providers":["north"],"fallback":false,"max_reserve":100,"rules":[]}`
				exec("UPDATE api_keys SET routing=$1::jsonb,routing_revision=1 WHERE id=2", routing)
			}
		}
	}
}
