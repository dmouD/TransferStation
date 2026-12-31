// 端到端压测只连接专用回环测试服务。测试在临时 schema 内运行，不读取开发或生产的 DATABASE_URL。
package station

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// fixture 创建独立模式，执行真实迁移。Redis 也必须使用测试专属数据库，脚本不清空已有键。
func fixture(t *testing.T, router http.HandlerFunc) *Server {
	t.Helper()
	dsn, cache := os.Getenv("TS_TEST_PG"), os.Getenv("TS_TEST_REDIS")
	if dsn == "" || cache == "" {
		t.Skip("集成测试需运行 tests/integration.sh")
	}
	if !strings.Contains(dsn, "@127.0.0.1:") || !strings.HasPrefix(cache, "redis://127.0.0.1:") {
		t.Fatal("仅使用回环测试库")
	}
	upstream := httptest.NewServer(router)
	t.Cleanup(upstream.Close)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("test_%d", time.Now().UnixNano())
	if _, err = conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, err := conn.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		if err != nil {
			t.Error(err)
		}
		conn.Close(ctx)
	})
	t.Setenv("DATABASE_URL", dsn+"&search_path="+schema)
	t.Setenv("REDIS_URL", cache)
	t.Setenv("LOCAL_MAIL", "1")
	t.Setenv("APP_SECRET", token(32))
	t.Setenv("ADMIN_TOTP_SECRET", "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567")
	t.Setenv("PUBLIC_ORIGIN", "http://127.0.0.1:5321")
	t.Setenv("ROUTER_URL", upstream.URL)
	t.Setenv("ROUTER_HOST", "")
	t.Setenv("ROUTER_KEY", "rp-mock")
	t.Setenv("ROUTER_PROVIDER_KEYS", "")
	t.Setenv("ALERT_EMAIL", "")
	s, err := Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// TestSoak 将十个并发客户请求持续送入 HTTP 网关，逐次核验终止帧，结束后交叉核对资金、流水、密钥和连接数。
func TestSoak(t *testing.T) {
	duration := os.Getenv("TS_SOAK")
	if duration == "" {
		t.Skip("设置 TS_SOAK=30m 运行长测")
	}
	d, err := time.ParseDuration(duration)
	if err != nil {
		t.Fatal(err)
	}
	// 比价模式让十路请求交替使用短、长输出，同一型号会分别选中两家商家。
	// 两家给出同样的实际 Token 数，价格和最终费用不同，便于检查并发时是否用错授权或快照。
	market := os.Getenv("TS_MARKET_SOAK") == "1"
	var inFlight, peak, shortCalls, longCalls atomic.Int64
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if market {
			if r.Method == "GET" {
				io.WriteString(w, `{"data":[{"id":"ts-demo"}]}`)
				return
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error("读取模拟请求失败")
				return
			}
			short := strings.Contains(string(body), `"max_output_tokens":256`)
			expected := "Bearer rp-south"
			if short {
				expected = "Bearer rp-north"
				shortCalls.Add(1)
			} else {
				longCalls.Add(1)
			}
			if r.Header.Get("Authorization") != expected {
				t.Error("并发调用的工作空间授权与报价不一致")
			}
		}
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"test\"}\n\n")
		w.(http.Flusher).Flush()
		time.Sleep(time.Second)
		fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"%s\",\"usage\":{\"input_tokens\":100,\"output_tokens\":10,\"input_tokens_details\":{\"cached_tokens\":80}}}}\n\n", token(18))
	})
	ctx := context.Background()
	_, err = s.db.Exec(ctx, `UPDATE settings SET key_concurrency=10;
 INSERT INTO users(email,password,concurrency,rpm) VALUES('test@localhost','disabled',10,2000);
 INSERT INTO wallets(uid,balance) VALUES(1,100000000);
 INSERT INTO models VALUES('ts-demo',true);
 INSERT INTO channel_models VALUES('router','ts-demo');
 INSERT INTO model_prices(model,input,cached,output,buy_input,buy_cached,buy_output,currency,fx,context_limit,output_limit,compact)
 VALUES('ts-demo',1000000,250000,2000000,0,0,0,'CNY',1000000,20000,4000,true)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(ctx, "INSERT INTO api_keys(uid,digest,name,prefix) VALUES(1,$1,'test','ts')", s.digest("key", "sk-ts-test")); err != nil {
		t.Fatal(err)
	}
	if market {
		s.providerKeys = map[string]string{"north": "rp-north", "south": "rp-south"}
		_, err = s.db.Exec(ctx, `INSERT INTO providers(id,name,active) VALUES('north','北方',true),('south','南方',true);
 INSERT INTO provider_subscriptions(uid,provider) VALUES(1,'north'),(1,'south');
 INSERT INTO model_prices(provider,model,input,cached,output,buy_input,buy_cached,buy_output,currency,fx,context_limit,output_limit,compact)
 VALUES ('north','ts-demo',1000000,250000,10000000,0,0,0,'CNY',1000000,20000,4000,true),
 ('south','ts-demo',2000000,250000,1000000,0,0,0,'CNY',1000000,20000,4000,false);
 UPDATE api_keys SET market=true`)
		if err != nil {
			t.Fatal(err)
		}
	}
	api := httptest.NewServer(s.API())
	defer api.Close()
	client := api.Client()
	client.Timeout = 20 * time.Second
	until := time.Now().Add(d)
	var count atomic.Int64
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			short := i%2 == 0
			for time.Now().Before(until) {
				payload := `{"model":"ts-demo","input":"hello","stream":true}`
				provider := ""
				if market {
					provider = "south"
					if short {
						payload = `{"model":"ts-demo","input":"hello","stream":true,"max_output_tokens":256}`
						provider = "north"
					}
					short = !short
				}
				req, _ := http.NewRequest("POST", api.URL+"/v1/responses", strings.NewReader(payload))
				req.Header.Set("Authorization", "Bearer sk-ts-test")
				resp, e := client.Do(req)
				if e != nil {
					t.Error(e)
					return
				}
				b, e := io.ReadAll(resp.Body)
				resp.Body.Close()
				if e != nil || resp.StatusCode != 200 || resp.Header.Get("X-Station-Provider") != provider || !strings.Contains(string(b), "response.completed") {
					t.Errorf("压测中断 HTTP %d %v", resp.StatusCode, e)
					return
				}
				count.Add(1)
			}
		})
	}
	wg.Wait()
	var ok bool
	expectedFee := 60 * count.Load()
	if market {
		if shortCalls.Load() == 0 || longCalls.Load() == 0 || shortCalls.Load()+longCalls.Load() != count.Load() {
			t.Fatal("商家请求数量异常")
		}
		expectedFee = 140*shortCalls.Load() + 70*longCalls.Load()
	}
	err = s.db.QueryRow(ctx, `SELECT (SELECT count(*) FROM requests)=$1::bigint AND
 (SELECT count(*) FROM wallet_transactions WHERE kind='settled')=$1 AND
 (SELECT count(*) FROM requests r JOIN model_prices p ON p.id=r.price_id JOIN billing_reservations b ON b.request_id=r.id
 WHERE r.state='settled' AND ((p.provider IS NULL AND r.fee=60 AND b.amount=28000)
 OR (p.provider='north' AND r.fee=140 AND b.amount=22560)
 OR (p.provider='south' AND r.fee=70 AND b.amount=44000)))=$1 AND
 (SELECT held=0 AND balance=100000000-$2::bigint FROM wallets) AND
 (SELECT held=0 AND spent=$2 FROM api_keys)`, count.Load(), expectedFee).Scan(&ok)
	if err != nil || !ok || peak.Load() != 10 || s.db.Stat().AcquiredConns() != 0 {
		t.Errorf("核账或并发异常 %v %v", ok, err)
	}
	t.Logf("并发峰值 %d，完成 %d 笔，结算 %d 微元，数据库占用连接 %d", peak.Load(), count.Load(), expectedFee, s.db.Stat().AcquiredConns())
}
