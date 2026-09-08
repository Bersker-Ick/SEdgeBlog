package updater

import (
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"github.com/google/uuid"
	"net/http"
	"os"
	"strings"
	"time"
)

type capability struct {
	OperationID string               `json:"operationId"`
	Actor       updateprotocol.Actor `json:"actor"`
	Epoch       string               `json:"epoch"`
	Kind        string               `json:"kind"`
	ExpiresAt   time.Time            `json:"expiresAt"`
	Consumed    bool                 `json:"consumed"`
}
type Progress struct {
	Engine *Engine
	Epoch  string
}

func (p *Progress) Grant(id string, a updateprotocol.Actor, kind string) (any, error) {
	if _, e := uuid.Parse(id); e != nil {
		return nil, fault("PLAN_STALE")
	}
	token := randomToken()
	c := capability{OperationID: id, Actor: a, Epoch: p.activeEpoch(), Kind: "ticket", ExpiresAt: time.Now().Add(time.Minute)}
	key := "progressTicket"
	if kind == "agent" {
		c.Kind = "agent"
		c.ExpiresAt = time.Now().Add(time.Hour)
		key = "capability"
	}
	err := p.Engine.Store.Put("capabilities/"+digest([]byte(token))+".json", c)
	return map[string]any{key: token, "operationId": id, "expiresAt": c.ExpiresAt, "instanceId": p.instanceID()}, err
}
func (p *Progress) get(token, kind string) (capability, error) {
	var c capability
	if len(token) != 64 {
		return c, fault("AUTH_STALE")
	}
	err := p.Engine.Store.Read("capabilities/"+digest([]byte(token))+".json", &c)
	if err != nil || c.Consumed || c.Kind != kind || c.Epoch != p.activeEpoch() || time.Now().After(c.ExpiresAt) {
		return c, fault("AUTH_STALE")
	}
	return c, nil
}
func (p *Progress) Exchange(token string) (any, error) {
	c, err := p.get(token, "ticket")
	if err != nil {
		return nil, err
	}
	if err = p.Engine.Store.Once("consumed-tickets/"+digest([]byte(token))+".json", []byte("{}")); err != nil {
		return nil, fault("AUTH_STALE")
	}
	c.Consumed = true
	if err = p.Engine.Store.Put("capabilities/"+digest([]byte(token))+".json", c); err != nil {
		return nil, err
	}
	session := randomToken()
	c.Kind = "browser"
	c.Consumed = false
	c.ExpiresAt = time.Now().Add(time.Hour)
	if err = p.Engine.Store.Put("capabilities/"+digest([]byte(session))+".json", c); err != nil {
		return nil, err
	}
	return map[string]any{"capability": session, "operationId": c.OperationID, "expiresAt": c.ExpiresAt}, nil
}
func (p *Progress) Read(token, id, kind string) (any, error) {
	if kind != "agent" {
		kind = "browser"
	}
	c, err := p.get(token, kind)
	if err != nil {
		return nil, err
	}
	if id != "" && id != c.OperationID {
		return nil, fault("AUTH_STALE")
	}
	o, err := p.Engine.Operation(c.OperationID, c.Actor)
	if err != nil {
		var reserved reservation
		if os.IsNotExist(err) && p.Engine.Store.Read("reservations/"+c.OperationID+".json", &reserved) == nil && sameAuthority(reserved.Actor, c.Actor) && time.Now().Before(reserved.ExpiresAt) {
			return map[string]any{"operationId": c.OperationID, "phase": "awaiting_approval", "sequence": 0, "checks": []Check{}, "recoveryActions": []string{}}, nil
		}
		return nil, fault("AUTH_STALE")
	}
	return o, nil
}
func (p *Progress) Revoke(token string) error {
	var c capability
	key := "capabilities/" + digest([]byte(token)) + ".json"
	if err := p.Engine.Store.Read(key, &c); err != nil {
		return err
	}
	c.Consumed = true
	return p.Engine.Store.Put(key, c)
}

// Gateway uses only the separate read-only IPC credential; it never opens host
// state or the control socket. Origin is installer-fixed, not request-derived.
type Gateway struct {
	Caller updateprotocol.Caller
	Origin string
	Secure bool
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'")
	if r.URL.Path == "/maintenance/updates/" && r.Method == "GET" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(progressHTML))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if origin := r.Header.Get("Origin"); origin != "" && origin != g.Origin {
		http.Error(w, "origin rejected", 403)
		return
	}
	cookie, _ := r.Cookie("sedge-update-progress")
	token := ""
	if cookie != nil {
		token = cookie.Value
	}
	action := ""
	payload := map[string]any{"capability": token, "kind": "browser"}
	switch {
	case r.URL.Path == "/api/update-progress/exchange" && r.Method == "POST":
		if r.Header.Get("Origin") != g.Origin {
			http.Error(w, "origin required", 403)
			return
		}
		var v struct {
			Ticket string `json:"ticket"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&v) != nil {
			http.Error(w, "invalid request", 400)
			return
		}
		action = "progress-exchange"
		payload = map[string]any{"ticket": v.Ticket}
	case (r.URL.Path == "/api/update-progress/operation" || r.URL.Path == "/api/update-progress/events") && r.Method == "GET":
		action = "progress-read"
	case r.URL.Path == "/api/update-progress/logout" && r.Method == "POST":
		if r.Header.Get("Origin") != g.Origin {
			http.Error(w, "origin required", 403)
			return
		}
		action = "progress-logout"
	case strings.HasPrefix(r.URL.Path, "/api/update-progress/agent/operations/") && r.Method == "GET":
		if cookie != nil {
			http.Error(w, "invalid credential type", 403)
			return
		}
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") {
			http.Error(w, "unauthorized", 401)
			return
		}
		action = "progress-read"
		payload = map[string]any{"kind": "agent", "capability": strings.TrimPrefix(auth, "Bearer "), "operationId": strings.TrimPrefix(r.URL.Path, "/api/update-progress/agent/operations/")}
	default:
		http.NotFound(w, r)
		return
	}
	raw, err := g.Caller.Call(r.Context(), action, updateprotocol.Actor{}, payload)
	if err != nil {
		http.Error(w, `{"error":{"code":"PROGRESS_UNAVAILABLE","message":"进度凭据已失效，请重新登录或在服务器查看"}}`, 401)
		return
	}
	if action == "progress-exchange" {
		var v struct {
			Capability string `json:"capability"`
		}
		if json.Unmarshal(raw, &v) != nil || v.Capability == "" {
			http.Error(w, "exchange failed", 502)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "sedge-update-progress", Value: v.Capability, Path: "/api/update-progress/", HttpOnly: true, Secure: g.Secure, SameSite: http.SameSiteStrictMode, MaxAge: 3600})
		w.Write([]byte(`{"ok":true}`))
		return
	}
	if action == "progress-logout" {
		http.SetCookie(w, &http.Cookie{Name: "sedge-update-progress", Value: "", Path: "/api/update-progress/", HttpOnly: true, Secure: g.Secure, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	}
	w.Write(raw)
}

const progressHTML = `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>安装进度</title><style>body{font:16px system-ui;max-width:44rem;margin:10vh auto;padding:1.5rem;color:#202a35;background:#fafaf8}h1{font-size:2rem}p{line-height:1.8}a{color:#285b83}button{padding:.6rem 1rem}</style><main><h1>安装进度</h1><p id="status" role="status">正在读取安装记录…</p><p id="detail"></p><a href="/admin/">返回管理后台</a></main><script>const labels={planned:'正在准备',awaiting_approval:'等待开始安装',downloading:'正在下载更新',prepared:'下载完成',draining:'正在等待现有任务完成',checkpointing:'正在准备备份',migrating:'正在安装',validating:'正在检查',switching:'正在切换版本',committed:'正在恢复服务',succeeded:'安装完成',rolling_back:'正在恢复原版本',rolled_back:'已恢复原版本',recovery_required:'需要在服务器恢复',failed:'本次安装未完成',cancelled:'已取消'};async function refresh(){try{const r=await fetch('/api/update-progress/operation',{cache:'no-store'});if(!r.ok)throw Error();const o=await r.json();document.getElementById('status').textContent=labels[o.phase]||'正在处理';document.getElementById('detail').textContent=o.error?.message||'';if(!['succeeded','rolled_back','failed','cancelled','recovery_required'].includes(o.phase))setTimeout(refresh,2000)}catch{document.getElementById('status').textContent='暂时无法读取进度';document.getElementById('detail').textContent='可稍后刷新。若凭据已过期，请重新登录后台；后台不可用时可在服务器查看。';setTimeout(refresh,5000)}}refresh()</script></html>`

func (p *Progress) instanceID() string {
	var g Generation
	if p.Engine.Store.Read("active.json", &g) != nil {
		return ""
	}
	return g.InstanceID
}

type reservation struct {
	PlanID    string               `json:"planId"`
	Digest    string               `json:"digest"`
	Actor     updateprotocol.Actor `json:"actor"`
	ExpiresAt time.Time            `json:"expiresAt"`
}

func (p *Progress) Reserve(operationID, planID, hash string, a updateprotocol.Actor) error {
	if _, err := uuid.Parse(operationID); err != nil {
		return fault("PLAN_STALE")
	}
	p.Engine.mu.Lock()
	defer p.Engine.mu.Unlock()
	key := "reservations/" + operationID + ".json"
	var old reservation
	err := p.Engine.Store.Read(key, &old)
	if err == nil {
		if old.PlanID != planID || old.Digest != hash || !sameAuthority(old.Actor, a) {
			return fault("IDEMPOTENCY_CONFLICT")
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	return p.Engine.Store.Put(key, reservation{planID, hash, a, time.Now().Add(time.Hour)})
}
func (p *Progress) activeEpoch() string {
	var g Generation
	if p.Engine.Store.Read("active.json", &g) != nil {
		return p.Epoch
	}
	return g.Epoch
}
