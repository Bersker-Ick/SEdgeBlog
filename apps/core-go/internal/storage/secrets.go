package storage

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

type sealedEntry struct {
	Encrypted string `json:"encrypted"`
	KeyID     string `json:"keyId"`
}

func unavailable() error {
	return fail(503, "STORAGE_SECRET_UNAVAILABLE", "存储凭据不可用，请管理员重新绑定")
}
func canonical(path string) string {
	a, _ := filepath.Abs(path)
	if p, e := filepath.EvalSymlinks(a); e == nil {
		return p
	}
	parent := filepath.Dir(a)
	if parent == a {
		return a
	}
	return filepath.Join(canonical(parent), filepath.Base(a))
}
func contains(parent, child string) bool {
	p, e := filepath.Rel(parent, child)
	return e == nil && p != ".." && !strings.HasPrefix(p, ".."+string(filepath.Separator)) && !filepath.IsAbs(p)
}
func (s *Service) SecretsPath() (string, error) {
	data := canonical(filepath.Dir(s.DB.Path))
	file := s.options.SecretsFile
	if file == "" {
		file = filepath.Join(data, "..", "keys", "storage-secrets.json")
	}
	file, _ = filepath.Abs(file)
	if contains(data, canonical(file)) || (s.options.AssetRoot != "" && contains(canonical(s.options.AssetRoot), canonical(file))) {
		return "", fail(503, "STORAGE_SECRET_PATH", "存储凭据文件必须位于数据和素材目录之外")
	}
	if f, e := os.Lstat(file); e == nil {
		if !f.Mode().IsRegular() || f.Mode()&os.ModeSymlink != 0 {
			return "", unavailable()
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return "", unavailable()
	}
	return file, nil
}
func readStore(file string) (map[string]sealedEntry, error) {
	b, e := os.ReadFile(file)
	if errors.Is(e, os.ErrNotExist) {
		return map[string]sealedEntry{}, nil
	}
	if e != nil {
		return nil, unavailable()
	}
	var v map[string]sealedEntry
	if json.Unmarshal(b, &v) != nil || v == nil {
		return nil, unavailable()
	}
	return v, nil
}
func (s *Service) SaveCredentials(ctx context.Context, c Credentials) (string, error) {
	raw := map[string]any{"accessKeyId": c.AccessKeyID, "secretAccessKey": c.SecretAccessKey}
	if c.SessionToken != "" || c.sessionTokenSet {
		raw["sessionToken"] = c.SessionToken
	}
	o, e := parse("StorageCredentialsSchema", raw, &c)
	if e != nil {
		return "", e
	}
	plain, e := cryptox.EncodeLegacyJSON(o)
	if e != nil {
		return "", e
	}
	if s.options.Keyring == nil {
		return "", unavailable()
	}
	ring, e := s.options.Keyring(ctx)
	if e != nil {
		return "", unavailable()
	}
	secretID, e := database.NewID()
	if e != nil {
		return "", unavailable()
	}
	ref := "file:" + secretID
	encrypted, e := cryptox.SealSecret(ring.Keys[ring.Active], ref, "storage", ring.Active, string(plain))
	if e != nil {
		return "", unavailable()
	}
	file, e := s.SecretsPath()
	if e != nil {
		return "", e
	}
	if os.MkdirAll(filepath.Dir(file), 0700) != nil {
		return "", unavailable()
	}
	lock, e := os.OpenFile(file+".lock", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return "", fail(409, "STORAGE_SECRET_BUSY", "存储凭据正在更新，请稍后重试")
	}
	defer func() { lock.Close(); os.Remove(file + ".lock") }()
	values, e := readStore(file)
	if e != nil {
		return "", e
	}
	values[ref] = sealedEntry{encrypted, ring.Active}
	b, e := json.Marshal(values)
	if e != nil {
		return "", e
	}
	temp, e := database.NewID()
	if e != nil {
		return "", unavailable()
	}
	tmp := file + "." + temp + ".tmp"
	defer os.Remove(tmp)
	f, e := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return "", unavailable()
	}
	_, e = f.Write(b)
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e == nil {
		e = os.Rename(tmp, file)
	}
	if e != nil {
		return "", unavailable()
	}
	dir, e := os.Open(filepath.Dir(file))
	if e != nil {
		return "", unavailable()
	}
	e = dir.Sync()
	dir.Close()
	if e != nil {
		return "", unavailable()
	}
	return ref, nil
}
func (s *Service) env(name string) string {
	if s.options.CredentialEnv != nil {
		return s.options.CredentialEnv(name)
	}
	return os.Getenv(name)
}

var envRef = regexp.MustCompile(`^env:[A-Z][A-Z0-9_]{0,79}$`)
var fileRef = regexp.MustCompile(`^file:[0-9a-f-]{36}$`)

func (s *Service) Credentials(ctx context.Context, ref string) (Credentials, error) {
	var raw any
	var e error
	switch {
	case ref == "env:legacy-oss":
		v := map[string]any{"accessKeyId": s.env("OSS_ACCESS_KEY_ID"), "secretAccessKey": s.env("OSS_ACCESS_KEY_SECRET")}
		if t := s.env("OSS_STS_TOKEN"); t != "" {
			v["sessionToken"] = t
		}
		raw = v
	case envRef.MatchString(ref):
		e = json.Unmarshal([]byte(s.env("SEDGE_STORAGE_CREDENTIALS_"+ref[4:])), &raw)
	case fileRef.MatchString(ref):
		file, x := s.SecretsPath()
		if x != nil {
			return Credentials{}, unavailable()
		}
		values, x := readStore(file)
		if x != nil {
			return Credentials{}, unavailable()
		}
		entry, ok := values[ref]
		if !ok || s.options.Keyring == nil {
			return Credentials{}, unavailable()
		}
		ring, x := s.options.Keyring(ctx)
		if x != nil {
			return Credentials{}, unavailable()
		}
		plaintext, x := cryptox.OpenSecret(ring.Keys[entry.KeyID], ref, "storage", entry.KeyID, entry.Encrypted)
		if x != nil {
			return Credentials{}, unavailable()
		}
		e = json.Unmarshal([]byte(plaintext), &raw)
	default:
		return Credentials{}, unavailable()
	}
	var c Credentials
	if e != nil {
		return c, unavailable()
	}
	if _, e = parse("StorageCredentialsSchema", raw, &c); e != nil {
		return c, unavailable()
	}
	return c, nil
}
func (s *Service) CredentialsAvailable(ctx context.Context, ref string) bool {
	_, e := s.Credentials(ctx, ref)
	return e == nil
}
func (s *Service) CredentialFingerprint(ctx context.Context, ref string) (string, error) {
	c, e := s.Credentials(ctx, ref)
	if e != nil {
		return "", e
	}
	o := cryptox.OrderedObject{{Name: "accessKeyId", Value: c.AccessKeyID}, {Name: "secretAccessKey", Value: c.SecretAccessKey}}
	if c.SessionToken != "" || c.sessionTokenSet {
		o = append(o, cryptox.Field{Name: "sessionToken", Value: c.SessionToken})
	}
	return cryptox.LegacyJSONHash(o)
}

func (c *Credentials) UnmarshalJSON(b []byte) error {
	var v struct {
		AccessKeyID     string  `json:"accessKeyId"`
		SecretAccessKey string  `json:"secretAccessKey"`
		SessionToken    *string `json:"sessionToken"`
	}
	if e := json.Unmarshal(b, &v); e != nil {
		return e
	}
	c.AccessKeyID = v.AccessKeyID
	c.SecretAccessKey = v.SecretAccessKey
	c.SessionToken = ""
	c.sessionTokenSet = v.SessionToken != nil
	if v.SessionToken != nil {
		c.SessionToken = *v.SessionToken
	}
	return nil
}
