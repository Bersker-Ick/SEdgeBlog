package installation

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

// Process owns only a same-version child. It never accepts executable names or
// arguments from HTTP input and never opens the child's active database.
type Process struct {
	Program  []string
	Upstream string
	DBPath   string
	DataDir  string
	BaseEnv  []string

	mu       sync.RWMutex
	cmd      *exec.Cmd
	done     chan struct{}
	mode     string
	probeKey string
	lastExit string
	client   *http.Client
}

func randomSecret() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func constantEqual(a, b string) bool {
	return len(a) > 0 && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func mergeEnvironment(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, item := range base {
		key, _, _ := strings.Cut(item, "=")
		if _, ok := overrides[key]; !ok {
			out = append(out, item)
		}
	}
	for key, value := range overrides {
		out = append(out, key+"="+value)
	}
	return out
}

func (p *Process) environment(env map[string]string) []string {
	overrides := map[string]string{}
	for k, v := range env {
		overrides[k] = v
	}
	overrides["SEDGE_DB"] = p.DBPath
	overrides["SEDGE_DATA_DIR"] = p.DataDir
	overrides["TRUST_PROXY"] = "1"
	return mergeEnvironment(p.BaseEnv, overrides)
}

type boundedOutput struct {
	bytes.Buffer
	limit int
}

func (w *boundedOutput) Write(b []byte) (int, error) {
	n := len(b)
	if left := w.limit - w.Len(); left > 0 {
		if len(b) > left {
			b = b[:left]
		}
		_, _ = w.Buffer.Write(b)
	}
	return n, nil
}

// Command runs a fixed local CLI operation. Passwords travel through stdin,
// never command arguments, process environment, logs or diagnostic responses.
func (p *Process) Command(ctx context.Context, env map[string]string, input string, args ...string) ([]byte, error) {
	if len(p.Program) == 0 {
		return nil, errors.New("missing core program")
	}
	command := exec.CommandContext(ctx, p.Program[0], append(append([]string{}, p.Program[1:]...), args...)...)
	command.Env = p.environment(env)
	command.Stdin = strings.NewReader(input)
	out := &boundedOutput{limit: 65536}
	command.Stdout = out
	command.Stderr = io.Discard
	if err := command.Run(); err != nil {
		return nil, errors.New("local core operation failed")
	}
	return out.Bytes(), nil
}

func (p *Process) Running() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cmd != nil
}

func (p *Process) Mode() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.cmd == nil {
		return "stopped"
	}
	return p.mode
}

func (p *Process) Start(ctx context.Context, env map[string]string, maintenance bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.mu.Lock()
	if p.cmd != nil {
		p.mu.Unlock()
		return errors.New("core already running")
	}
	// serve can create a fresh database for legacy CLI setup. A managed
	// instance must never use that behavior when its existing data is missing
	// or damaged, including the restricted maintenance child.
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	raw, checkErr := p.Command(checkCtx, env, "", "instance", "inspect", "--db="+p.DBPath)
	cancel()
	var existing inspection
	if checkErr != nil || json.Unmarshal(raw, &existing) != nil || !existing.Exists || existing.AdminCount < 1 {
		p.mu.Unlock()
		return errors.New("existing database is unavailable; restore data before starting")
	}
	// A successful response from an unrelated loopback service is never proof of
	// this process starting; a per-child challenge also authenticates health.
	listener, err := net.Listen("tcp", p.Upstream)
	if err != nil {
		p.mu.Unlock()
		return errors.New("core private port is occupied")
	}
	_ = listener.Close()
	commandName := "serve"
	mode := "ready"
	if maintenance {
		commandName = "maintenance-serve"
		mode = "maintenance"
	}
	args := append(append([]string{}, p.Program[1:]...), commandName, "--listen="+p.Upstream)
	command := exec.Command(p.Program[0], args...)
	key := randomSecret()
	command.Env = mergeEnvironment(p.environment(env), map[string]string{"SEDGE_CONSOLE_PROBE_TOKEN": key})
	command.Stdout = io.Discard
	command.Stderr = io.Discard
	if err = command.Start(); err != nil {
		p.mu.Unlock()
		return errors.New("could not start core")
	}
	p.cmd, p.done, p.mode, p.probeKey = command, make(chan struct{}), "starting", key
	done := p.done
	if p.client == nil {
		p.client = &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 4}}
	}
	p.mu.Unlock()
	go func() {
		err := command.Wait()
		p.mu.Lock()
		if p.cmd == command {
			p.cmd = nil
			if err != nil {
				p.lastExit = "业务服务已退出，请检查配置后重新启动。"
			}
		}
		close(done)
		p.mu.Unlock()
	}()
	deadline := time.NewTimer(25 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = p.Stop(context.Background())
			return ctx.Err()
		case <-done:
			return errors.New("core exited before becoming ready")
		case <-deadline.C:
			_ = p.Stop(context.Background())
			return errors.New("core startup health check timed out")
		case <-ticker.C:
			if p.Healthy(ctx) {
				p.mu.Lock()
				if p.cmd == command {
					p.mode = mode
				}
				p.mu.Unlock()
				return nil
			}
		}
	}
}

func (p *Process) Healthy(ctx context.Context) bool {
	p.mu.RLock()
	key, running, client := p.probeKey, p.cmd != nil, p.client
	p.mu.RUnlock()
	if !running || client == nil {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+p.Upstream+"/.sedge-console-probe", nil)
	if err != nil {
		return false
	}
	req.Header.Set("X-Sedge-Control", key)
	response, err := client.Do(req)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	return response.StatusCode == http.StatusOK
}

func (p *Process) Stop(ctx context.Context) error {
	p.mu.RLock()
	command, done := p.cmd, p.done
	p.mu.RUnlock()
	if command == nil {
		return nil
	}
	_ = command.Process.Signal(syscall.SIGTERM)
	grace := time.NewTimer(45 * time.Second)
	defer grace.Stop()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-grace.C:
		_ = command.Process.Kill()
		select {
		case <-done:
			return errors.New("core required a forced stop; queued work will reconcile on restart")
		case <-time.After(5 * time.Second):
			return errors.New("core has not stopped; further changes are blocked")
		}
	}
}

func (p *Process) AdminAvailable() bool {
	root := filepath.Join("apps", "admin", "dist")
	for _, item := range p.BaseEnv {
		if value, ok := strings.CutPrefix(item, "SEDGE_ADMIN_DIR="); ok && value != "" {
			root = value
		}
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(real, "index.html"))
	if err != nil || !strings.HasPrefix(resolved, real+string(filepath.Separator)) {
		return false
	}
	file, err := os.Open(resolved)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	return err == nil && info.Mode().IsRegular()
}

// BackendHandler keeps the narrow repair APIs available without starting
// workers. It is applied only by the explicit maintenance-serve command.
func BackendHandler(next http.Handler, maintenance bool, sec *security.Service) http.Handler {
	key := os.Getenv("SEDGE_CONSOLE_PROBE_TOKEN")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.sedge-console-authority" {
			if r.Method != http.MethodGet || !constantEqual(r.Header.Get("X-Sedge-Control"), key) || sec == nil {
				http.NotFound(w, r)
				return
			}
			p, err := sec.Session(r)
			if err != nil || p == nil || p.Role != "owner" {
				consoleError(w, http.StatusUnauthorized, "AUTH_REQUIRED", "请以所有者登录。")
				return
			}
			consoleJSON(w, 200, map[string]any{"data": map[string]any{"username": p.Username, "accountId": p.AccountID, "csrfToken": p.CSRFToken, "role": p.Role, "installationAuthorized": sec.RequireStepUp(r.Context(), p) == nil}})
			return
		}
		if r.URL.Path == "/.sedge-console-probe" {
			if r.Method != http.MethodGet || !constantEqual(r.Header.Get("X-Sedge-Control"), key) {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]bool{"healthy": true, "maintenance": maintenance})
			return
		}
		if maintenance && !maintenanceAPI(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "CORE_MAINTENANCE", "message": "业务服务尚未恢复，请从维护页面检查配置。"}})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func maintenanceAPI(r *http.Request) bool {
	path := r.URL.Path
	if strings.HasPrefix(path, "/api/auth/") {
		return true
	}
	if path == "/api/admin/session" || path == "/api/admin/security" || path == "/api/admin/settings" {
		return r.Method == http.MethodGet
	}
	if path == "/api/admin/security/step-up" {
		return r.Method == http.MethodPost
	}
	if path == "/api/admin/backups" {
		return r.Method == http.MethodGet || r.Method == http.MethodPost
	}
	return r.Method == http.MethodGet && strings.HasPrefix(path, "/api/admin/backups/") && !strings.Contains(strings.TrimPrefix(path, "/api/admin/backups/"), "/")
}
