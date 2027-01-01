// 线路健康根据实际目录请求和已发出的推理被动采样。不定时发送付费探针，也不把客户取消或参数错误算成上游故障。
// 熔断状态由 PostgreSQL 跨实例共享，和钱包分开提交。记录健康失败不能阻止在途推理结算。
package station

import (
	"context"
	"log"
	"time"

	"github.com/gin-gonic/gin"
)

// healthSignal 的目录与推理各自连续三次失败后暂停新流量 60 秒，相邻失败间隔超过 5 分钟重新计数。
// 已进入冷却的在途请求不能延长或提前解除冷却。凭据轮换后旧代次的写入不能影响新线路。
// 仅使用已知的列名，绝不拼接客户参数；用单行原子 upsert 处理多个实例同时观测失败。
func (s *Server) healthSignal(r upstreamRoute, catalog, success bool) {
	if r.ID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	target, other := "call", "catalog"
	if catalog {
		target, other = other, target
	}
	count, stamp := target+"_failures", target+"_at"
	var err error
	if success {
		_, err = s.db.Exec(ctx, `UPDATE route_health SET `+count+`=0,`+stamp+`=NULL
 WHERE route_id=$1 AND generation=$2 AND `+count+`>0 AND cooldown_until IS NULL`, r.ID, r.Generation)
	} else {
		restart := `h.generation<>excluded.generation OR h.cooldown_until IS NOT NULL`
		prev := `CASE WHEN ` + restart + ` OR h.` + stamp + ` IS NULL OR h.` + stamp + `<now()-interval '5 minutes' THEN 0 ELSE h.` + count + ` END`
		_, err = s.db.Exec(ctx, `INSERT INTO route_health AS h(route_id,generation,`+count+`,`+stamp+`)
 VALUES($1,$2,1,now()) ON CONFLICT(route_id) DO UPDATE SET
 generation=excluded.generation,`+count+`=1+(`+prev+`),`+stamp+`=now(),
 `+other+`_failures=CASE WHEN `+restart+` THEN 0 ELSE h.`+other+`_failures END,
 cooldown_until=CASE WHEN (`+prev+`)>=2 THEN now()+interval '60 seconds' END
 WHERE h.generation<excluded.generation OR (h.generation=excluded.generation AND (h.cooldown_until IS NULL OR h.cooldown_until<=now()))`, r.ID, r.Generation)
	}
	if err != nil {
		log.Printf("线路健康写入失败 route=%s", r.ID)
	}
}

// signal 仅以真实请求结果写入技术信号。人工核对和超时回收没有 HTTP 状态，保持原信号。
// HTTP 200 建流后断开或没有可用量不算成功。只有计量可信的截断才保持中性，
// 取消、内容参数错误与待确认冲突不惩罚线路。
func (o outcome) signal() *bool {
	if o.limited && o.meter != nil {
		return nil
	}
	success := false
	switch {
	case o.status == 200:
		success = o.meter != nil
	case o.status >= 500 || o.status == 429 || o.status == 401 || o.status == 403:
	default:
		return nil
	}
	return &success
}

// quality 保存最近一小时完成的可比较调用。成功率为整数万分比，latency 是成功调用全程耗时中位数（毫秒）。
// 未有成功记录时指针为空，不能把缺失耗时当作 0 毫秒。客户取消、参数拒绝和未结事件不进入分母。
type quality struct {
	Samples    int64
	SuccessBPS int
	Latency    *int
}

// 同一技术口径用于运维页与商家比较。是否有用量由请求首次技术结果决定，人工补账不改变信号。
const qualityCols = `count(*), (10000*count(*) FILTER(WHERE r.route_ok)/count(*))::int,
 percentile_disc(0.5) WITHIN GROUP(ORDER BY r.elapsed) FILTER(WHERE r.route_ok)`
const qualityWhere = `r.created>=now()-interval '1 hour' AND r.route_ok IS NOT NULL`

// fields 生成前端可直接展示的摘要。没有样本时成功率也为 null。
func (q quality) fields() gin.H {
	var rate any
	if q.Samples > 0 {
		rate = q.SuccessBPS
	}
	return gin.H{"samples": q.Samples, "success_bps": rate, "latency_ms": q.Latency}
}

type signalKey struct{ provider, model, endpoint string }

// marketQuality 聚合同一商家、同一公开型号、同一客户入口协议的调用。
// 不把 Compact 与普通推理混在一起。没有样本时按零值处理，无需执行额外上游请求。
func (s *Server) marketQuality(ctx context.Context, model, endpoint string) (map[signalKey]quality, error) {
	rows, err := s.db.Query(ctx, `SELECT p.provider,r.model,r.endpoint,`+qualityCols+`
 FROM requests r JOIN model_prices p ON p.id=r.price_id
 WHERE p.provider IS NOT NULL AND `+qualityWhere+` AND ($1::text='' OR r.model=$1) AND ($2::text='' OR r.endpoint=$2)
 GROUP BY p.provider,r.model,r.endpoint`, model, endpoint)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[signalKey]quality{}
	for rows.Next() {
		var k signalKey
		var q quality
		if err := rows.Scan(&k.provider, &k.model, &k.endpoint, &q.Samples, &q.SuccessBPS, &q.Latency); err != nil {
			return nil, err
		}
		result[k] = q
	}
	return result, rows.Err()
}

// routeStates 一次读取所有直连线路当前代次的状态。使用数据库时钟判断是否仍在冷却期。
func (s *Server) routeStates(ctx context.Context) (map[string]routeState, error) {
	rows, err := s.db.Query(ctx, `SELECT h.route_id,h.generation,
 CASE WHEN h.cooldown_until<=now() THEN 0 ELSE greatest(
 CASE WHEN h.catalog_at>now()-interval '5 minutes' THEN h.catalog_failures ELSE 0 END,
 CASE WHEN h.call_at>now()-interval '5 minutes' THEN h.call_failures ELSE 0 END) END,
 CASE WHEN h.cooldown_until>now() THEN h.cooldown_until END FROM route_health h`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := map[string]routeState{}
	for rows.Next() {
		var id string
		var st routeState
		if err := rows.Scan(&id, &st.generation, &st.failures, &st.until); err != nil {
			return nil, err
		}
		states[id] = st
	}
	return states, rows.Err()
}

type routeState struct {
	generation, failures int
	until                *time.Time
}

// routeHealth 用两次批量读取装配运营面板，历史代次的告警和指标不跟随换钥后的新线路。
func (s *Server) routeHealth(ctx context.Context, routes []upstreamRoute) (map[string]gin.H, error) {
	states, err := s.routeStates(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `SELECT r.route_id,`+qualityCols+` FROM requests r
 JOIN upstream_routes u ON u.id=r.route_id AND u.generation=r.route_generation WHERE `+qualityWhere+` GROUP BY r.route_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	metrics := map[string]quality{}
	for rows.Next() {
		var id string
		var q quality
		if err := rows.Scan(&id, &q.Samples, &q.SuccessBPS, &q.Latency); err != nil {
			return nil, err
		}
		metrics[id] = q
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	data := make(map[string]gin.H, len(routes))
	for _, r := range routes {
		st := states[r.ID]
		if st.generation != r.Generation {
			st = routeState{}
		}
		m := metrics[r.ID].fields()
		m["failures"], m["cooldown_until"] = st.failures, st.until
		data[r.ID] = m
	}
	return data, nil
}
