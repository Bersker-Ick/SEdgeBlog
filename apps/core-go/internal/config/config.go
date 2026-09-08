package config

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/httpapi"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/notifications"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/operations"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updater"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/version"
)

type Config struct {
	Database, Listen string
	ProviderTargets  []providers.Target
	Resources        resources.Config
	HTTP             httpapi.Options
}

func fallback(key, value string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return value
}
func Load() (Config, error) {
	return load(false)
}

// LoadMaintenance uses a complete bounded preset so broken host resource
// configuration cannot disable authentication and local backup recovery.
func LoadMaintenance() (Config, error) {
	return load(true)
}

func load(maintenance bool) (Config, error) {
	var c Config
	c.Database = fallback("SEDGE_DB", ".local/data/blog.sqlite")
	host := fallback("HOST", "127.0.0.1")
	port := fallback("PORT", "3000")
	n, e := strconv.Atoi(port)
	if e != nil || n < 1 || n > 65535 {
		return c, errors.New("invalid HTTP port")
	}
	c.Listen = net.JoinHostPort(host, port)
	var resourceBytes []byte
	if path := os.Getenv("SEDGE_RESOURCES_FILE"); path != "" && !maintenance {
		resourceBytes, e = os.ReadFile(path)
		if e != nil {
			return c, errors.New("resource configuration unavailable")
		}
	}
	env := resources.EnvironmentOverrides(os.Getenv)
	if maintenance {
		c.Resources, e = resources.Preset("compact")
	} else {
		c.Resources, e = resources.Resolve(resourceBytes, env, false)
	}
	if e != nil {
		return c, e
	}
	c.HTTP.MaxRequests = c.Resources.Core.MaxRequests
	c.HTTP.RequestTimeout = time.Duration(c.Resources.Core.RequestTimeout)
	c.HTTP.ReadHeaderTimeout = time.Duration(c.Resources.Core.ReadHeaderTimeout)
	allowed := fallback("ALLOWED_ORIGINS", "http://localhost:5173,http://localhost:3000,http://localhost:4321,http://127.0.0.1:5173,http://127.0.0.1:3000,http://127.0.0.1:4321")
	c.HTTP.AllowedOrigins = strings.Split(allowed, ",")
	c.HTTP.PreviewOrigin = os.Getenv("SEDGE_THEME_PREVIEW_ORIGIN")
	snapshotInterval, e := strconv.ParseInt(fallback("SNAPSHOT_INTERVAL_SECONDS", "900"), 10, 64)
	if e != nil || snapshotInterval < 0 || snapshotInterval > 9223372036854775 {
		return c, errors.New("invalid snapshot refresh interval")
	}
	c.HTTP.SnapshotIntervalSeconds = &snapshotInterval
	production := os.Getenv("NODE_ENV") == "production"
	authOrigins := os.Getenv("SEDGE_AUTH_ORIGINS")
	if authOrigins == "" {
		authOrigins = os.Getenv("ALLOWED_ORIGINS")
	}
	if authOrigins == "" && !production {
		authOrigins = "http://localhost:3000,http://localhost:5173,http://127.0.0.1:3000,http://127.0.0.1:5173"
	}
	rpID := os.Getenv("SEDGE_AUTH_RP_ID")
	if rpID == "" && !production {
		rpID = "localhost"
	}
	origins := []string{}
	for _, o := range strings.Split(authOrigins, ",") {
		if o != "" {
			origins = append(origins, o)
		}
	}
	c.HTTP.ClientIP = func(r *http.Request) string {
		if os.Getenv("TRUST_PROXY") != "1" {
			host, _, err := net.SplitHostPort(r.RemoteAddr)
			if err != nil {
				return r.RemoteAddr
			}
			return host
		}
		raw := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-For"), ",")[0])
		if net.ParseIP(raw) == nil {
			return "unknown"
		}
		return raw
	}
	c.HTTP.Security = security.Options{Origins: origins, RPID: rpID, SecureCookies: production, PasswordConcurrency: 1, Keyring: LoadKeyring, ClientIP: c.HTTP.ClientIP, SMTPConfigured: os.Getenv("SEDGE_SMTP_HOST") != "" && os.Getenv("SEDGE_SMTP_FROM") != ""}

	if clientsPath := os.Getenv("SEDGE_AGENT_OAUTH_CLIENTS_FILE"); clientsPath != "" && !maintenance {
		f, err := os.Open(clientsPath)
		if err != nil {
			return c, errors.New("AI OAuth client configuration unavailable")
		}
		data, err := io.ReadAll(io.LimitReader(f, 65537))
		_ = f.Close()
		if err != nil || len(data) > 65536 {
			return c, errors.New("invalid AI OAuth client configuration")
		}
		decoder := json.NewDecoder(strings.NewReader(string(data)))
		decoder.DisallowUnknownFields()
		if err = decoder.Decode(&c.HTTP.Security.AgentOAuthClients); err != nil {
			return c, errors.New("invalid AI OAuth client configuration")
		}
		var trailing any
		if decoder.Decode(&trailing) != io.EOF || len(c.HTTP.Security.AgentOAuthClients) == 0 {
			return c, errors.New("invalid AI OAuth client configuration")
		}
		c.HTTP.Security.AgentIssuer = os.Getenv("SEDGE_AGENT_OAUTH_ISSUER")
		c.HTTP.Security.AgentResource = os.Getenv("SEDGE_AGENT_OAUTH_RESOURCE")
	}
	c.HTTP.Mail = notifications.Options{Host: os.Getenv("SEDGE_SMTP_HOST"), From: os.Getenv("SEDGE_SMTP_FROM"), Username: os.Getenv("SEDGE_SMTP_USER"), Password: os.Getenv("SEDGE_SMTP_PASSWORD"), Secure: os.Getenv("SEDGE_SMTP_SECURE") == "1" || os.Getenv("SEDGE_SMTP_SECURE") == "true"}
	if c.HTTP.Mail.Host != "" {
		port, err := strconv.Atoi(fallback("SEDGE_SMTP_PORT", "587"))
		if err != nil || port < 1 || port > 65535 {
			return c, errors.New("invalid SMTP port")
		}
		c.HTTP.Mail.Port = port
	}
	c.HTTP.Extensions.AIAPIKey = os.Getenv("SEDGE_AI_API_KEY")
	c.ProviderTargets, e = LoadTargets(context.Background())
	if e != nil {
		return c, e
	}
	for _, target := range c.ProviderTargets {
		c.HTTP.Targets = append(c.HTTP.Targets, target.ID)
	}
	c.HTTP.LoadTargets = LoadTargets
	if c.HTTP.Targets == nil {
		c.HTTP.Targets = []string{}
	}
	if c.ProviderTargets == nil {
		c.ProviderTargets = []providers.Target{}
	}
	c.HTTP.ProviderTargets = append([]providers.Target{}, c.ProviderTargets...)
	if e = c.SetPaths(c.Database, ""); e != nil {
		return c, e
	}
	c.HTTP.Updates = httpapi.UpdateOptions{InstanceID: os.Getenv("SEDGE_UPDATE_INSTANCE_ID"), Epoch: os.Getenv("SEDGE_UPDATE_INSTALLATION_EPOCH"), Generation: os.Getenv("SEDGE_UPDATE_GENERATION"), Version: version.Version, Platform: os.Getenv("SEDGE_UPDATE_PLATFORM"), GateFile: os.Getenv("SEDGE_UPDATE_GATE_FILE"), SecretFile: os.Getenv("SEDGE_UPDATE_SECRET_FILE"), ResourceRevision: c.Resources.Revision(), ConfigRevision: c.Resources.Revision()}
	if socket := os.Getenv("SEDGE_UPDATE_SOCKET"); socket != "" {
		if c.HTTP.Updates.InstanceID == "" || c.HTTP.Updates.Epoch == "" || c.HTTP.Updates.SecretFile == "" || c.HTTP.Updates.GateFile == "" {
			return c, errors.New("incomplete managed update configuration")
		}
		paths := map[string]string{}
		for _, key := range []string{"SEDGE_RESOURCES_FILE", "SEDGE_EXECUTORS_FILE", "SEDGE_TARGETS_FILE"} {
			paths[key] = os.Getenv(key)
		}
		effectiveResourceRevision := c.Resources.Revision()
		c.HTTP.Updates.ReadConfigRevision = func() (string, error) { return updateConfigurationRevision(paths, effectiveResourceRevision) }
		if _, e = c.HTTP.Updates.ReadConfigRevision(); e != nil {
			return c, e
		}
		c.HTTP.Updates.Caller = updater.NewClient(socket, c.HTTP.Updates.SecretFile, c.HTTP.Updates.InstanceID, c.HTTP.Updates.Epoch)
	}
	return c, nil
}

// SetPaths also applies a CLI database override before services are constructed.
func (c *Config) SetPaths(databasePath, dataOverride string) error {
	var e error
	c.Database, e = filepath.Abs(databasePath)
	if e != nil {
		return e
	}
	data := dataOverride
	if data == "" {
		data = fallback("SEDGE_DATA_DIR", filepath.Dir(c.Database))
	}
	data, e = filepath.Abs(data)
	if e != nil {
		return e
	}
	codeRoot, e := filepath.Abs(fallback("SEDGE_CODE_ROOT", "."))
	if e != nil {
		return e
	}
	c.HTTP.DataDir = data
	c.HTTP.ThemeRoot = fallback("SEDGE_THEME_ROOT", filepath.Join(data, "themes"))
	c.HTTP.BuiltinThemeRoot = fallback("SEDGE_BUILTIN_THEME_ROOT", filepath.Join(codeRoot, "themes"))
	c.HTTP.ThemeRuntimeDigest = os.Getenv("SEDGE_THEME_RUNTIME_DIGEST")
	c.HTTP.AdminDir = fallback("SEDGE_ADMIN_DIR", filepath.Join(codeRoot, "apps", "admin", "dist"))
	c.HTTP.Storage.AdminOrigin = fallback("SEDGE_ADMIN_ORIGIN", "http://localhost:3000")
	c.HTTP.Storage.SecretsFile = fallback("SEDGE_STORAGE_SECRETS_FILE", filepath.Join(filepath.Dir(c.Database), "..", "keys", "storage-secrets.json"))
	c.HTTP.Storage.AssetRoot = fallback("SEDGE_ASSET_ROOT", filepath.Join(data, "assets"))
	c.HTTP.Storage.PrivateCIDRs = os.Getenv("SEDGE_STORAGE_PRIVATE_CIDRS")
	c.HTTP.Storage.Keyring = LoadKeyring
	c.HTTP.Assets.Root = c.HTTP.Storage.AssetRoot
	c.HTTP.Assets.ImageProcessorVersion = os.Getenv("SEDGE_IMAGE_PROCESSOR_VERSION")
	c.HTTP.Assets.AVIF = os.Getenv("SEDGE_ASSET_AVIF") == "1" || os.Getenv("SEDGE_ASSET_AVIF") == "true"
	c.HTTP.Operations = operations.Options{DataDir: data, CodeRoot: codeRoot, RuntimeStore: fallback("SEDGE_THEME_RUNTIME_STORE", filepath.Join(filepath.Dir(data), "theme-runtimes")), Remote: func(context.Context) (operations.BackupRemote, error) {
		return operations.NewBackupRemote(operations.RemoteOptions{AccessKeyID: os.Getenv("SEDGE_BACKUP_OSS_ACCESS_KEY_ID"), AccessKeySecret: os.Getenv("SEDGE_BACKUP_OSS_ACCESS_KEY_SECRET"), Bucket: os.Getenv("SEDGE_BACKUP_OSS_BUCKET"), Endpoint: os.Getenv("SEDGE_BACKUP_OSS_ENDPOINT"), Region: fallback("SEDGE_BACKUP_OSS_REGION", "cn-shanghai"), Prefix: os.Getenv("SEDGE_BACKUP_OSS_PREFIX"), MediaBucket: os.Getenv("OSS_BUCKET")})
	}}
	return nil
}

func LoadTargets(ctx context.Context) ([]providers.Target, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	path := os.Getenv("SEDGE_TARGETS_FILE")
	if path == "" {
		return []providers.Target{}, nil
	}
	file, e := os.Open(path)
	if e != nil {
		return nil, errors.New("deployment targets unavailable")
	}
	defer file.Close()
	raw, e := io.ReadAll(io.LimitReader(file, 1024*1024+1))
	if e != nil || len(raw) > 1024*1024 {
		return nil, errors.New("deployment targets unavailable")
	}
	var targets []providers.Target
	if json.Unmarshal(raw, &targets) != nil || targets == nil {
		return nil, errors.New("invalid deployment targets")
	}
	seen := map[string]bool{}
	for _, t := range targets {
		if t.ID == "" || seen[t.ID] {
			return nil, errors.New("duplicate or missing deployment target identity")
		}
		if t.Validate() != nil {
			return nil, errors.New("invalid deployment target configuration")
		}
		seen[t.ID] = true
	}
	return targets, nil
}
func LoadKeyring(ctx context.Context) (security.Keyring, error) {
	unavailable := func() (security.Keyring, error) {
		return security.Keyring{}, &security.APIError{Status: 503, Code: "SECURITY_KEY_UNAVAILABLE", Message: "动态口令密钥暂不可用，请使用通行密钥或联系站点所有者恢复"}
	}
	if ctx.Err() != nil {
		return security.Keyring{}, ctx.Err()
	}
	path := os.Getenv("SEDGE_SECURITY_KEYRING_FILE")
	if path == "" {
		return unavailable()
	}
	f, e := os.Open(path)
	if e != nil {
		return unavailable()
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, 65537))
	if e != nil || len(b) > 65536 {
		return unavailable()
	}
	var raw struct {
		Active string            `json:"active"`
		Keys   map[string]string `json:"keys"`
	}
	if json.Unmarshal(b, &raw) != nil || raw.Active == "" || len(raw.Keys) == 0 {
		return unavailable()
	}
	ring := security.Keyring{Active: raw.Active, Keys: map[string][]byte{}}
	for id, value := range raw.Keys {
		key, e := base64.StdEncoding.DecodeString(value)
		if e != nil || id == "" || len(key) != 32 {
			return unavailable()
		}
		ring.Keys[id] = key
	}
	if len(ring.Keys[ring.Active]) != 32 {
		return unavailable()
	}
	return ring, nil
}

func updateConfigurationRevision(paths map[string]string, effectiveResources string) (string, error) {
	hashes := map[string]string{"effectiveResources": effectiveResources}
	for key, path := range paths {
		if path == "" {
			hashes[key] = "absent"
			continue
		}
		f, e := os.Open(path)
		if e != nil {
			return "", errors.New("managed configuration unavailable")
		}
		raw, e := io.ReadAll(io.LimitReader(f, (8<<20)+1))
		f.Close()
		if e != nil || len(raw) > 8<<20 {
			return "", errors.New("managed configuration invalid")
		}
		h := sha256.Sum256(raw)
		hashes[key] = hex.EncodeToString(h[:])
	}
	raw, e := json.Marshal(hashes)
	if e != nil {
		return "", e
	}
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:]), nil
}
