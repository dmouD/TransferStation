// 独立上游的信任边界由部署环境提供。数据库只保存管理员从允许清单中选择的源、
// 线路元数据及密文。读取时重新验证来源和密文，解密失败不能切回旧工作空间。
package station

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"transferstation/internal/wire"

	"github.com/jackc/pgx/v5"
)

// routeConfig 只在启动时装配。主密钥不与 APP_SECRET 复用。允许清单按顺序提供给运营，
// 同时建立精确匹配表，供读库、探测和实际转发检查。
type routeConfig struct {
	aead    cipher.AEAD
	origins []string
	allowed map[string]bool
}

// upstreamRoute 表示一次选路可使用的授权快照。Provider 为 station 时对应平台标准池。
// ID 为空表示旧环境池，只有旧池可使用部署指定的 Host。Key 仅用于服务端组装授权头。
type upstreamRoute struct {
	Protocol                               wire.Protocol // 决定固定出站路径和服务端认证方式。旧兼容池始终使用 Responses。
	ID, Provider, Origin                   string
	Key                                    string `json:"-"`
	Host                                   string `json:"-"`
	Priority, Weight, Revision, Generation int
	Active, Compact                        bool
	Models                                 []string
	ModelMap                               map[string]string
}

// 独立源只接受 ASCII 域名、IP 和显式端口。凭据按 Bearer 令牌的单行字符集校验。
var (
	routeHostLabel     = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")
	routeBearer        = regexp.MustCompile("^[a-zA-Z0-9._~+/-]+=*$")
	invalidRouteConfig = errors.New("独立线路授权校验失败，请核对 UPSTREAM_MASTER_KEY、UPSTREAM_ALLOWED_ORIGINS 和线路记录")
)

// routeOrigin 把主机名大小写、默认端口及 IPv6 表示归一化后再去重和排除本站。
// 源必须是完整的 scheme://host[:port]。即使空查询、空片段或单独的 / 也不接受。
func routeOrigin(raw string, local bool) string {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 512 || u.User != nil || raw != u.Scheme+"://"+u.Host || strings.HasSuffix(u.Host, ":") {
		return ""
	}
	if strings.IndexFunc(u.Host, func(c rune) bool { return c > 127 }) >= 0 {
		return ""
	}
	if u.Scheme != "https" && !(local && u.Scheme == "http" && u.Hostname() == "127.0.0.1") {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if ip, e := netip.ParseAddr(host); e == nil {
		if ip.Zone() != "" || ip.Is4In6() || ip.Is4() && strings.HasPrefix(u.Host, "[") {
			return ""
		}
		host = ip.String()
		if ip.Is6() {
			host = "[" + host + "]"
		}
	} else {
		if len(host) > 253 || strings.ContainsAny(u.Host, "[]") {
			return ""
		}
		for _, part := range strings.Split(host, ".") {
			if !routeHostLabel.MatchString(part) {
				return ""
			}
		}
	}
	if port := u.Port(); port != "" {
		n, e := strconv.Atoi(port)
		if e != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return ""
		}
		if !(n == 443 && u.Scheme == "https" || n == 80 && u.Scheme == "http") {
			host += ":" + port
		}
	}
	return u.Scheme + "://" + host
}

// parseRouteConfig 不记录原始配置或解析器错误，其中可能包含被误填到地址栏的秘密。
func (s *Server) parseRouteConfig(master, raw string) (routeConfig, error) {
	cfg := routeConfig{origins: []string{}, allowed: map[string]bool{}}
	if master != "" {
		key, err := hex.DecodeString(master)
		if err != nil || len(key) != 32 || strings.EqualFold(master, s.secret) || string(key) == s.secret {
			return routeConfig{}, invalidRouteConfig
		}
		block, err := aes.NewCipher(key)
		clear(key)
		if err != nil {
			return routeConfig{}, invalidRouteConfig
		}
		// 标准库为每次 Seal 生成随机 96 位 nonce，自动前置于密文，Open 读取并验证。
		cfg.aead, err = cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			return routeConfig{}, invalidRouteConfig
		}
	}
	if strings.TrimSpace(raw) != "" {
		var origins []string
		if json.Unmarshal([]byte(raw), &origins) != nil || origins == nil {
			return routeConfig{}, invalidRouteConfig
		}
		// 旧 PUBLIC_ORIGIN 配置允许根路径 /，清单则一律不允许路径。
		site := routeOrigin(strings.TrimSuffix(s.origin, "/"), true)
		if len(origins) > 0 && site == "" {
			return routeConfig{}, invalidRouteConfig
		}
		for _, item := range origins {
			origin := routeOrigin(item, s.local)
			if origin == "" || origin == site || cfg.allowed[origin] {
				return routeConfig{}, invalidRouteConfig
			}
			cfg.allowed[origin] = true
			cfg.origins = append(cfg.origins, origin)
		}
	}
	return cfg, nil
}

// loadRouteConfig 在迁移完成后检验全部线路，包括已停用的凭据。只有完整成功才安装新配置，
// 让缺失密钥、恢复了错误备份或清单不一致的实例在接收流量前退出。
func (s *Server) loadRouteConfig(ctx context.Context) error {
	cfg, err := s.parseRouteConfig(os.Getenv("UPSTREAM_MASTER_KEY"), os.Getenv("UPSTREAM_ALLOWED_ORIGINS"))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err = s.readRoutes(ctx, s.db, cfg); err != nil {
		return invalidRouteConfig
	}
	s.routes = cfg
	return nil
}

// routeAAD 把授权绑定到不可改的线路编号、所属池和源，并隔离不同代的凭据。
// 任一字段不一致，解密都必须失败，不能把其他行的密文移到当前目的地。
func (r upstreamRoute) routeAAD() []byte {
	aad := fmt.Sprintf("station/upstream/v1\x00%s\x00%s\x00%s\x00%d", r.ID, r.Provider, r.Origin, r.Generation)
	// 保留 005 生成的原密文格式。切换协议递增代次，额外绑定非默认协议，避免误用认证方式。
	if r.Protocol != "" && r.Protocol != wire.Responses {
		aad += "\x00" + string(r.Protocol)
	}
	return []byte(aad)
}

// validRouteKey 排除客户密钥和所有旧工作空间的授权。独立线路之间的复用另由唯一摘要阻止。
func (s *Server) validRouteKey(key string) bool {
	if len(key) > 2048 || !routeBearer.MatchString(key) || strings.HasPrefix(key, "sk-ts-") ||
		key == s.key || key == s.secret || key == s.seed {
		return false
	}
	for _, other := range s.providerKeys {
		if other == key {
			return false
		}
	}
	return true
}

// validRouteMetadata 按公开模型 ID 校验授权，映射仅修改实际发往上游的 ID。
// 空列表允许全部公开型号，非空列表不能通过额外的映射扩大权限。
func (r upstreamRoute) validRouteMetadata() bool {
	if !providerID.MatchString(r.ID) || r.ID == "station" || !providerID.MatchString(r.Provider) ||
		r.Priority < 0 || r.Priority > 100 || r.Weight < 1 || r.Weight > 1000 ||
		r.Models == nil || len(r.Models) > 100 || len(r.ModelMap) > 100 {
		return false
	}
	models := map[string]bool{}
	for _, id := range r.Models {
		if !validName.MatchString(id) || models[id] {
			return false
		}
		models[id] = true
	}
	for model, mapped := range r.ModelMap {
		if !validName.MatchString(model) || !validName.MatchString(mapped) || len(models) > 0 && !models[model] {
			return false
		}
	}
	return true
}

// poolCount 分别统计已登记及已启用的线路，停用只释放启用名额。
type poolCount struct{ total, active int }

// routeCapacity 按池统计登记量和启用量。旧授权与数据库同名商家合计一个池，
// 被覆盖的环境密钥不占独立线路名额，避免接管时少算或重复计算。
type routeCapacity map[string]poolCount

// initialRouteCapacity 为平台标准池预留一个位置，再加入环境中已授权的商家。
func (s *Server) initialRouteCapacity() routeCapacity {
	counts := routeCapacity{"station": {}}
	for id := range s.providerKeys {
		counts[id] = poolCount{}
	}
	return counts
}

// add 在读库和提交变更时复用同一套限制，防止启动配置变更绕过商家上限。
func (counts routeCapacity) add(r upstreamRoute) bool {
	n := counts[r.Provider]
	n.total++
	if r.Active {
		n.active++
	}
	counts[r.Provider] = n
	return len(counts) <= 1+16 && n.total <= 32 && n.active <= 8
}

// routeQuery 允许启动校验和调度读取连接池，管理员在同一写事务内复用相同的校验。
type routeQuery interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// readRoutes 只加载独立线路，不把旧池当作默认值补入。平台池编号始终为 station。
// 商家数量按新旧授权的并集计数，停用线路也占用名额并阻止对应旧池恢复。
func (s *Server) readRoutes(ctx context.Context, q routeQuery, cfg routeConfig) ([]upstreamRoute, error) {
	rows, err := q.Query(ctx, "SELECT id,provider,origin,priority,weight,revision,generation,active,compact,models,model_map,key_ciphertext,key_digest,protocol FROM upstream_routes ORDER BY provider,priority,id")
	if err != nil {
		return nil, err
	}
	counts := s.initialRouteCapacity()
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (upstreamRoute, error) {
		var r upstreamRoute
		var sealed []byte
		var digest string
		if err := row.Scan(&r.ID, &r.Provider, &r.Origin, &r.Priority, &r.Weight, &r.Revision, &r.Generation, &r.Active, &r.Compact, &r.Models, &r.ModelMap, &sealed, &digest, &r.Protocol); err != nil {
			return upstreamRoute{}, invalidRouteConfig
		}
		// 旧线路可先停用再从源清单移除。保留停用记录并验证密文，但禁止继续启用或探测。
		if !r.Protocol.Valid() || r.Compact && r.Protocol != wire.Responses || cfg.aead == nil || r.Active && !cfg.allowed[r.Origin] || !counts.add(r) || !r.validRouteMetadata() {
			return upstreamRoute{}, invalidRouteConfig
		}
		key, err := cfg.aead.Open(nil, nil, sealed, r.routeAAD())
		if err != nil {
			return upstreamRoute{}, invalidRouteConfig
		}
		r.Key = string(key)
		clear(key)
		if !s.validRouteKey(r.Key) || digest != s.digest("upstream-key", r.Key) {
			return upstreamRoute{}, invalidRouteConfig
		}
		return r, nil
	})
}

// directRoutes 每次重新读取数据库快照，让多实例在下一次选路时看到已提交的停用和轮换。
func (s *Server) directRoutes(ctx context.Context) ([]upstreamRoute, error) {
	return s.readRoutes(ctx, s.db, s.routes)
}
