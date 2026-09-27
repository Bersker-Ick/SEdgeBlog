package interactions

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

type Service struct {
	Security   *security.Service
	Invalidate func(context.Context, string, string) error
	Refresh    func(context.Context, []string) (any, error)
	QueueReply func(context.Context, string, string) error

	DB      *database.Store
	Content *content.Service
}

func (s *Service) RateLimit(ctx context.Context, key string, limit, seconds int64) error {
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		stamp := time.Now().UnixMilli()
		r, e := s.DB.One(ctx, "SELECT count,expires_at FROM rate_limits WHERE key=?", key)
		if e != nil {
			return e
		}
		if r == nil || r.Int("expires_at") <= stamp {
			_, e = s.DB.Exec(ctx, "INSERT OR REPLACE INTO rate_limits VALUES(?,1,?)", key, stamp+seconds*1000)
			return e
		}
		if r.Int("count") >= limit {
			return apierr.New(429, "RATE_LIMIT", "操作过于频繁，请稍后再试")
		}
		_, e = s.DB.Exec(ctx, "UPDATE rate_limits SET count=count+1 WHERE key=?", key)
		return e
	})
}
func (s *Service) NewVisitor(ctx context.Context) (string, error) {
	token, e := cryptox.RandomToken(32)
	if e != nil {
		return "", e
	}
	_, e = s.DB.Exec(ctx, "INSERT INTO visitors VALUES(?,?)", cryptox.SHA256(token), time.Now().Add(365*24*time.Hour).UTC().Format("2006-01-02T15:04:05.000Z"))
	return token, e
}
func (s *Service) Actor(ctx context.Context, token string) (string, error) {
	if token == "" || len(token) > 100 {
		return "", apierr.New(401, "VISITOR_REQUIRED", "请重新建立访客身份后重试")
	}
	actor := cryptox.SHA256(token)
	r, e := s.DB.One(ctx, "SELECT expires_at FROM visitors WHERE token_hash=?", actor)
	if e != nil {
		return "", e
	}
	if r == nil || r.String("expires_at") < database.Now() {
		return "", apierr.New(401, "VISITOR_REQUIRED", "访客身份已过期，请重新建立后重试")
	}
	return actor, nil
}
func (s *Service) previous(ctx context.Context, actor, op, digest string) (json.RawMessage, error) {
	r, e := s.DB.One(ctx, "SELECT request_hash,result FROM operations WHERE actor=? AND operation_id=?", actor, op)
	if e != nil {
		return nil, e
	}
	if r == nil {
		return nil, nil
	}
	if r.String("request_hash") != digest {
		return nil, apierr.New(409, "OPERATION_CONFLICT", "这次操作的内容已经改变，请恢复原内容重试或开始新操作")
	}
	return json.RawMessage(r.String("result")), nil
}
func (s *Service) remember(ctx context.Context, actor, op, digest string, result any) (json.RawMessage, error) {
	encoded, e := json.Marshal(result)
	if e != nil {
		return nil, e
	}
	_, e = s.DB.Exec(ctx, "INSERT INTO operations VALUES(?,?,?,?,?)", actor, op, digest, string(encoded), database.Now())
	return encoded, e
}
func (s *Service) settings(ctx context.Context) (map[string]any, error) {
	row, e := s.DB.One(ctx, "SELECT value FROM moderation_settings WHERE id=1")
	if e != nil {
		return nil, e
	}
	raw, e := contracts.DecodeJSON([]byte(row.String("value")))
	if e != nil {
		return nil, e
	}
	parsed, e := contracts.ParseObject("ModerationSettingsSchema", raw)
	if e != nil {
		return nil, e
	}
	return contracts.Map(parsed), nil
}
func (s *Service) spamReason(ctx context.Context, input content.Object, subjectID string) (string, error) {
	cfg, e := s.settings(ctx)
	if e != nil {
		return "", e
	}
	if cfg["enabled"] != true {
		return "", nil
	}
	email := strings.ToLower(content.Text(input, "email"))
	if list, ok := cfg["blockedEmails"].([]any); ok {
		for _, v := range list {
			if v == email {
				return "命中屏蔽邮箱", nil
			}
		}
	}
	text := strings.ToLower(content.Text(input, "body") + " " + content.Text(input, "website"))
	if list, ok := cfg["blockedTerms"].([]any); ok {
		for _, v := range list {
			if term, ok := v.(string); ok && strings.Contains(text, strings.ToLower(term)) {
				return "命中屏蔽词", nil
			}
		}
	}
	if int64(strings.Count(text, "https://")+strings.Count(text, "http://")) > content.Number(cfg["maxLinks"]) {
		return "链接数量过多", nil
	}
	window := content.Number(cfg["duplicateWindowSeconds"])
	if window > 0 {
		r, e := s.DB.One(ctx, "SELECT id FROM comments WHERE subject_id=? AND lower(email)=? AND body=? AND created_at>?", subjectID, email, content.Text(input, "body"), time.Now().Add(-time.Duration(window)*time.Second).UTC().Format("2006-01-02T15:04:05.000Z"))
		if e != nil {
			return "", e
		}
		if r != nil {
			return "短时间重复留言", nil
		}
	}
	return "", nil
}
func (s *Service) AddComment(ctx context.Context, subjectID, actor string, raw any) (result json.RawMessage, repeated bool, err error) {
	input, err := contracts.ParseObject("CommentInputSchema", raw)
	if err != nil {
		return nil, false, err
	}
	notify := content.Value(input, "notifyReplies") == true
	legacy := content.Object{{Name: "kind", Value: "comment"}, {Name: "subjectId", Value: subjectID}}
	for _, f := range input {
		if f.Name != "notifyReplies" {
			legacy = append(legacy, f)
		}
	}
	if notify {
		legacy = append(legacy, cryptox.Field{Name: "notifyReplies", Value: true})
	}
	digest, err := cryptox.LegacyJSONHash(legacy)
	if err != nil {
		return nil, false, err
	}
	op := content.Text(input, "operationId")
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		var e error
		result, e = s.previous(ctx, actor, op, digest)
		if e != nil {
			return e
		}
		if result != nil {
			repeated = true
			return nil
		}
		public, e := s.Content.PublicSubject(ctx, subjectID)
		if e != nil {
			return e
		}
		if public["commentEnabled"] != true {
			return apierr.New(403, "COMMENTS_CLOSED", "这里已关闭新评论")
		}
		if content.Text(input, "honeypot") != "" {
			return apierr.New(400, "INVALID_COMMENT", "评论未提交，请检查输入")
		}
		if e = s.RateLimit(ctx, "comment:"+actor, 6, 600); e != nil {
			return e
		}
		parent := content.Value(input, "parentId")
		if text, ok := parent.(string); ok && text != "" {
			p, e := s.DB.One(ctx, "SELECT subject_id,status FROM comments WHERE id=?", text)
			if e != nil {
				return e
			}
			if p == nil || p.String("subject_id") != subjectID || p.String("status") != "approved" {
				return apierr.New(400, "INVALID_PARENT", "回复的评论不可用，请重新选择")
			}
		}
		id, e := database.NewID()
		if e != nil {
			return e
		}
		stamp := database.Now()
		reason, e := s.spamReason(ctx, input, subjectID)
		if e != nil {
			return e
		}
		status := "pending"
		if reason != "" {
			status = "hidden"
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO comments VALUES(?,?,?,?,?,?,?,?,?,?,?)", id, subjectID, parent, actor, content.Text(input, "name"), content.Text(input, "email"), content.Text(input, "website"), content.Text(input, "body"), status, 0, stamp); e != nil {
			return e
		}
		n := 0
		if notify {
			n = 1
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO comment_preferences VALUES(?,?,?)", id, n, reason); e != nil {
			return e
		}
		result, e = s.remember(ctx, actor, op, digest, map[string]any{"operationId": op, "commentId": id, "status": "pending", "createdAt": stamp})
		return e
	})
	return
}
func (s *Service) Like(ctx context.Context, subjectID, actor string, raw any) (result json.RawMessage, err error) {
	input, err := contracts.ParseObject("LikeInputSchema", raw)
	if err != nil {
		return nil, err
	}
	data := append(content.Object{{Name: "kind", Value: "like"}, {Name: "subjectId", Value: subjectID}}, input...)
	digest, err := cryptox.LegacyJSONHash(data)
	if err != nil {
		return nil, err
	}
	op := content.Text(input, "operationId")
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		var e error
		result, e = s.previous(ctx, actor, op, digest)
		if e != nil || result != nil {
			return e
		}
		if _, e = s.Content.PublicSubject(ctx, subjectID); e != nil {
			return e
		}
		if e = s.RateLimit(ctx, "like:"+actor, 120, 600); e != nil {
			return e
		}
		old, e := s.DB.One(ctx, "SELECT liked,sequence FROM reactions WHERE subject_id=? AND actor=?", subjectID, actor)
		if e != nil {
			return e
		}
		liked := content.Value(input, "liked") == true
		sequence := content.Number(content.Value(input, "sequence"))
		if old != nil && sequence == old.Int("sequence") && liked != old.Bool("liked") {
			return apierr.New(409, "SEQUENCE_CONFLICT", "点赞状态已更新，请刷新后重试")
		}
		if old == nil || sequence > old.Int("sequence") {
			n := 0
			if liked {
				n = 1
			}
			if _, e = s.DB.Exec(ctx, "INSERT INTO reactions VALUES(?,?,?,?) ON CONFLICT(subject_id,actor) DO UPDATE SET liked=excluded.liked,sequence=excluded.sequence", subjectID, actor, n, sequence); e != nil {
				return e
			}
		}
		current, e := s.DB.One(ctx, "SELECT liked,sequence FROM reactions WHERE subject_id=? AND actor=?", subjectID, actor)
		if e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "INSERT OR IGNORE INTO snapshot_dirty VALUES(1,?)", time.Now().UnixMilli()); e != nil {
			return e
		}
		snapshot, e := s.Content.Snapshot(ctx, subjectID)
		if e != nil {
			return e
		}
		result, e = s.remember(ctx, actor, op, digest, map[string]any{"likes": snapshot.Likes, "liked": current.Bool("liked"), "sequence": current.Int("sequence")})
		return e
	})
	return
}
