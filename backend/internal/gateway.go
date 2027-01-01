// 网关统一处理客户鉴权、限流、选路与预扣。外部客户的密钥、连接信息和上游账号选择头永远不直接透传。
package station

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"transferstation/internal/wire"

	"github.com/andybalholm/brotli"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/klauspost/compress/zstd"
)

type identity struct {
	plan                                     *transferPlan
	policy                                   routingPolicy
	revision                                 int
	bound                                    *routeBinding
	seed                                     string
	market                                   bool // 只有客户显式开启的密钥才使用订阅商家的报价。
	uid, key, rpm, limit, capacity, keyLimit int
	multiplier                               int64
	models                                   []string // 空数组表示允许全部开放型号，非空时按完整 ID 匹配。
}

// identify 一次加载帐户、密钥和全局限制。只有客户密钥可调用，拒绝 rp- 或浏览器 Cookie。
func (s *Server) identify(c *gin.Context) (identity, error) {
	var k identity
	scheme, v, ok := strings.Cut(c.GetHeader("Authorization"), " ")
	// Anthropic SDK 可用 x-api-key 访问 Messages 和目录。禁止重复或混用身份头，
	// 确保网关、代理和框架不会各自取到不同的客户身份。出站总是重新装配商业授权。
	auth, apiKey := c.Request.Header.Values("Authorization"), c.Request.Header.Values("X-Api-Key")
	if len(auth)+len(apiKey) != 1 {
		return k, fail(401, "请只使用一份客户 API 密钥")
	}
	if len(apiKey) == 1 && (c.Request.URL.Path == "/v1/messages" || c.Request.URL.Path == "/v1/models") {
		scheme, v, ok = "Bearer", apiKey[0], true
	}
	if !ok || !strings.EqualFold(scheme, "Bearer") || !strings.HasPrefix(v, "sk-ts-") {
		return k, fail(401, "需要客户 API 密钥")
	}
	err := s.db.QueryRow(c, "SELECT u.id,k.id,u.rpm,u.concurrency,s.capacity,s.key_concurrency,g.multiplier,k.allowed_models,k.market,k.routing,k.routing_revision FROM api_keys k JOIN users u ON u.id=k.uid JOIN pricing_groups g ON g.id=k.group_id CROSS JOIN settings s WHERE k.digest=$1 AND k.active AND NOT k.deleted AND NOT u.banned", s.digest("key", v)).Scan(&k.uid, &k.key, &k.rpm, &k.limit, &k.capacity, &k.keyLimit, &k.multiplier, &k.models, &k.market, &k.policy, &k.revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return k, fail(401, "密钥无效或已停用")
	}
	return k, err
}

// 每个请求在三个有序集合里占用相同的租约编号。脚本在 Redis 内原子完成检查和占位，
// 过期时间大于请求的总超时，进程异常退出后无需人工归零；释放时只删除自己的编号。
const acquireScript = `
local now=tonumber(redis.call('TIME')[1])
for i,k in ipairs(KEYS) do
 redis.call('ZREMRANGEBYSCORE', k,'-inf',now)
 if redis.call('ZCARD',k)>=tonumber(ARGV[i]) then return 0 end
end
for _,k in ipairs(KEYS) do
 redis.call('ZADD',k,now+420,ARGV[4])
 redis.call('EXPIRE',k,430)
end
return 1`

// acquire 先取得租约再读取请求正文，防止大请求绕开并发限制。清理操作不能依赖已断开的客户端上下文。
func (s *Server) acquire(ctx context.Context, k identity, id string) (func(), error) {
	keys := []string{"ts:all", fmt.Sprintf("ts:uid:%d", k.uid), fmt.Sprintf("ts:key:%d", k.key)}
	n, e := s.cache.Eval(ctx, acquireScript, keys, k.capacity, k.limit, k.keyLimit, id).Int()
	if e != nil {
		return nil, fail(503, "并发控制不可用")
	}
	if n != 1 {
		return nil, fail(429, "并发已达上限")
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		pipe := s.cache.Pipeline()
		for _, v := range keys {
			pipe.ZRem(ctx, v, id)
		}
		pipe.Exec(ctx)
	}, nil
}

// upstream 只向已选中的服务端授权源发送一次请求。独立线路不使用 RouterAPI 的虚拟 Host，
// 来源、外部 Cookie、客户密钥和任何选路头一律不透传。关闭请求体重建，禁止隐式重放 POST。
func (s *Server) upstream(ctx context.Context, path string, b []byte, session string, r upstreamRoute, after string) (*http.Response, error) {
	if r.Key == "" || r.Origin == "" || r.ID != "" && !s.routes.allowed[r.Origin] {
		return nil, fail(503, "上游尚未配置")
	}
	method := "GET"
	// 入站路径和查询串不能交给客户端拼接，授权只适用于该协议登记的端点。
	if !r.Protocol.Valid() || b == nil && path != "/v1/models" || b != nil && path != r.Protocol.Path() && !(path == "/v1/responses/compact" && r.Protocol == wire.Responses && r.Compact) {
		return nil, fail(503, "上游协议与端点不一致")
	}
	if b != nil {
		method = "POST"
	}
	req, err := http.NewRequestWithContext(ctx, method, r.Origin+path, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	// 分页仅使用上一页最后一个真实 ID。不会采用上游提供的下一页 URL 或入站查询串。
	if after != "" {
		if b != nil || r.Protocol != wire.Messages || !validName.MatchString(after) {
			return nil, fail(502, "上游目录游标无效")
		}
		q := req.URL.Query()
		q.Set("after_id", after)
		q.Set("limit", "1000")
		req.URL.RawQuery = q.Encode()
	}
	req.GetBody = nil
	if r.ID == "" && r.Host != "" {
		req.Host = r.Host
	}
	if r.Protocol == wire.Messages {
		req.Header.Set("X-Api-Key", r.Key)
		req.Header.Set("Anthropic-Version", "2023-06-01")
	} else {
		req.Header.Set("Authorization", "Bearer "+r.Key)
	}
	req.Header.Set("Content-Type", "application/json")
	if session != "" && r.Protocol == wire.Responses {
		req.Header.Set("Session-Id", session)
	}
	return s.http.Do(req)
}

// decodeBody 压缩前后都限制为 16 MiB，防止极小压缩包占用过多内存。支持 Codex 发送的 zstd 数据。
func decodeBody(c *gin.Context) (map[string]json.RawMessage, error) {
	const max = 16 << 20
	var reader io.Reader = http.MaxBytesReader(c.Writer, c.Request.Body, max)
	switch strings.ToLower(c.GetHeader("Content-Encoding")) {
	case "", "identity":
	case "gzip", "deflate":
		var z io.ReadCloser
		var err error
		if strings.EqualFold(c.GetHeader("Content-Encoding"), "gzip") {
			z, err = gzip.NewReader(reader)
		} else {
			z, err = zlib.NewReader(reader)
		}
		if err != nil {
			return nil, fail(400, "压缩数据无效")
		}
		defer z.Close()
		reader = z
	case "br":
		reader = brotli.NewReader(reader)
	case "zstd":
		z, err := zstd.NewReader(reader, zstd.WithDecoderMaxMemory(32<<20), zstd.WithDecoderConcurrency(1))
		if err != nil {
			return nil, fail(400, "压缩数据无效")
		}
		defer z.Close()
		reader = z
	default:
		return nil, fail(415, "不支持的压缩格式")
	}
	data, err := io.ReadAll(io.LimitReader(reader, max+1))
	var large *http.MaxBytesError
	if len(data) > max || errors.As(err, &large) {
		return nil, fail(413, "请求超过 16 MiB")
	}
	var body map[string]json.RawMessage
	if err != nil || json.Unmarshal(data, &body) != nil || body == nil {
		return nil, fail(400, "请求格式无效")
	}
	return body, nil
}

func str(raw json.RawMessage) string { var v string; json.Unmarshal(raw, &v); return v }

// checkItems 不开放共享账号下的文件、会话、向量库和任意历史条目读取。普通工具参数和消息原样保留。
func checkItems(v any) bool {
	switch item := v.(type) {
	case []any:
		for _, x := range item {
			if !checkItems(x) {
				return false
			}
		}
	case map[string]any:
		if item["type"] == "item_reference" || item["additional_tools"] != nil || item["file_id"] != nil || item["vector_store_ids"] != nil {
			return false
		}
		for _, x := range item {
			if !checkItems(x) {
				return false
			}
		}
	}
	return true
}

// prepare 限制可计费功能，并为客户提供独立的缓存与前序响应命名空间。
// 服务端托管工具可能单独扣费，因此只放行本地工具和不执行外部调用的定义。
func (s *Server) prepare(c *gin.Context, k identity, b map[string]json.RawMessage, p *price) (string, int, error) {
	bad := fail(400, "请求包含未开放的能力或参数")
	compact := strings.HasSuffix(c.Request.URL.Path, "/compact")
	model := str(b["model"])
	out := k.plan.request.MaxOutput
	if k.plan.source == wire.Responses {
		// 原生特性不经过消息格式转换。移除外部标识，后面统一写入租户隔离摘要。
		delete(b, "user")
		delete(b, "metadata")
		delete(b, "client_metadata")
		delete(b, "safety_identifier")
		if compact && !p.Compact {
			return "", 0, fail(400, "当前模型未开放 Compact")
		}
		if b["route"] != nil || b["upstream"] != nil || b["routing"] != nil || b["provider"] != nil || b["channel"] != nil || b["router"] != nil || b["conversation"] != nil || b["prompt"] != nil || b["background"] != nil && string(b["background"]) != "false" || b["service_tier"] != nil && str(b["service_tier"]) != "default" && str(b["service_tier"]) != "auto" {
			return "", 0, bad
		}
		if stream := string(b["stream"]); stream != "" && stream != "false" && (compact || stream != "true") {
			return "", 0, bad
		}
		var input any
		if b["input"] != nil && (json.Unmarshal(b["input"], &input) != nil || !checkItems(input)) {
			return "", 0, bad
		}
		for _, field := range []string{"tools", "additional_tools"} {
			raw := b[field]
			if raw == nil {
				continue
			}
			if !wire.ClientTools(raw) {
				return "", 0, bad
			}
		}
		if raw := b["previous_response_id"]; raw != nil && string(raw) != "null" {
			// 绑定检查发生在任何商家目录查询前。切换计费模式不得把原响应编号交给别的商家。
			k.bound = &routeBinding{digest: s.digest("response", str(raw))}
			err := s.db.QueryRow(c, `SELECT coalesce(provider,''),coalesce(route_id,''),route_generation FROM response_bindings WHERE digest=$1 AND uid=$2 AND model=$3
 AND (provider IS NOT NULL)=$4 AND created>now()-interval '30 days'`, k.bound.digest, k.uid, model, k.market).Scan(&k.bound.provider, &k.bound.id, &k.bound.generation)
			if errors.Is(err, pgx.ErrNoRows) {
				return "", 0, fail(409, "前序响应不可用，请开启新对话")
			}
			if err != nil {
				return "", 0, err
			}
		}
		// Compact 按模型固定上限预扣，不允许不同兼容实现自行套用另一套上限。
		if compact && b["max_output_tokens"] != nil {
			return "", 0, fail(400, "Compact 不接受 max_output_tokens")
		}
		if !compact {
			b["max_output_tokens"] = json.RawMessage(strconv.Itoa(out))
		}
	}
	// 会话只提供确定性的同级权重抽样，不得绕过商家、健康、型号及续聊检查。
	hint := ""
	for _, name := range []string{"session-id", "session_id", "x-session-id", "thread-id", "thread_id", "x-claude-code-session-id"} {
		if hint = c.GetHeader(name); hint != "" {
			break
		}
	}
	cacheHint := ""
	if raw := b["prompt_cache_key"]; raw != nil && string(raw) != "null" {
		cacheHint = str(raw)
		if cacheHint == "" {
			return "", 0, bad
		}
		if hint == "" {
			hint = cacheHint
		}
	}
	ns := fmt.Sprintf("customer:%d", k.uid)
	k.seed = token(16)
	if hint != "" {
		k.seed = s.digest(ns+":dispatch:"+model, hint)
	}
	if k.market {
		previous := ""
		if k.bound != nil {
			previous = k.bound.provider
		}
		selected, err := s.bestOffer(c.Request.Context(), k, model, previous, out, compact)
		if err != nil {
			return "", 0, err
		}
		*p = selected
		ns += ":provider:" + p.Provider
	} else {
		d, err := s.standardRoute(c.Request.Context(), model, compact, k.bound, k.seed, k.plan)
		if err != nil {
			return "", 0, err
		}
		p.decision = d
	}
	if k.bound != nil {
		p.decision.previousDigest = k.bound.digest
	}
	route := p.decision.route
	if route.ID != "" {
		ns += fmt.Sprintf(":route:%s:%d", route.ID, route.Generation)
		b["model"], _ = json.Marshal(route.target(model))
	}
	session := ""
	if hint != "" {
		session = s.digest(ns, hint)
		if cacheHint != "" {
			b["prompt_cache_key"], _ = json.Marshal(s.digest(ns, cacheHint))
		} else if !compact {
			b["prompt_cache_key"], _ = json.Marshal(session)
		}
	}
	if !compact {
		b["safety_identifier"], _ = json.Marshal(s.digest("safety", ns))
	}
	return session, out, nil
}

// deliveryWriter 只记录下游正文是否写入失败，不缓存正文或底层错误。
// 写入可能先于请求上下文收到断开通知，原生和转换路径必须使用同一个交付判断。
type deliveryWriter struct {
	gin.ResponseWriter
	failed bool
}

// written 将短写也归为交付中断，调用方应立即停止当前输出。
func (w *deliveryWriter) written(size, n int, err error) (int, error) {
	if n != size && err == nil {
		err = io.ErrShortWrite
	}
	w.failed = err != nil
	return n, err
}

// Write 在普通 JSON 和 SSE 数据写入时保留第一次失败，不向已断开的客户端追加事件。
func (w *deliveryWriter) Write(data []byte) (int, error) {
	if w.failed {
		return 0, io.ErrClosedPipe
	}
	n, err := w.ResponseWriter.Write(data)
	return w.written(len(data), n, err)
}

// WriteString 覆盖 io.WriteString 直接写入的 SSE 事件名、数据前缀和分帧空行。
func (w *deliveryWriter) WriteString(data string) (int, error) {
	if w.failed {
		return 0, io.ErrClosedPipe
	}
	n, err := w.ResponseWriter.WriteString(data)
	return w.written(len(data), n, err)
}

// gateway 验证、限流和定价全部先于扣费。使用独立的结算上下文，保证客户端断开后仍能持久化待核状态。
func (s *Server) gateway(c *gin.Context) error {
	k, err := s.identify(c)
	if err != nil {
		return err
	}
	if err = s.allow(c, fmt.Sprintf("rpm:%d", k.uid), k.rpm, 60); err != nil {
		return err
	}
	ctx := c.Request.Context()
	if c.Request.Method == "GET" {
		rows, partial, err := s.authorizedModels(ctx, k)
		if err != nil {
			return err
		}
		mode := "standard"
		strategy := "standard"
		if k.market {
			mode = "market"
			strategy = k.policy.strategy()
		}
		c.Header("X-Station-Pricing", mode)
		c.Header("X-Station-Strategy", strategy)
		if partial {
			c.Header("X-Station-Catalog", "partial")
		}
		if messagesClient(c) {
			return messagesCatalog(c, rows)
		}
		c.JSON(200, gin.H{"object": "list", "data": rows})
		return nil
	}
	// 频繁断流可能令上游发生费用却无法核实，五次异常后暂缓继续付费。已结清的请求不计入限制。
	var suspicious bool
	if err = s.db.QueryRow(ctx, "SELECT count(*)>=5 FROM requests WHERE uid=$1 AND state IN ('review','loss') AND created>now()-interval '10 minutes'", k.uid).Scan(&suspicious); err != nil {
		return err
	}
	if suspicious {
		c.Header("Retry-After", "600")
		return fail(429, "近期未能核实的用量较多，请稍后再试")
	}
	id := "req_" + token(18)
	c.Header("X-Request-Id", id)
	release, err := s.acquire(ctx, k, id)
	if err != nil {
		return err
	}
	defer release()
	body, err := decodeBody(c)
	if err != nil {
		return err
	}
	model := str(body["model"])
	if len(k.models) > 0 && !slices.Contains(k.models, model) {
		return fail(403, "密钥未授权此模型")
	}
	var p price
	err = s.db.QueryRow(ctx, "SELECT "+priceCols+" FROM model_prices p JOIN models m ON m.model=p.model JOIN channel_models cm ON cm.model=m.model JOIN channels ch ON ch.id=cm.channel WHERE p.model=$1 AND p.provider IS NULL AND m.active AND ch.active ORDER BY p.id DESC LIMIT 1", model).Scan(p.fields()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return fail(404, "模型未开放")
	}
	if err != nil {
		return err
	}
	k.plan, err = requestPlan(c, body, p.OutputLimit)
	if err != nil {
		return err
	}
	session, maxOut, err := s.prepare(c, k, body, &p)
	if err != nil {
		return err
	}
	path := c.Request.URL.Path
	route := p.decision.route
	target, payload, err := k.plan.encode(body, route, model, path)
	if err != nil {
		return err
	}
	if err = s.reserve(ctx, k, id, model, path, p, maxOut); err != nil {
		return err
	}
	if p.Provider != "" {
		c.Header("X-Station-Provider", p.Provider)
	}
	c.Header("X-Station-Price-Id", strconv.Itoa(p.ID))
	c.Header("X-Station-Strategy", p.decision.strategy)
	c.Header("X-Station-Reason", p.decision.reason)
	start := time.Now()
	result := outcome{status: 502}
	dst := &deliveryWriter{ResponseWriter: c.Writer}
	if route.target(model) != model {
		result.publicModel = model
	}
	defer func() {
		c.Writer = dst.ResponseWriter
		result.elapsed = int(time.Since(start).Milliseconds())
		// 写出失败只改变交付状态，不能撤销已核实的用量、触发重发或把本次输出记为完整响应。
		if dst.failed || ctx.Err() != nil {
			result.status = 499
		}
		settle, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		signal, err := s.finishWithSignal(settle, id, result, 0)
		if err != nil {
			log.Printf("结算待恢复 id=%s", id)
		}
		if signal != nil {
			s.healthSignal(route, false, *signal)
		}
	}()
	// 不对 POST 发起任何业务重试。网络错误无法证明供应商没有执行推理。
	res, err := s.upstream(ctx, target, payload, session, route, "")
	if err != nil {
		return fail(502, "上游响应超时或中断")
	}
	defer res.Body.Close()
	// 直连只记录格式受限的诊断编号，不将响应头中的任意字符串写进账单。
	diagnostic := res.Header.Get("X-Routerapi-Request-Id")
	if route.ID != "" {
		diagnostic = res.Header.Get("X-Request-Id")
	}
	if validName.MatchString(diagnostic) && !strings.Contains(diagnostic, route.Key) && !strings.Contains(diagnostic, "://") {
		result.upstream = diagnostic
	}
	if res.StatusCode != 200 {
		result.status = res.StatusCode
		switch res.StatusCode {
		case 400, 401, 403, 404, 413, 415, 429:
			result.reject = true
		case 409:
			// 只有旧 RouterAPI 契约能确认此类冲突没有计费，独立上游的 409 默认待核。
			result.reject = route.ID == "" && res.Header.Get("X-Should-Retry") != "false"
		}
		if result.reject && res.StatusCode != 401 && res.StatusCode != 403 {
			if v := res.Header.Get("Retry-After"); v != "" && !strings.Contains(v, route.Key) {
				if seconds, err := strconv.ParseUint(v, 10, 32); err == nil {
					c.Header("Retry-After", strconv.FormatUint(seconds, 10))
				} else if date, err := http.ParseTime(v); err == nil {
					c.Header("Retry-After", date.UTC().Format(http.TimeFormat))
				}
			}
			return fail(res.StatusCode, "请求被拒绝，请检查参数、会话或限速")
		}
		return fail(502, "上游暂时不可用")
	}
	// 仅在开始交付上游正文后观察下游写入，网关自己返回的拒绝响应不影响原始结果。
	c.Writer = dst
	// 只有原生 Responses 可以把响应编号写入续聊绑定。所有转换路径只回送当前输出，
	// 计量来自上游真实协议的终态，不能从合成的客户事件反推账单。
	if k.plan.source != wire.Responses || route.Protocol != wire.Responses {
		return relay(c, res, &result, route, k.plan, model, id)
	}
	if k.plan.request.Stream {
		return stream(c, res, &result, route.Key)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, (64<<20)+1))
	// 部分兼容上游会把请求头误放进成功响应的诊断对象。发现当前授权原文时，整条响应
	// 不交付、不采纳其中的用量和续聊编号，保留待核记录，由运营凭本站请求号排查。
	if err != nil || len(b) > 64<<20 || bytes.Contains(b, []byte(route.Key)) || !inspect(b, &result, false) {
		return fail(502, "上游响应无效")
	}
	if result.publicModel != "" {
		b = publicResponse(b, result.publicModel, false)
	}
	c.Data(200, "application/json", b)
	return nil
}
