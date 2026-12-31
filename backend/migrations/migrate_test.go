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

// TestUpgradeKeyModels 分别从 002 和 003 升级并重启，验证旧价格、密钥、响应归属和在途冻结不被重置。
func TestUpgradeKeyModels(t *testing.T) {
	for _, version := range []string{"002", "003"} {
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
	exec("CREATE TABLE schema_migrations(version text PRIMARY KEY)")
	before := []string{"001_base.sql", "002_reconciliation.sql"}
	if version == "003" {
		before = append(before, "003_key_models.sql")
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
	exec(`INSERT INTO wallets(uid,balance,held) VALUES(1,500,50);
 INSERT INTO models VALUES('demo',true);
 INSERT INTO channel_models VALUES('router','demo');
 INSERT INTO model_prices(model,input,cached,output,buy_input,buy_cached,buy_output,currency,fx,context_limit,output_limit,compact)
 VALUES('demo',1000000,250000,2000000,0,0,0,'CNY',1000000,2000,100,true);
 INSERT INTO requests(id,uid,key_id,price_id,multiplier,model,endpoint) VALUES('prior',1,1,1,10000,'demo','/v1/responses');
 INSERT INTO billing_reservations VALUES('prior',50);
 INSERT INTO response_bindings(digest,uid,model) VALUES('before',1,'demo')`)
	initial := []string{}
	if version == "003" {
		initial = []string{"demo"}
		exec("UPDATE api_keys SET allowed_models=ARRAY['demo'] WHERE id=1")
	}
	check := func(expected []string) {
		t.Helper()
		if err := Run(ctx, pool); err != nil {
			t.Fatal(err)
		}
		var ok bool
		err := pool.QueryRow(ctx, `SELECT allowed_models=$1 AND id=1 AND uid=1 AND active AND NOT deleted
  AND NOT market AND quota=1000 AND spent=100 AND held=50 AND digest='fake'
  AND EXISTS(SELECT FROM requests r JOIN billing_reservations b ON b.request_id=r.id
  JOIN current_prices p ON p.id=r.price_id WHERE r.id='prior' AND r.state='pending' AND p.provider IS NULL AND p.offered AND b.amount=50)
  AND EXISTS(SELECT FROM response_bindings WHERE digest='before' AND uid=1 AND provider IS NULL)
  AND NOT EXISTS(SELECT FROM sellable_offers) AND NOT EXISTS(SELECT FROM provider_subscriptions) FROM api_keys WHERE name='existing'`, expected).Scan(&ok)
		if err != nil || !ok {
			t.Fatalf("升级后旧密钥或额度发生意外变化，期望范围 %v，错误 %v", expected, err)
		}
	}
	check(initial)
	exec("UPDATE api_keys SET allowed_models=ARRAY['demo'] WHERE id=1")
	check([]string{"demo"})
}
