// Package station 提供商业前台的 HTTP 边界、依赖装配与通用错误处理。
// 所有价格、会话和角色都从服务端读取，浏览器无法自行指定结算身份。
package station

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"transferstation/migrations"
)

// Server 持有可共享的连接池。原有 RouterAPI 授权从环境载入，独立线路的密钥只在服务端解密。
type Server struct {
	db                                      *pgxpool.Pool
	cache                                   *redis.Client
	http                                    *http.Client
	origin, router, host, key, secret, seed string
	local                                   bool
	providerKeys                            map[string]string // 启动时校验的商家编号到专用工作空间密钥映射，运行期只读。
	routes                                  routeConfig       // 直连线路加密和允许源清单，可完全脱离 RouterAPI 部署。
	catalogs                                catalogReads      // 只合并本实例仍在读取的正式目录，不保留完成结果。
}

// Open 区分本地开发与生产。明文转发仅允许回环地址，禁止跟随重定向把内部凭据发给其他服务。
func Open(ctx context.Context) (*Server, error) {
	s := &Server{origin: os.Getenv("PUBLIC_ORIGIN"), router: strings.TrimRight(os.Getenv("ROUTER_URL"), "/"), host: os.Getenv("ROUTER_HOST"), key: os.Getenv("ROUTER_KEY"), secret: os.Getenv("APP_SECRET"), seed: os.Getenv("ADMIN_TOTP_SECRET")}
	addrs := []string{s.origin}
	if s.router != "" {
		addrs = append(addrs, s.router)
	}
	for _, addr := range addrs {
		u, e := url.Parse(addr)
		if e != nil || u.Host == "" || u.RequestURI() != "/" || u.User != nil || u.Fragment != "" || !(u.Scheme == "https" || u.Scheme == "http" && u.Hostname() == "127.0.0.1") {
			return nil, errors.New("入口与上游应为 HTTPS 源或 127.0.0.1 回环地址，不含 /v1")
		}
	}
	s.local = strings.HasPrefix(s.origin, "http://127.0.0.1:") && os.Getenv("LOCAL_MAIL") == "1"
	seed, seedErr := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(s.seed)
	if len(s.secret) < 32 || seedErr != nil || len(seed) < 20 {
		return nil, errors.New("请配置 APP_SECRET 和 ADMIN_TOTP_SECRET")
	}
	if !s.local && (os.Getenv("SMTP_HOST") == "" || !validEmail(os.Getenv("SMTP_FROM")) || !strings.HasPrefix(s.origin, "https://")) {
		return nil, errors.New("须配置 SMTP，开发模式仅支持回环入口")
	}
	keys, err := providerCredentials(os.Getenv("ROUTER_PROVIDER_KEYS"), s.key)
	if err != nil {
		return nil, err
	}
	s.providerKeys = keys
	// 全新部署可先启动空的独立池，再由运营添加第一条线路。未配齐旧源时禁止把旧凭据发给其他地址。
	if s.router == "" && (s.key != "" || s.host != "" || len(keys) != 0) || s.key != "" && !workspaceKey.MatchString(s.key) {
		return nil, errors.New("请检查 RouterAPI 兼容配置")
	}
	if s.key == "" && os.Getenv("UPSTREAM_MASTER_KEY") == "" {
		return nil, errors.New("请配置独立上游或兼容模式的 ROUTER_KEY")
	}
	opts, err := redis.ParseURL(os.Getenv("REDIS_URL"))
	if err != nil {
		return nil, errors.New("REDIS_URL 无效")
	}
	s.cache = redis.NewClient(opts)
	conf, err := pgxpool.ParseConfig(os.Getenv("DATABASE_URL"))
	if err != nil {
		return nil, errors.New("DATABASE_URL 无效")
	}
	conf.MaxConns = 20
	conf.ConnConfig.RuntimeParams["timezone"] = "Asia/Shanghai"
	s.db, err = pgxpool.NewWithConfig(ctx, conf)
	if err != nil {
		return nil, err
	}
	s.http = &http.Client{Timeout: 320 * time.Second, Transport: &http.Transport{DisableCompression: true, MaxIdleConnsPerHost: 16}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if err = migrations.Run(ctx, s.db); err != nil {
		s.Close()
		return nil, err
	}
	if err = s.loadRouteConfig(ctx); err != nil {
		s.Close()
		return nil, err
	}
	// 部署允许源或兼容授权也会改变销售范围，须在全部配置验证成功之后统一核验。
	if err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return s.syncSalesScope(ctx, tx, "", true) }); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// Close 只在请求和后台任务退出后调用，避免截断正在写入的结算。
func (s *Server) Close() { s.db.Close(); s.cache.Close() }

// token 返回具有独立随机性的 URL 安全令牌，n 是随机字节数。
func token(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// digest 通过用途前缀隔离会话、兑换码和客户密钥。更换 APP_SECRET 会使现有摘要全部失效。
func (s *Server) digest(kind, value string) string {
	m := hmac.New(sha256.New, []byte(s.secret))
	fmt.Fprintf(m, "%s\x00%s", kind, value)
	return hex.EncodeToString(m.Sum(nil))
}

type fault struct {
	status  int
	message string
}

func (f fault) Error() string           { return f.message }
func fail(status int, msg string) error { return fault{status, msg} }

type handler func(*gin.Context) error

// respond 统一错误外形，避免把 SQL 参数、上游地址、密钥或请求内容带入日志和错误响应。
func respond(h handler) gin.HandlerFunc {
	return func(c *gin.Context) {
		err := h(c)
		if c.Writer.Written() {
			return
		}
		if err == nil {
			c.JSON(200, gin.H{"ok": true})
			return
		}
		var f fault
		var sql *pgconn.PgError
		switch {
		case errors.Is(err, context.Canceled) && c.Request.Context().Err() != nil:
			// 切页会主动取消目录和账户查询，客户端已离开时无需写入 500 或触发服务故障告警。
			c.Abort()
			return
		case errors.As(err, &f):
		case errors.Is(err, pgx.ErrNoRows):
			f = fault{404, "记录不存在或状态已变更"}
		case errors.As(err, &sql) && strings.HasPrefix(sql.Code, "23"):
			f = fault{409, "记录已存在或违反数据约束"}
		default:
			code := ""
			if sql != nil {
				code = sql.Code
			}
			log.Printf("请求失败 path=%s type=%T code=%s", c.FullPath(), err, code)
			f = fault{500, "服务暂时不可用"}
		}
		if messagesClient(c) {
			// Claude SDK 依赖 Messages 的 error.type 分类。只映射本站可公开的信息，不引用上游正文。
			kind := map[int]string{400: "invalid_request_error", 401: "authentication_error", 403: "permission_error", 404: "not_found_error", 409: "invalid_request_error", 413: "request_too_large", 415: "invalid_request_error", 429: "rate_limit_error", 503: "overloaded_error"}[f.status]
			if kind == "" {
				kind = "api_error"
			}
			c.AbortWithStatusJSON(f.status, gin.H{"type": "error", "error": gin.H{"type": kind, "message": f.message}, "request_id": c.Writer.Header().Get("X-Request-Id")})
			return
		}
		c.AbortWithStatusJSON(f.status, gin.H{"error": gin.H{"message": f.message, "type": "request_error", "code": f.status}})
	}
}

// API 只信任同机代理覆盖后的 X-Real-IP。写操作要求自定义头并核对浏览器来源，拒绝跨站表单。
func (s *Server) API() *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.ContextWithFallback = true
	r.RedirectTrailingSlash = false
	r.RemoteIPHeaders = []string{"X-Real-IP"}
	r.SetTrustedProxies([]string{"127.0.0.1", "::1"})
	r.Use(gin.CustomRecoveryWithWriter(nil, func(c *gin.Context, _ any) { log.Printf("内部异常 path=%s", c.FullPath()); c.AbortWithStatus(500) }))
	r.Use(respond(func(c *gin.Context) error {
		c.Header("Cache-Control", "no-store")
		if c.Request.Method != "GET" && strings.HasPrefix(c.Request.URL.Path, "/api/") {
			if origin := c.GetHeader("Origin"); (origin != "" && origin != s.origin) || c.GetHeader("X-Station") != "1" {
				return fail(403, "请求来源无效")
			}
		}
		var blocked bool
		if err := s.db.QueryRow(c, "SELECT EXISTS(SELECT FROM blocked_ips WHERE ip=$1::text::inet)", c.ClientIP()).Scan(&blocked); err != nil {
			return err
		}
		if blocked {
			return fail(403, "访问受限")
		}
		c.Next()
		return nil
	}))
	r.NoRoute(respond(func(*gin.Context) error { return fail(404, "接口不存在") }))
	r.GET("/api/public", respond(s.public))
	r.POST("/api/auth/:action", respond(s.auth))
	r.GET("/v1/models", respond(s.gateway))
	r.POST("/v1/responses", respond(s.gateway))
	r.POST("/v1/chat/completions", respond(s.gateway))
	r.POST("/v1/messages", respond(s.gateway))
	r.POST("/v1/responses/compact", respond(s.gateway))
	u := r.Group("/api", respond(s.session))
	u.GET("/me", respond(s.me))
	u.GET("/usage", respond(s.usageReport))
	u.GET("/market", respond(s.market))
	u.POST("/market/compare", respond(s.compare))
	u.POST("/subscriptions", respond(s.subscribe))
	u.GET("/price-alerts", respond(s.priceAlerts))
	u.GET("/price-alerts/status", respond(s.priceAlertStatus))
	u.POST("/price-alerts", respond(s.setPriceAlerts))
	u.POST("/price-alerts/read", respond(s.readPriceAlerts))
	u.GET("/data/:table", respond(s.data))
	u.POST("/account/:action", respond(s.account))
	a := u.Group("/admin", respond(func(c *gin.Context) error {
		if !c.GetBool("admin") {
			return fail(403, "仅限管理员")
		}
		c.Next()
		return nil
	}))
	a.GET("/data/:table", respond(s.data))
	a.GET("/market", respond(s.adminMarket))
	s.registerMerchantAccess(u, a)
	s.registerListings(u, a)
	a.GET("/routes", respond(s.adminRoutes))
	a.POST("/routes", respond(s.saveRoute))
	a.POST("/routes/probe", respond(s.probeRoute))
	a.POST("/:action", respond(s.admin))
	return r
}

// read 限制控制台 JSON 大小，拒绝未知字段，防止前后端字段漂移导致错误的资金操作。
func read(c *gin.Context, d any) error {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20))
	dec.DisallowUnknownFields()
	if dec.Decode(d) != nil || dec.Decode(&struct{}{}) != io.EOF {
		return fail(400, "请检查提交的数据")
	}
	return nil
}

// rows 只执行服务端定义的固定查询，客户端不能传入表名、列名或排序表达式。
func (s *Server) rows(ctx context.Context, q string, args ...any) ([]map[string]any, error) {
	rs, err := s.db.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rs, pgx.RowToMap)
}
