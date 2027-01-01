// 本文件处理邮箱所有权、密码及管理员动态码。邮件开发替身只允许回环部署。
package station

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/bcrypt"
)

// errMailUnknown 仅表示提交 DATA 结束符时未取得确定回执，邮件可能已被接收。
// 后台任务不得将其与连接失败、明确拒绝混在一起自动重发。
var errMailUnknown = errors.New("邮件提交结果未知")

// errMailUnavailable 表示尚未指定收件人时，公共连接、身份或发件人配置已经失败。
// 各后台队列应结束本轮，避免逐个消耗其他用户的重试额度或在同一故障上反复等待。
var errMailUnavailable = errors.New("邮件服务暂时不可用")

// send 使用强制 STARTTLS，避免明文传输认证信息。邮件正文只由服务端模板生成。
func (s *Server) send(email, body string) error {
	if s.local {
		return nil
	}
	host, port, user := os.Getenv("SMTP_HOST"), os.Getenv("SMTP_PORT"), os.Getenv("SMTP_USER")
	if port == "" {
		port = "587"
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), 5*time.Second)
	if err != nil {
		return errMailUnavailable
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(12 * time.Second))
	cl, err := smtp.NewClient(conn, host)
	if err != nil {
		return errMailUnavailable
	}
	defer cl.Close()
	if err = cl.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
		return errMailUnavailable
	}
	if user != "" {
		if err = cl.Auth(smtp.PlainAuth("", user, os.Getenv("SMTP_PASSWORD"), host)); err != nil {
			return errMailUnavailable
		}
	}
	from := os.Getenv("SMTP_FROM")
	if err = cl.Mail(from); err != nil {
		return errMailUnavailable
	}
	if err = cl.Rcpt(email); err != nil {
		return err
	}
	w, err := cl.Data()
	if err != nil {
		return err
	}
	return submitMail(w, from, email, body)
}

// submitMail 写完正文再通过 Close 提交结束符并等待最终响应。正文写入失败时直接断开
// 外层连接，不能再 Close 提交残缺内容。只有最终 4xx/5xx 能确定服务器拒绝了这封邮件。
func submitMail(w io.WriteCloser, from, email, body string) error {
	if _, err := fmt.Fprintf(w, "From: %s\r\nTo: %s\r\nSubject: TransferStation\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s\r\n", from, email, body); err != nil {
		return err
	}
	err := w.Close()
	var reply *textproto.Error
	if err != nil && !(errors.As(err, &reply) && reply.Code >= 400 && reply.Code < 600) {
		return errMailUnknown
	}
	return err
}

// validEmail 要求裸地址，禁止将显示名、额外地址或换行带入 SMTP 头。
func validEmail(x string) bool {
	a, e := mail.ParseAddress(x)
	return e == nil && a.Address == x && len(x) <= 254 && !strings.ContainsAny(x, "\r\n")
}

// password 按 bcrypt 的字节上限校验，拒绝截断过长的多字节密码。
func password(p string) (string, error) {
	if len(p) < 10 || len(p) > 72 {
		return "", fail(400, "密码长度应为 10 至 72 字节")
	}
	b, err := bcrypt.GenerateFromPassword([]byte(p), 12)
	return string(b), err
}

// addUser 在注册事务中同时建立空钱包，禁止登录后才延迟创建资金记录。
func addUser(ctx context.Context, tx pgx.Tx, email, pw string, admin bool) error {
	_, err := tx.Exec(ctx, "WITH u AS (INSERT INTO users(email,password,admin) VALUES($1,$2,$3) RETURNING id) INSERT INTO wallets(uid) SELECT id FROM u", email, pw, admin)
	return err
}

// Bootstrap 只能新增管理员，拒绝覆盖已有帐号或通过邮箱将普通用户自动提权。
func (s *Server) Bootstrap(ctx context.Context, email, pw string) error {
	email = strings.ToLower(email)
	if !validEmail(email) {
		return errors.New("ADMIN_EMAIL 无效")
	}
	hash, err := password(pw)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return addUser(ctx, tx, email, hash, true) })
}

// allow 用一次 Lua 调用完成计数和首次设置过期时间。依赖失败时禁止继续发信或验证密码。
func (s *Server) allow(ctx context.Context, k string, n, seconds int) error {
	v, err := s.cache.Eval(ctx, "local n=redis.call('INCR',KEYS[1]); if n==1 then redis.call('EXPIRE',KEYS[1],ARGV[1]) end; return n", []string{"ts:rate:" + k}, seconds).Int()
	if err != nil {
		return fail(503, "限流服务不可用")
	}
	if v > n {
		return fail(429, "操作过于频繁，请稍后再试")
	}
	return nil
}

// controlLimit 只用服务端固定动作和当前登录账号划分一分钟的预算。换型号、申请编号、
// 关键词或登录会话均不能重置额度。共享同一部署密钥和 Redis 的实例共用计数。
func (s *Server) controlLimit(c *gin.Context, action string, limit int) error {
	return s.allow(c.Request.Context(), "control:"+action+":"+s.digest("rate-uid", fmt.Sprint(c.GetInt("uid"))), limit, 60)
}

// auth 验证码与邮箱一起做摘要，使用后在同一事务中删除，避免两个请求同时消费一条凭证。
func (s *Server) auth(c *gin.Context) error {
	var b struct{ Email, Password, Code string }
	if err := read(c, &b); err != nil {
		return err
	}
	b.Email = strings.ToLower(strings.TrimSpace(b.Email))
	if !validEmail(b.Email) {
		return fail(400, "邮箱无效")
	}
	action := c.Param("action")
	if err := s.allow(c, "auth:"+c.ClientIP(), 20, 60); err != nil {
		return err
	}
	emailID := s.digest("email", b.Email)
	if err := s.allow(c, "verify:"+emailID, 12, 600); err != nil {
		return err
	}
	switch action {
	case "code":
		if err := s.allow(c, "mail:"+emailID, 1, 60); err != nil {
			return err
		}
		num, err := rand.Int(rand.Reader, big.NewInt(1000000))
		if err != nil {
			return err
		}
		code := fmt.Sprintf("%06d", num)
		_, err = s.db.Exec(c, "INSERT INTO email_codes VALUES($1,$2,now()+interval '10 minutes') ON CONFLICT(email) DO UPDATE SET digest=excluded.digest,expires=excluded.expires", b.Email, s.digest(emailID, code))
		if err != nil {
			return err
		}
		if s.local {
			c.JSON(200, gin.H{"local_code": code})
			return nil
		}
		if s.send(b.Email, "本次验证码为 "+code+"，10 分钟内有效。请勿转发。") != nil {
			return fail(502, "邮件发送失败")
		}
		return nil
	case "register", "reset":
		pw, err := password(b.Password)
		if err != nil {
			return err
		}
		return pgx.BeginFunc(c, s.db, func(tx pgx.Tx) error {
			tag, err := tx.Exec(c, "DELETE FROM email_codes WHERE email=$1 AND digest=$2 AND expires>now()", b.Email, s.digest(emailID, b.Code))
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return fail(400, "验证码无效或已过期")
			}
			if action == "register" {
				var allowed bool
				err = tx.QueryRow(c, "SELECT registration='open' OR (registration='invite' AND EXISTS(SELECT FROM invitations WHERE email=$1)) FROM settings", b.Email).Scan(&allowed)
				if err != nil {
					return err
				}
				if !allowed {
					return fail(403, "当前未开放此邮箱注册")
				}
				return addUser(c, tx, b.Email, pw, false)
			}
			tag, err = tx.Exec(c, "UPDATE users SET password=$1 WHERE email=$2", pw, b.Email)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return fail(404, "邮箱尚未注册")
			}
			_, err = tx.Exec(c, "DELETE FROM sessions WHERE uid=(SELECT id FROM users WHERE email=$1)", b.Email)
			return err
		})
	case "login":
		var uid int
		var hash string
		var admin bool
		if err := s.db.QueryRow(c, "SELECT id,password,admin FROM users WHERE email=$1 AND NOT banned", b.Email).Scan(&uid, &hash, &admin); err != nil || bcrypt.CompareHashAndPassword([]byte(hash), []byte(b.Password)) != nil {
			return fail(401, "邮箱或密码错误，或帐号不可用")
		}
		if admin {
			if !totp.Validate(b.Code, s.seed) {
				return fail(401, "请输入有效的管理员动态码")
			}
			ok, err := s.cache.SetNX(c, "ts:otp:"+s.digest(emailID, b.Code), 1, 100*time.Second).Result()
			if err != nil || !ok {
				return fail(401, "请等待下一组动态码")
			}
		}
		raw := token(32)
		// 同时校验旧密码摘要，避免密码重置期间生成仍可用的旧会话。
		tag, err := s.db.Exec(c, "INSERT INTO sessions SELECT $1,id,now()+interval '12 hours' FROM users WHERE id=$2 AND password=$3 AND NOT banned", s.digest("session", raw), uid, hash)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fail(401, "请重新登录")
		}
		c.SetSameSite(http.SameSiteStrictMode)
		c.SetCookie("station", raw, 43200, "/api", "", !s.local, true)
		return nil
	}
	return fail(404, "未知操作")
}

// session 每次请求重新检查用户状态，封禁后现有 Cookie 立即失效。
func (s *Server) session(c *gin.Context) error {
	raw, _ := c.Cookie("station")
	var uid int
	var admin bool
	err := s.db.QueryRow(c, "SELECT uid,admin FROM sessions JOIN users ON uid=id WHERE token=$1 AND expires>now() AND NOT banned", s.digest("session", raw)).Scan(&uid, &admin)
	if err != nil {
		return fail(401, "请重新登录")
	}
	c.Set("uid", uid)
	c.Set("admin", admin)
	c.Next()
	return nil
}
