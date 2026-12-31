// 商家市场只维护商业身份、报价与订阅。每个商家对应部署时批准的 RouterAPI 密钥，
// 任何控制台请求都不能指定地址、工作空间密钥、线路或上游账号。
package station

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

var providerID = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
var workspaceKey = regexp.MustCompile(`^rp-[a-zA-Z0-9._~-]{1,256}$`)

// providerCredentials 按顺序解析对象，拒绝重复标识、共用凭据和尾随值，避免默认覆盖
// 造成商家串用。错误不包含解码内容，空配置保留所有标准密钥的原有行为。
func providerCredentials(raw, standard string) (map[string]string, error) {
	keys := map[string]string{}
	if strings.TrimSpace(raw) == "" {
		return keys, nil
	}
	invalid := errors.New("ROUTER_PROVIDER_KEYS 应为最多 16 个商家编号到独立 RouterAPI 工作空间密钥的 JSON 对象")
	dec := json.NewDecoder(strings.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, invalid
	}
	seen := map[string]bool{standard: true}
	for dec.More() {
		tok, err := dec.Token()
		id, ok := tok.(string)
		var key string
		if err != nil || !ok || !providerID.MatchString(id) || id == "station" || len(keys) >= 16 || keys[id] != "" || dec.Decode(&key) != nil || !workspaceKey.MatchString(key) || seen[key] {
			return nil, invalid
		}
		seen[key] = true
		keys[id] = key
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') || dec.Decode(&struct{}{}) != io.EOF {
		return nil, invalid
	}
	return keys, nil
}

// providerIDs 只把非敏感编号传入查询。排序保证控制台和并列报价的显示顺序稳定。
func (s *Server) providerIDs() []string {
	ids := make([]string, 0, len(s.providerKeys))
	for id := range s.providerKeys {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// market 仅返回零售价和当前客户的订阅状态。暂停或取消配置的商家只对原订阅者可见，
// 保证对方能随时撤销授权。目录只表示运营已上架，实时可用性由网关查询 RouterAPI。
func (s *Server) market(c *gin.Context) error {
	ids := s.providerIDs()
	providers, err := s.rows(c, `SELECT v.id,v.name,v.description,v.active AND v.id=ANY($2) AS active,
 sub.uid IS NOT NULL AS subscribed,sub.created AS subscribed_at FROM providers v
 LEFT JOIN provider_subscriptions sub ON sub.provider=v.id AND sub.uid=$1
 WHERE (v.active AND v.id=ANY($2)) OR sub.uid IS NOT NULL ORDER BY v.id`, c.GetInt("uid"), ids)
	if err != nil {
		return err
	}
	offers, err := s.rows(c, `SELECT id,provider,model,input,cached,output,context_limit,output_limit,compact,created
 FROM sellable_offers WHERE provider=ANY($1) ORDER BY model,provider`, ids)
	if err != nil {
		return err
	}
	c.JSON(200, gin.H{"providers": providers, "offers": offers})
	return nil
}

// subscribe 使用显式目标状态而非取反，重复提交不改变首次订阅时间。uid 只取登录会话。
// 订阅不扣款，不改任何密钥。退订与预扣在同一订阅行上串行化，已提交的预扣仍然按原价结算。
func (s *Server) subscribe(c *gin.Context) error {
	var b struct {
		Provider   string
		Subscribed *bool
	}
	if err := read(c, &b); err != nil {
		return err
	}
	if !providerID.MatchString(b.Provider) || b.Subscribed == nil {
		return fail(400, "请指定商家和订阅状态")
	}
	uid := c.GetInt("uid")
	if !*b.Subscribed {
		_, err := s.db.Exec(c, "DELETE FROM provider_subscriptions WHERE uid=$1 AND provider=$2", uid, b.Provider)
		return err
	}
	if s.providerKeys[b.Provider] == "" {
		return fail(409, "商家暂不可订阅")
	}
	return pgx.BeginFunc(c, s.db, func(tx pgx.Tx) error {
		var id string
		err := tx.QueryRow(c, "SELECT id FROM providers WHERE id=$1 AND active FOR SHARE", b.Provider).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return fail(409, "商家暂不可订阅")
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(c, "INSERT INTO provider_subscriptions(uid,provider) VALUES($1,$2) ON CONFLICT DO NOTHING", uid, id)
		return err
	})
}

// adminMarket 允许管理员核对已配置的商家编号、订阅数和失效的最新版本，永不返回环境凭据。
func (s *Server) adminMarket(c *gin.Context) error {
	ids := s.providerIDs()
	providers, err := s.rows(c, `SELECT v.*,v.id=ANY($1) AS configured,
 (SELECT count(*) FROM provider_subscriptions WHERE provider=v.id) AS subscribers
 FROM providers v ORDER BY v.id`, ids)
	if err != nil {
		return err
	}
	offers, err := s.rows(c, `SELECT p.*, s.id IS NOT NULL AND p.provider=ANY($1) AS available
 FROM current_prices p LEFT JOIN sellable_offers s ON s.id=p.id
 WHERE p.provider IS NOT NULL ORDER BY p.provider,p.model`, ids)
	if err != nil {
		return err
	}
	models, err := s.rows(c, `SELECT p.model,p.context_limit,p.output_limit,p.compact,m.active
 FROM current_prices p JOIN models m USING(model) WHERE p.provider IS NULL ORDER BY p.model`)
	if err != nil {
		return err
	}
	c.JSON(200, gin.H{"configured": ids, "providers": providers, "offers": offers, "models": models})
	return nil
}

// saveProvider 不提供删除或重命名编号功能，历史请求与订阅始终指向同一商业主体。
// 未配置的老商家可以紧急停用，新商家只允许使用部署清单中的编号。
func (s *Server) saveProvider(ctx context.Context, tx pgx.Tx, b adminInput) error {
	name := strings.TrimSpace(b.Name)
	description := strings.TrimSpace(b.Description)
	if !providerID.MatchString(b.Provider) || b.Provider == "station" || name == "" || utf8.RuneCountInString(name) > 48 || utf8.RuneCountInString(description) > 300 {
		return fail(400, "请检查商家编号、名称与简介")
	}
	if s.providerKeys[b.Provider] == "" {
		if b.Active {
			return fail(409, "商家尚未配置专用工作空间密钥")
		}
		tag, err := tx.Exec(ctx, "UPDATE providers SET active=false,name=$2,description=$3 WHERE id=$1", b.Provider, name, description)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fail(409, "请先配置商家编号")
		}
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO providers(id,name,description,active) VALUES($1,$2,$3,$4)
 ON CONFLICT(id) DO UPDATE SET name=excluded.name,description=excluded.description,active=excluded.active`, b.Provider, name, description, b.Active)
	return err
}

// offerLimits 先锁定型号，与标准调价、同型号商家调价和预扣串行核对上限。
// 只有标准型号已发布后才可填报商家价。客户端即使传入更小的上限也无法影响比价。
func (s *Server) offerLimits(ctx context.Context, tx pgx.Tx, b *adminInput) error {
	if !providerID.MatchString(b.Provider) || s.providerKeys[b.Provider] == "" && b.Active {
		return fail(409, "商家尚未配置")
	}
	var ok bool
	err := tx.QueryRow(ctx, "SELECT true FROM models WHERE model=$1 AND EXISTS(SELECT FROM providers WHERE id=$2) FOR UPDATE", b.Model, b.Provider).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return fail(409, "请先登记商家并发布标准型号")
	}
	if err != nil {
		return err
	}
	var compact bool
	err = tx.QueryRow(ctx, "SELECT context_limit,output_limit,compact FROM current_prices WHERE provider IS NULL AND model=$1", b.Model).Scan(&b.ContextLimit, &b.OutputLimit, &compact)
	if err != nil {
		return err
	}
	if b.Compact && !compact && b.Active {
		return fail(400, "该型号未开放 Compact")
	}
	return nil
}
