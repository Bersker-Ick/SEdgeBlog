package extensions

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/url"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

var received = map[string]string{"message": "若邮箱可以接收邮件，请按邮件中的说明确认或管理订阅。"}

func (s *Service) site(ctx context.Context) (map[string]any, error) {
	r, e := s.DB.One(ctx, "SELECT value FROM settings WHERE id=1")
	if e != nil {
		return nil, e
	}
	return decode(r.String("value")), nil
}
func subscriptionURL(site map[string]any, purpose, token string) (string, error) {
	base := str(site, "apiUrl")
	if base == "" {
		base = str(site, "siteUrl")
	}
	u, e := url.Parse(base)
	if e != nil {
		return "", e
	}
	u.Path = "/api/public/subscriptions/" + purpose
	u.RawQuery = url.Values{"token": []string{token}}.Encode()
	u.Fragment = ""
	return u.String(), nil
}
func (s *Service) token(ctx context.Context, id, purpose string, expiry time.Duration) (string, error) {
	b := make([]byte, 32)
	if _, e := rand.Read(b); e != nil {
		return "", e
	}
	token := base64.RawURLEncoding.EncodeToString(b)
	_, e := s.DB.Exec(ctx, "INSERT INTO subscription_tokens VALUES(?,?,?,?)", digest(token), id, purpose, time.Now().UTC().Add(expiry).Format("2006-01-02T15:04:05.000Z"))
	return token, e
}
func (s *Service) Subscribe(ctx context.Context, raw any) (map[string]string, error) {
	input, e := parse("SubscriptionInputSchema", raw)
	if e != nil {
		return nil, e
	}
	if _, e = s.Require(ctx, "mail", true); e != nil {
		return nil, e
	}
	if str(input, "honeypot") != "" {
		return received, nil
	}
	email := strings.ToLower(strings.TrimSpace(str(input, "email")))
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.Require(ctx, "mail", true); e != nil {
			return e
		}
		operation, e := s.DB.One(ctx, "SELECT request_hash FROM subscription_operations WHERE operation_id=?", str(input, "operationId"))
		if e != nil {
			return e
		}
		if operation != nil {
			return nil
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO subscription_operations VALUES(?,?,?)", str(input, "operationId"), digest(email), database.Now()); e != nil {
			return e
		}
		subscriber, e := s.DB.One(ctx, "SELECT * FROM subscribers WHERE email=?", email)
		if e != nil {
			return e
		}
		site, e := s.site(ctx)
		if e != nil {
			return e
		}
		if subscriber.String("state") == "confirmed" {
			token, e := s.token(ctx, subscriber.String("id"), "unsubscribe", 90*24*time.Hour)
			if e != nil {
				return e
			}
			link, e := subscriptionURL(site, "unsubscribe", token)
			if e != nil {
				return e
			}
			_, e = s.Enqueue(ctx, "mail", "mail.manage", "mail:manage:"+subscriber.String("id")+":"+str(input, "operationId"), map[string]any{"subscriberId": subscriber.String("id"), "tokenHash": digest(token), "subject": "管理 " + str(site, "title") + " 邮件订阅", "text": "如需停止接收新文章通知，请打开以下地址并点击确认退订：\n" + link + "\n\n若希望继续订阅，无需操作。"}, "", Identity{})
			return e
		}
		id := subscriber.String("id")
		if subscriber == nil {
			var e error
			id, e = database.NewID()
			if e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, "INSERT INTO subscribers VALUES(?,?,'pending',?,NULL)", id, email, database.Now()); e != nil {
				return e
			}
		} else {
			if _, e = s.DB.Exec(ctx, "UPDATE subscribers SET state='pending' WHERE id=?", id); e != nil {
				return e
			}
		}
		if s.Analytics != nil {
			if e = s.Analytics.SubscriptionAccepted(ctx, id, str(input, "operationId"), input["attribution"]); e != nil {
				return e
			}
		}
		existing, e := s.DB.One(ctx, "SELECT 1 FROM subscription_tokens WHERE subscriber_id=? AND purpose='confirm' AND expires_at>?", id, database.Now())
		if e != nil {
			return e
		}
		if existing != nil {
			return nil
		}
		token, e := s.token(ctx, id, "confirm", 48*time.Hour)
		if e != nil {
			return e
		}
		link, e := subscriptionURL(site, "confirm", token)
		if e != nil {
			return e
		}
		_, e = s.Enqueue(ctx, "mail", "mail.confirm", "mail:confirm:"+id+":"+str(input, "operationId"), map[string]any{"subscriberId": id, "tokenHash": digest(token), "subject": "确认订阅 " + str(site, "title"), "text": "请打开以下地址，再点击确认订阅：\n" + link + "\n\n若非本人申请，请忽略此邮件。"}, "", Identity{})
		return e
	})
	return received, e
}
func (s *Service) ConsumeToken(ctx context.Context, token, purpose string) (map[string]string, error) {
	if purpose != "confirm" && purpose != "unsubscribe" {
		return nil, apierr.New(400, "SUBSCRIPTION_TOKEN_INVALID", "链接已使用或过期，请重新申请")
	}
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		if purpose == "confirm" {
			if _, e := s.Require(ctx, "mail", false); e != nil {
				return e
			}
		}
		r, e := s.DB.One(ctx, "SELECT * FROM subscription_tokens WHERE token_hash=? AND purpose=? AND expires_at>?", digest(token), purpose, database.Now())
		if e != nil {
			return e
		}
		if r == nil {
			return apierr.New(400, "SUBSCRIPTION_TOKEN_INVALID", "链接已使用或过期，请重新申请")
		}
		if _, e = s.DB.Exec(ctx, "DELETE FROM subscription_tokens WHERE subscriber_id=? AND purpose=?", r.String("subscriber_id"), purpose); e != nil {
			return e
		}
		state := "unsubscribed"
		if purpose == "confirm" {
			state = "confirmed"
		}
		if _, e = s.DB.Exec(ctx, "UPDATE subscribers SET state=?,confirmed_at=CASE WHEN ?='confirmed' THEN ? ELSE confirmed_at END WHERE id=?", state, state, database.Now(), r.String("subscriber_id")); e != nil {
			return e
		}
		if purpose == "confirm" && s.Analytics != nil {
			if e = s.Analytics.SubscriptionConfirmed(ctx, r.String("subscriber_id")); e != nil {
				return e
			}
		}
		if purpose == "unsubscribe" {
			_, e = s.DB.Exec(ctx, "UPDATE extension_jobs SET state='failed',error='收件人已退订' WHERE plugin_id='mail' AND json_extract(payload,'$.subscriberId')=? AND state='queued'", r.String("subscriber_id"))
		}
		return e
	})
	message := "已退订，不会再发送新文章通知。"
	if purpose == "confirm" {
		message = "订阅已确认。"
	}
	return map[string]string{"message": message}, e
}
func (s *Service) ListSubscribers(ctx context.Context) ([]database.Row, error) {
	rows, e := s.DB.Query(ctx, "SELECT id,email,state,created_at createdAt,confirmed_at confirmedAt FROM subscribers ORDER BY created_at DESC LIMIT 1000")
	if e != nil {
		return nil, e
	}
	for _, r := range rows {
		email := r.String("email")
		parts := strings.SplitN(email, "@", 2)
		domain := ""
		if len(parts) == 2 {
			domain = parts[1]
		}
		first := ""
		if len(email) > 0 {
			first = string([]rune(email)[0])
		}
		r["maskedEmail"] = first + "***@" + domain
		delete(r, "email")
	}
	return rows, nil
}
func (s *Service) QueuePublicationMail(ctx context.Context) error {
	plugin, e := s.Plugin(ctx, "mail")
	if e != nil || !plugin.Enabled || !plugin.Configured {
		return e
	}
	rows, e := s.DB.Query(ctx, "SELECT r.id,r.bundle FROM releases r WHERE r.revoked=0 AND EXISTS(SELECT 1 FROM deployments d WHERE d.release_id=r.id AND d.state='succeeded') AND NOT EXISTS(SELECT 1 FROM deployments d WHERE d.release_id=r.id AND d.state!='succeeded') AND NOT EXISTS(SELECT 1 FROM mail_release_receipts m WHERE m.release_id=r.id) ORDER BY r.generation")
	if e != nil {
		return e
	}
	for _, release := range rows {
		e = s.DB.Tx(ctx, func(ctx context.Context) error {
			existing, e := s.DB.One(ctx, "SELECT 1 FROM mail_release_receipts WHERE release_id=?", release.String("id"))
			if e != nil || existing != nil {
				return e
			}
			bundle := decode(release.String("bundle"))
			if bundle["preview"] == true {
				return nil
			}
			posts := []map[string]any{}
			for _, v := range arr(bundle["contents"]) {
				c := obj(v)
				if str(c, "kind") != "post" {
					continue
				}
				r, e := s.DB.One(ctx, "SELECT 1 FROM mail_notified_contents WHERE content_id=?", str(c, "id"))
				if e != nil {
					return e
				}
				if r == nil {
					posts = append(posts, c)
				}
			}
			if e = s.mailBaseline(ctx, release); e != nil {
				return e
			}
			if len(posts) == 0 {
				return nil
			}
			subscribers, e := s.DB.Query(ctx, "SELECT id FROM subscribers WHERE state='confirmed'")
			if e != nil {
				return e
			}
			site := obj(bundle["settings"])
			for _, subscriber := range subscribers {
				token, e := s.token(ctx, subscriber.String("id"), "unsubscribe", 90*24*time.Hour)
				if e != nil {
					return e
				}
				unsubscribe, e := subscriptionURL(site, "unsubscribe", token)
				if e != nil {
					return e
				}
				body := []string{}
				for _, post := range posts {
					body = append(body, str(post, "title")+"\n"+entryURL(str(post, "path"), str(site, "siteUrl")))
				}
				if _, e = s.Enqueue(ctx, "mail", "mail.notify", "mail:notify:"+release.String("id")+":"+subscriber.String("id"), map[string]any{"subscriberId": subscriber.String("id"), "releaseId": release.String("id"), "subject": str(site, "title") + " 有新文章", "text": strings.Join(body, "\n\n") + "\n\n退订：" + unsubscribe}, "", Identity{}); e != nil {
					return e
				}
			}
			return nil
		})
		if e != nil {
			return e
		}
	}
	return nil
}
