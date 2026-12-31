// 入驻申请只操作临时 schema。使用真实管理员和客户会话检查访问边界、并发绑定、
// 旧报价与审核事务的一致性。整个流程不访问供应商，不发送客户通知。
package station

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// TestMerchantAccessText 验证数据库按 Unicode 字符限制，允许业务说明换行，拒绝无效控制字符。
func TestMerchantAccessText(t *testing.T) {
	if !merchantText(strings.Repeat("商", 48), 48, false) || merchantText(strings.Repeat("商", 49), 48, false) ||
		!merchantText("第一行\n第二行", 300, true) || merchantText("第一行\n第二行", 48, false) ||
		merchantText("测试\x00", 300, true) || merchantText("", 300, true) {
		t.Fatal("商家申请文本没有正确区分名称、业务说明和空输入")
	}
}

// merchantAccessFixture 在既有路由用例的独立库中增加第二名客户，以及一个直连、一个旧环境池。
// 运营申请审批只核对本地授权登记，不得借用付费 POST 或额外的上游探测。
func merchantAccessFixture(t *testing.T) *dispatchFixture {
	t.Helper()
	d := newDispatchFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("入驻流程不应访问上游") })
	d.exec(`INSERT INTO users(id,email,password) VALUES(803,'peer@example.test','disabled')`)
	d.exec(`INSERT INTO sessions VALUES($1,803,now()+interval '1 hour')`, d.s.digest("session", "merchant-peer"))
	d.s.providerKeys = map[string]string{"south": "rp-test-merchant-south"}
	d.route("merchant-north", "north", d.s.router, "test-merchant-north-token", 10, 0, true)
	return d
}

// merchantApplicationID 以会话接口重新读取，不假定序列在回滚或冲突后连续。
func merchantApplicationID(d *dispatchFixture, customer string) int {
	d.t.Helper()
	var data struct{ Applications []struct{ ID int } }
	body := d.must("/api/merchant/access", customer, "", 200).Body.Bytes()
	if json.Unmarshal(body, &data) != nil || len(data.Applications) == 0 || data.Applications[0].ID <= 0 {
		d.t.Fatal("未从客户接口读到申请编号")
	}
	return data.Applications[0].ID
}

// TestMerchantAccessLifecycle 覆盖登录会话边界、撤回、拒绝、重提、新建商家和审核资格变化。
// 客户不能指定绑定对象或代他人操作，审批不会把业务说明自动公开给访客或其他商家。
func TestMerchantAccessLifecycle(t *testing.T) {
	d := merchantAccessFixture(t)
	const (
		op          = "route-op"
		who         = "route-reader"
		peer        = "merchant-peer"
		user        = "/api/merchant/"
		admin       = "/api/admin/merchant/"
		application = `{"name":"  星云算力  ","description":"仅供审核的商业资料","authorized":true}`
	)
	d.must(user+"access", "", "", 401)
	d.must(user+"apply", "", application, 401)
	d.must(admin+"access", who, "", 403)
	d.must(admin+"access?status=unknown", op, "", 400)
	d.must(admin+"access?page=0", op, "", 400)
	d.must(user+"apply", op, application, 403)
	d.must(user+"apply", who, `{"name":"星云","description":"说明"}`, 400)
	d.must(user+"apply", who, `{"name":"星云","description":"说明","authorized":false}`, 400)
	d.must(user+"apply", who, `{"name":"星云","description":"  ","authorized":true}`, 400)
	for _, extra := range []string{`"provider":"north"`, `"uid":803`, `"status":"approved"`} {
		d.must(user+"apply", who, application[:len(application)-1]+","+extra+"}", 400)
	}
	d.must(user+"apply", who, application, 200)
	first := merchantApplicationID(d, who)
	d.must(user+"apply", who, application, 409)
	d.check(`(SELECT count(*)=1 FROM merchant_applications WHERE status='pending' AND uid=802 AND provider IS NULL AND name='星云算力') AND NOT EXISTS(SELECT FROM providers)`)
	// 两个客户之间没有申请可见性。客户返回体没有管理员标识、密文、消费或授权池资料。
	response := d.must(user+"access", peer, "", 200).Body.String()
	for _, v := range []string{"星云", "仅供审核", "route-op", "reader@example", "north", "south", "key_ciphertext", "buy_", "reviewed_by"} {
		if strings.Contains(response, v) {
			t.Errorf("他人申请泄露到当前客户视图，字段 %q", v)
		}
	}
	queue := d.must(admin+"access", op, "", 200).Body.String()
	for _, v := range []string{"星云算力", "reader@example", "north", "south"} {
		if !strings.Contains(queue, v) {
			t.Errorf("审核页缺少 %q", v)
		}
	}
	for _, v := range []string{"station", d.s.router, "rp-test-merchant-south", "test-merchant-north-token", "key_ciphertext", "buy_input"} {
		if strings.Contains(queue, v) {
			t.Errorf("审核页包含不应公开的字段 %q", v)
		}
	}
	firstID := fmt.Sprintf(`{"id":%d}`, first)
	d.must(user+"withdraw", peer, firstID, 404)
	d.must(user+"withdraw", who, firstID, 200)
	d.must(user+"withdraw", who, firstID, 404)
	d.must(admin+"approve", op, fmt.Sprintf(`{"id":%d,"provider":"north"}`, first), 409)
	d.must(user+"apply", who, application, 200)
	second := merchantApplicationID(d, who)
	d.must(admin+"reject", op, fmt.Sprintf(`{"id":%d,"reason":"  "}`, second), 400)
	d.must(admin+"reject", op, fmt.Sprintf(`{"id":%d,"reason":"请补齐资料"}`, second), 200)
	d.must(user+"apply", who, application, 200)
	third := merchantApplicationID(d, who)
	d.check(`(SELECT status='withdrawn' AND withdrawn IS NOT NULL FROM merchant_applications WHERE id=$1)
 AND (SELECT status='rejected' AND reason='请补齐资料' AND reviewed_by=801 FROM merchant_applications WHERE id=$2)`, first, second)
	approve := fmt.Sprintf(`{"id":%d,"provider":"north"}`, third)
	for _, path := range []string{"approve", "reject", "revoke"} {
		d.must(admin+path, peer, approve, 403)
	}
	d.must(admin+"approve", op, strings.Replace(approve, "north", "station", 1), 400)
	d.must(admin+"approve", op, strings.Replace(approve, "north", "absent", 1), 409)
	d.must(admin+"approve", op, strings.Replace(approve, `"north"`, `"north","confirm_existing":true`, 1), 409)
	// 模拟申请后被提为管理员，再被封禁。均须重新校验申请人的实际角色。
	d.exec("UPDATE users SET admin=true WHERE id=802")
	d.must(admin+"approve", who, approve, 403)
	d.must(admin+"reject", who, fmt.Sprintf(`{"id":%d,"reason":"自己审核"}`, third), 403)
	d.must(admin+"approve", op, approve, 409)
	d.exec("UPDATE users SET admin=false,banned=true WHERE id=802")
	d.must(admin+"approve", op, approve, 409)
	d.exec("UPDATE users SET banned=false WHERE id=802")
	// 触发审计约束失败，整个审批连同新建主体必须回滚。
	d.exec(`ALTER TABLE audit_logs ADD CONSTRAINT fail_approval CHECK (action<>'merchant-approve')`)
	d.must(admin+"approve", op, approve, 409)
	d.check(`NOT EXISTS(SELECT FROM providers) AND EXISTS(SELECT FROM merchant_applications WHERE id=$1 AND status='pending')`, third)
	d.exec("ALTER TABLE audit_logs DROP CONSTRAINT fail_approval")
	d.must(admin+"approve", op, approve, 200)
	d.must(admin+"approve", op, approve, 409)
	d.must(user+"withdraw", who, fmt.Sprintf(`{"id":%d}`, third), 404)
	d.must(user+"apply", who, application, 409)
	d.check(`EXISTS(SELECT FROM providers WHERE id='north' AND name='星云算力' AND description='' AND active)
 AND EXISTS(SELECT FROM merchant_applications WHERE id=$1 AND uid=802 AND status='approved' AND provider='north' AND reviewed_by=801)
 AND (SELECT count(*)=1 FROM audit_logs WHERE action='merchant-approve')
 AND NOT EXISTS(SELECT FROM audit_logs WHERE target LIKE '%仅供审核%')
 AND NOT EXISTS(SELECT FROM provider_subscriptions) AND NOT EXISTS(SELECT FROM requests)`, third)
	var granted struct {
		Access struct {
			ID             int
			Provider, Name string
			Active         bool
		}
		CanApply bool `json:"can_apply"`
	}
	if json.Unmarshal(d.must(user+"access", who, "", 200).Body.Bytes(), &granted) != nil || granted.Access.ID != third || granted.Access.Provider != "north" || granted.Access.Name != "星云算力" || !granted.Access.Active || granted.CanApply {
		t.Fatal("客户视图缺失所属商家或允许重复申请")
	}
}

// TestMerchantAccessExisting 只有明确确认当前名称才能绑定既有主体。验证旧资料与报价不变，
// 审核写日志失败时取消排期和撤销资格一并回滚，重新绑定只授权新代次。
func TestMerchantAccessExisting(t *testing.T) {
	d := merchantAccessFixture(t)
	const (
		op          = "route-op"
		customer    = "route-reader"
		owner       = "/api/merchant/"
		admin       = "/api/admin/merchant/"
		application = `{"name":"入驻名称","description":"审核信息","authorized":true}`
		provider    = `{"provider":"south","name":"原商家","description":"运营简介","active":false}`
		offer       = `{"provider":"south","model":"demo","input":2000000,"cached":250000,"output":3000000,"currency":"CNY","fx":1000000,"buyinput":154321,"active":true}`
	)
	d.must("/api/admin/provider", op, provider, 200)
	d.must("/api/admin/offer", op, offer, 200)
	d.must("/api/admin/price", op, `{"model":"later","input":8000000,"cached":7000000,"output":9000000,"currency":"CNY","fx":1000000,"contextlimit":2000,"outputlimit":1000,"active":true}`, 200)
	// 既有主体、报价及历史操作不能自动授予任一普通客户经营权。
	d.check("NOT EXISTS(SELECT FROM merchant_applications)")
	d.must(owner+"apply", customer, application, 200)
	id := merchantApplicationID(d, customer)
	raw := fmt.Sprintf(`{"id":%d,"provider":"south"}`, id)
	binding := fmt.Sprintf(`{"id":%d,"provider":"south","confirm_existing":true,"expected_name":"原商家"}`, id)
	d.must(admin+"approve", op, raw, 409)
	d.must(admin+"approve", op, strings.Replace(binding, "原商家", "旧名称", 1), 409)
	d.must(admin+"approve", op, strings.Replace(binding, "true", "false", 1), 409)
	d.must(admin+"approve", op, binding, 200)
	d.check(`EXISTS(SELECT FROM providers WHERE id='south' AND name='原商家' AND description='运营简介' AND NOT active)
 AND (SELECT count(*)=1 FROM model_prices WHERE provider='south' AND buy_input=154321)`)
	personal := d.must(owner+"access", customer, "", 200).Body.String()
	if !strings.Contains(personal, `"active":false`) || !strings.Contains(personal, "原商家") {
		t.Fatal("暂停的既有商家被静默启用或改名")
	}
	for _, forbidden := range []string{"运营简介", "154321", "rp-test-merchant-south", "buy_input", "route-op", "pools", "key_ciphertext"} {
		if strings.Contains(personal, forbidden) {
			t.Errorf("商家入驻视图不应包含 %q", forbidden)
		}
	}
	d.must("/api/admin/provider", op, strings.Replace(provider, "false", "true", 1), 200)
	// 模拟重新部署时撤掉最后一个旧环境授权。属主资格保留供查询，但启用状态必须是明确的 false。
	legacy := d.s.providerKeys
	d.s.providerKeys = nil
	if !strings.Contains(d.must(owner+"access", customer, "", 200).Body.String(), `"active":false`) {
		t.Fatal("空授权清单被解释为商家仍可用或状态未知")
	}
	d.s.providerKeys = legacy
	d.must("/api/admin/offer", op, strings.Replace(offer, "2000000", "2800000", 1), 409)
	// 两个型号分别处于排期与审核中。提案只关联本代次，取消时需保留原正式价格。
	d.exec(`INSERT INTO merchant_proposals(application_id,model,base_id,base_compact,current_id,kind,input,cached,output,requires_review,delay_hours,status,created,effective_at)
 SELECT $1,'demo',b.id,b.compact,o.id,'increase',2200000,250000,3000000,false,3,'scheduled',now(),now()+interval '3 hours'
 FROM current_prices b JOIN current_prices o USING(model)
 WHERE b.model='demo' AND b.provider IS NULL AND o.provider='south'`, id)
	d.exec(`INSERT INTO merchant_proposals(application_id,model,base_id,base_compact,kind,input,cached,output,requires_review,delay_hours,status)
 SELECT $1,model,id,compact,'listing',2200000,250000,3000000,true,0,'pending' FROM current_prices WHERE model='later' AND provider IS NULL`, id)
	revoke := fmt.Sprintf(`{"id":%d,"reason":"委托结束"}`, id)
	d.must(admin+"revoke", op, strings.Replace(revoke, "委托结束", "", 1), 400)
	d.must(admin+"revoke", op, strings.Replace(revoke, "委托结束", strings.Repeat("文", 301), 1), 400)
	d.exec("ALTER TABLE audit_logs ADD CONSTRAINT fail_revocation CHECK(action<>'merchant-revoke')")
	d.must(admin+"revoke", op, revoke, 409)
	d.check(`EXISTS(SELECT FROM merchant_applications WHERE id=$1 AND status='approved')
 AND (SELECT count(*)=2 FROM merchant_proposals WHERE application_id=$1 AND status IN ('pending','scheduled'))`, id)
	d.exec("ALTER TABLE audit_logs DROP CONSTRAINT fail_revocation")
	d.must(admin+"revoke", op, revoke, 200)
	d.must(admin+"revoke", op, revoke, 409)
	d.check(`EXISTS(SELECT FROM merchant_applications WHERE id=$1 AND status='revoked' AND reason='委托结束' AND revoked_by=801 AND reviewed_by=801)
 AND (SELECT count(*)=2 FROM merchant_proposals WHERE application_id=$1 AND status='cancelled' AND closed_by=801)
 AND (SELECT count(*)=1 FROM sellable_offers WHERE provider='south' AND input=2000000)
 AND (SELECT count(*)=1 FROM audit_logs WHERE action='merchant-revoke')
 AND NOT EXISTS(SELECT FROM requests)`, id)
	response := d.must(owner+"access", customer, "", 200).Body.String()
	if !strings.Contains(response, `"access":null`) || !strings.Contains(response, `"can_apply":true`) || !strings.Contains(response, "委托结束") {
		t.Fatal("资格撤销后客户仍持有旧授权或无法看到撤销原因")
	}
	d.must(owner+"apply", customer, application, 200)
	next := merchantApplicationID(d, customer)
	if next == id {
		t.Fatal("重新申请错误地复用了旧代次")
	}
	d.must(admin+"approve", op, fmt.Sprintf(`{"id":%d,"provider":"south","confirm_existing":true,"expected_name":"原商家"}`, next), 200)
	d.must(admin+"revoke", op, revoke, 409)
	d.check(`EXISTS(SELECT FROM merchant_applications WHERE id=$1 AND status='approved')
 AND NOT EXISTS(SELECT FROM merchant_proposals WHERE application_id=$1 OR status<>'cancelled')`, next)
}

// TestMerchantAccessConcurrent 使用两个账号同时争取同一授权池。跨实例的数据库唯一约束和行锁
// 必须保证一名申请人、一份商家授权，失败的审核不能吞掉其他人的待审申请。
func TestMerchantAccessConcurrent(t *testing.T) {
	d := merchantAccessFixture(t)
	const (
		op      = "route-op"
		who     = "route-reader"
		peer    = "merchant-peer"
		apply   = "/api/merchant/apply"
		approve = "/api/admin/merchant/approve"
		body    = `{"name":"北辰","description":"授权事项","authorized":true}`
	)
	// 同步起跑，所有写入返回后才查询审计，不能用固定睡眠假设请求先后顺序。
	compete := func(path, auth string, payloads ...string) {
		t.Helper()
		start := make(chan struct{})
		results := make(chan int, len(payloads))
		for _, payload := range payloads {
			go func() {
				<-start
				results <- call(d.h, path, auth, payload).Code
			}()
		}
		close(start)
		accepted := 0
		for range payloads {
			switch status := <-results; status {
			case 200:
				accepted++
			case 409:
			default:
				t.Errorf("并发处理 %s 收到非预期状态 %d", path, status)
			}
		}
		if accepted != 1 {
			t.Fatalf("并发处理 %s 应仅成功一次，实际 %d 次", path, accepted)
		}
	}
	compete(apply, who, body, body, body, body)
	d.must(apply, peer, strings.Replace(body, "北辰", "星辰", 1), 200)
	d.must("/api/admin/provider", op, `{"provider":"north","name":"北辰","active":true}`, 200)
	confirm := func(auth string) string {
		return fmt.Sprintf(`{"id":%d,"provider":"north","confirm_existing":true,"expected_name":"北辰"}`, merchantApplicationID(d, auth))
	}
	compete(approve, op, confirm(who), confirm(peer))
	d.check(`(SELECT count(*)=1 FROM merchant_applications WHERE provider='north' AND status='approved')
 AND (SELECT count(*)=1 FROM merchant_applications WHERE provider IS NULL AND status='pending')
 AND (SELECT count(*)=1 FROM audit_logs WHERE action='merchant-approve')
 AND (SELECT count(*)=2 FROM audit_logs WHERE action='merchant-apply')`)
	approved := d.must("/api/admin/merchant/access?status=approved&page=1", op, "", 200).Body.String()
	if !strings.Contains(approved, `"bound":true`) {
		t.Fatal("审核列表没有标记已绑定授权池")
	}
}

// TestMerchantAccessWithdrawRace 在同一待审行上并发撤回与通过。按提交顺序只有一种有效结果，
// 撤回胜出时不能留下误建的主体，批准胜出时必须有对应的商家与审计。
func TestMerchantAccessWithdrawRace(t *testing.T) {
	d := merchantAccessFixture(t)
	d.must("/api/merchant/apply", "route-reader", `{"name":"商家甲","description":"业务说明","authorized":true}`, 200)
	id := merchantApplicationID(d, "route-reader")
	start := make(chan struct{})
	approval, withdrawal := make(chan int, 1), make(chan int, 1)
	go func() {
		<-start
		approval <- call(d.h, "/api/admin/merchant/approve", "route-op", fmt.Sprintf(`{"id":%d,"provider":"north"}`, id)).Code
	}()
	go func() {
		<-start
		withdrawal <- call(d.h, "/api/merchant/withdraw", "route-reader", fmt.Sprintf(`{"id":%d}`, id)).Code
	}()
	close(start)
	a, w := <-approval, <-withdrawal
	switch {
	case a == 200 && w == 404:
		d.check(`EXISTS(SELECT FROM merchant_applications WHERE id=$1 AND status='approved' AND provider='north')
 AND EXISTS(SELECT FROM providers WHERE id='north') AND EXISTS(SELECT FROM audit_logs WHERE action='merchant-approve')`, id)
	case a == 409 && w == 200:
		d.check(`EXISTS(SELECT FROM merchant_applications WHERE id=$1 AND status='withdrawn' AND provider IS NULL)
 AND NOT EXISTS(SELECT FROM providers) AND EXISTS(SELECT FROM audit_logs WHERE action='merchant-withdraw')`, id)
	default:
		t.Fatalf("审批与撤回必须互斥，实际状态为审批 %d，撤回 %d", a, w)
	}
	d.check(`(SELECT count(*)=1 FROM audit_logs WHERE action IN ('merchant-approve','merchant-withdraw'))`)
}
