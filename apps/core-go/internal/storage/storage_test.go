package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"hash/crc64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func TestSDKMultipartOwnershipAndCondition(t *testing.T) {
	for _, kind := range []string{"oss", "cos", "s3"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			var mu sync.Mutex
			var stored []byte
			var owner, digest, mime string
			uploads := map[string][]byte{}
			headers := map[string]http.Header{}
			counter := 0
			conditions := 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				q := r.URL.Query()
				key := strings.TrimPrefix(r.URL.Path, "/")
				key = strings.TrimPrefix(key, "fixture-bucket/")
				meta := "x-" + kind + "-meta-"
				if kind == "s3" {
					meta = "x-amz-meta-"
				}
				w.Header().Set("Content-Type", "application/xml")
				if _, ok := q["versioning"]; ok {
					_, _ = io.WriteString(w, `<VersioningConfiguration xmlns="http://doc.s3.amazonaws.com/2006-03-01/"></VersioningConfiguration>`)
					return
				}
				if r.Method == "HEAD" && (key == "" || key == "fixture-bucket") {
					w.WriteHeader(200)
					return
				}
				if _, ok := q["uploads"]; ok && r.Method == "POST" {
					counter++
					id := fmt.Sprintf("upload-%d", counter)
					uploads[id] = nil
					headers[id] = r.Header.Clone()
					if kind != "s3" && r.Header.Get("x-"+kind+"-forbid-overwrite") != "true" {
						t.Error("missing no-overwrite initiate")
					}
					fmt.Fprintf(w, `<InitiateMultipartUploadResult><Bucket>fixture-bucket</Bucket><Key>%s</Key><UploadId>%s</UploadId></InitiateMultipartUploadResult>`, key, id)
					return
				}
				if id := q.Get("uploadId"); id != "" {
					switch r.Method {
					case "PUT":
						body, e := io.ReadAll(r.Body)
						if e != nil {
							t.Error(e)
						}
						uploads[id] = append(uploads[id], body...)
						if kind == "cos" {
							w.Header().Set("x-cos-hash-crc64ecma", fmt.Sprint(crc64.Checksum(body, crc64.MakeTable(crc64.ECMA))))
						}
						w.Header().Set("ETag", `"part-checksum"`)
						return
					case "POST":
						var complete struct {
							Parts []struct {
								ETag string `xml:"ETag"`
							} `xml:"Part"`
						}
						if xml.NewDecoder(r.Body).Decode(&complete) != nil || len(complete.Parts) == 0 {
							t.Error("invalid complete parts")
						}
						conditional := r.Header.Get("If-None-Match")
						if kind != "s3" {
							conditional = r.Header.Get("x-" + kind + "-forbid-overwrite")
						}
						if conditional == "" {
							t.Error("missing conditional complete")
						}
						if stored != nil {
							conditions++
							if kind == "s3" {
								w.WriteHeader(412)
								_, _ = io.WriteString(w, `<Error><Code>PreconditionFailed</Code><Message>exists</Message></Error>`)
							} else {
								w.WriteHeader(409)
								_, _ = io.WriteString(w, `<Error><Code>FileAlreadyExists</Code><Message>exists</Message></Error>`)
							}
							return
						}
						stored = append([]byte(nil), uploads[id]...)
						h := headers[id]
						owner = h.Get(meta + "sedgeblog")
						digest = h.Get(meta + "sha256")
						mime = h.Get("Content-Type")
						fmt.Fprintf(w, `<CompleteMultipartUploadResult><Location>https://fixture.example/%s</Location><Bucket>fixture-bucket</Bucket><Key>%s</Key><ETag>"object-checksum"</ETag></CompleteMultipartUploadResult>`, key, key)
						return
					case "DELETE":
						delete(uploads, id)
						w.WriteHeader(204)
						return
					}
				}
				switch r.Method {
				case "HEAD", "GET":
					if stored == nil {
						w.WriteHeader(404)
						return
					}
					w.Header().Set(meta+"sedgeblog", owner)
					w.Header().Set(meta+"sha256", digest)
					w.Header().Set("Content-Type", mime)
					w.Header().Set("Content-Length", fmt.Sprint(len(stored)))
					if r.Method == "GET" {
						_, _ = w.Write(stored)
					}
				case "DELETE":
					stored = nil
					w.WriteHeader(204)
				default:
					t.Errorf("unexpected protocol method %s", r.Method)
					w.WriteHeader(400)
				}
			}))
			defer server.Close()
			config := Config{Bucket: "fixture-bucket", Region: "cn-test-1", Endpoint: server.URL, ForcePathStyle: true}
			driver, e := CloudDriver(kind, config, Credentials{AccessKeyID: "synthetic-key", SecretAccessKey: "synthetic-secret"}, server.Client())
			if e != nil {
				t.Fatal(e)
			}
			// OSS uses virtual hosting by default. Pin the mock dial target while retaining
			// the SDK's signed host; this transport is confined to this synthetic test.
			if kind == "oss" {
				config.Region = ""
				client := server.Client()
				base := client.Transport
				client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
					copy := r.Clone(r.Context())
					u := *r.URL
					u.Host = strings.TrimPrefix(server.URL, "https://")
					copy.URL = &u
					return base.RoundTrip(copy)
				})
				driver, e = CloudDriver(kind, config, Credentials{AccessKeyID: "synthetic-key", SecretAccessKey: "synthetic-secret"}, client)
				if e != nil {
					t.Fatal(e)
				}
			}
			data := bytes.Repeat([]byte("synthetic multipart body"), 300000)
			sum := sha256.Sum256(data)
			expected := Object{"owner:test", hex.EncodeToString(sum[:]), int64(len(data)), "image/png"}
			path := filepath.Join(t.TempDir(), "source")
			if e = os.WriteFile(path, data, 0600); e != nil {
				t.Fatal(e)
			}
			managed := &ManagedStorage{Identity: "test", Prefix: "sedge", Driver: driver}
			key := "sedge/test.png"
			var checkpoint Checkpoint
			save := func(c Checkpoint) error { checkpoint = c; return nil }
			if e = managed.Write(ctx, key, path, expected, nil, save); e != nil {
				t.Fatal(e)
			}
			if len(checkpoint.Parts) != 2 {
				t.Fatalf("parts=%d", len(checkpoint.Parts))
			}
			ok, e := managed.Inspect(ctx, key, expected)
			if e != nil || !ok {
				t.Fatalf("inspect=%v error=%v", ok, e)
			}
			wrong := expected
			wrong.Owner = "different"
			if _, e = managed.Inspect(ctx, key, wrong); e == nil {
				t.Fatal("ownership mismatch accepted")
			}
			if kind == "s3" {
				e = managed.Write(ctx, key, path, expected, nil, save)
				var conflict *WriteConflict
				if !errors.As(e, &conflict) {
					t.Fatalf("expected conditional conflict: %T %v", e, e)
				}
				if conditions != 1 {
					t.Fatal("conditional request not attempted")
				}
			}
			if e = managed.RemoveOwned(ctx, key, expected); e != nil {
				t.Fatal(e)
			}
			if e = managed.AbortOwnedUpload(ctx, key, expected, json.RawMessage(jsonText(checkpoint))); e != nil {
				t.Fatal(e)
			}
			ok, e = managed.Inspect(ctx, key, expected)
			if e != nil || ok {
				t.Fatal("object not removed")
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newStorageFixture(t *testing.T) (*Service, *security.Principal) {
	t.Helper()
	root := t.TempDir()
	db, e := database.Open(filepath.Join(root, "data", "blog.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	if _, e = db.Exec(context.Background(), "INSERT INTO admins VALUES(?,?)", "owner", "synthetic-unused-hash"); e != nil {
		t.Fatal(e)
	}
	key := bytes.Repeat([]byte{7}, 32)
	ring := func(context.Context) (security.Keyring, error) {
		return security.Keyring{Active: "key-one", Keys: map[string][]byte{"key-one": key}}, nil
	}
	auth, e := security.Register(http.NewServeMux(), db, security.Options{Keyring: ring})
	if e != nil {
		t.Fatal(e)
	}
	p, e := auth.ResolveActor(context.Background(), "owner")
	if e != nil {
		t.Fatal(e)
	}
	return New(db, auth, Options{AdminOrigin: "https://admin.example", SecretsFile: filepath.Join(root, "keys", "storage.json"), AssetRoot: filepath.Join(root, "assets"), Keyring: ring, CredentialEnv: func(name string) string {
		if name == "SEDGE_STORAGE_CREDENTIALS_TEST" {
			return `{"accessKeyId":"key","secretAccessKey":"secret","sessionToken":""}`
		}
		return ""
	}}), p
}
func TestStoragePolicyFrozenRevisionsAndReplay(t *testing.T) {
	s, p := newStorageFixture(t)
	ctx := context.Background()
	input := map[string]any{"operationId": database.MustID(), "name": "本地", "driver": "local-bundle"}
	created, e := s.Create(ctx, p, input)
	if e != nil {
		t.Fatal(e)
	}
	id := created["id"].(string)
	replay, e := s.Create(ctx, p, input)
	if e != nil || replay["id"] != id {
		t.Fatal("operation replay changed")
	}
	input["name"] = "冲突"
	if _, e = s.Create(ctx, p, input); e == nil {
		t.Fatal("operation conflict accepted")
	}
	binding, e := s.Select(ctx, p, id, "image", false)
	if e != nil {
		t.Fatal(e)
	}
	patched, e := s.Patch(ctx, p, id, map[string]any{"operationId": database.MustID(), "name": "新名称", "baseRevision": 1, "enabled": false})
	if e != nil || patched["revision"] != int64(2) {
		t.Fatalf("patch %v %v", patched, e)
	}
	old, e := s.Config(ctx, binding)
	if e != nil || old.PublicBaseURL != "/_media" {
		t.Fatal("frozen config lost")
	}
	if e = s.AuthorizeBinding(ctx, p, binding, "image", false); e == nil {
		t.Fatal("disabled storage writable")
	}
	if _, e = s.Default(ctx, p, id, map[string]any{"operationId": database.MustID(), "baseRevision": 2}); e == nil {
		t.Fatal("disabled default accepted")
	}
}
func TestStorageCredentialCompatibilityAndPaths(t *testing.T) {
	s, _ := newStorageFixture(t)
	ctx := context.Background()
	c, e := s.Credentials(ctx, "env:TEST")
	if e != nil {
		t.Fatal(e)
	}
	fp, e := s.CredentialFingerprint(ctx, "env:TEST")
	if e != nil {
		t.Fatal(e)
	}
	want, _ := cryptox.LegacyJSONHash(cryptox.OrderedObject{{Name: "accessKeyId", Value: "key"}, {Name: "secretAccessKey", Value: "secret"}, {Name: "sessionToken", Value: ""}})
	if fp != want {
		t.Fatal("empty optional session token changed fingerprint")
	}
	ref, e := s.SaveCredentials(ctx, c)
	if e != nil {
		t.Fatal(e)
	}
	stored, e := s.Credentials(ctx, ref)
	if e != nil || stored.AccessKeyID != c.AccessKeyID || !stored.sessionTokenSet {
		t.Fatal("credential roundtrip")
	}
	path, e := s.SecretsPath()
	if e != nil {
		t.Fatal(e)
	}
	stat, _ := os.Stat(path)
	if stat.Mode().Perm() != 0600 {
		t.Fatal("credential permissions")
	}
	b, _ := os.ReadFile(path)
	if bytes.Contains(b, []byte(`"secretAccessKey"`)) {
		t.Fatal("plaintext persisted")
	}
	s.options.SecretsFile = filepath.Join(filepath.Dir(s.DB.Path), "forbidden.json")
	if _, e = s.SecretsPath(); e == nil {
		t.Fatal("database-contained credentials accepted")
	}
}
func TestStorageNetworkAndLegacyIdentity(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "169.254.169.254", "100.100.100.200", "::ffff:8.8.8.8", "2002::1", "2001:db8::1", "3fff::1", "fc00::1"} {
		if AllowedAddress(ip, false, "") {
			t.Errorf("accepted %s", ip)
		}
	}
	if !AllowedAddress("10.2.3.4", true, "10.0.0.0/8") || AllowedAddress("169.254.169.254", true, "169.0.0.0/8") {
		t.Fatal("private network guard")
	}
	if !AllowedAddress("2606:4700:4700::1111", false, "") {
		t.Fatal("public IPv6 blocked")
	}
	c := Config{Bucket: "bucket", Endpoint: "https://oss.example", Prefix: "sedge", PublicBaseURL: "https://images.example"}
	want, _ := cryptox.LegacyJSONHash([]any{c.Bucket, c.Endpoint, c.Prefix, c.PublicBaseURL})
	if Identity("oss", c) != want {
		t.Fatal("legacy OSS identity changed")
	}
}

type cleanupProbeDriver struct {
	s           *Service
	removeCalls int
	present     bool
	lastKey     string
}

func (d *cleanupProbeDriver) Head(ctx context.Context, key string) (*Object, error) {
	if !d.present {
		return nil, nil
	}
	row, e := d.s.DB.One(ctx, "SELECT expected FROM storage_policy_probes WHERE object_key=?", key)
	if e != nil || row == nil {
		return nil, e
	}
	var o Object
	e = json.Unmarshal([]byte(row.String("expected")), &o)
	return &o, e
}
func (d *cleanupProbeDriver) Get(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(ProbeBytes())), nil
}
func (d *cleanupProbeDriver) Initiate(context.Context, string, Object) (string, error) {
	return "", errors.New("unexpected probe write")
}
func (d *cleanupProbeDriver) Part(context.Context, string, string, int, io.ReadSeeker, int64) (string, error) {
	return "", errors.New("unexpected probe part")
}
func (d *cleanupProbeDriver) Complete(context.Context, string, string, []Part) error {
	return errors.New("unexpected probe complete")
}
func (d *cleanupProbeDriver) Remove(ctx context.Context, key string) error {
	d.removeCalls++
	d.lastKey = key
	if d.removeCalls == 1 {
		return errors.New("synthetic interrupted cleanup")
	}
	d.present = false
	return nil
}
func (d *cleanupProbeDriver) Abort(context.Context, string, string) error { return nil }
func (d *cleanupProbeDriver) Check(context.Context) error {
	return errors.New("synthetic control-plane failure")
}
func TestProbeCleanupReceiptRetryAndCredentialChange(t *testing.T) {
	s, p := newStorageFixture(t)
	ctx := context.Background()
	driver := &cleanupProbeDriver{s: s, present: true}
	s.options.DriverFactory = func(string, Config, Credentials) (ObjectDriver, error) { return driver, nil }
	policy, e := s.Create(ctx, p, map[string]any{"operationId": database.MustID(), "name": "测试存储", "driver": "oss", "config": map[string]any{"bucket": "fixture", "endpoint": "https://oss.example", "publicBaseUrl": "https://media.example", "prefix": "assets", "credentialRef": "env:TEST"}})
	if e != nil {
		t.Fatal(e)
	}
	id := policy["id"].(string)
	input := map[string]any{"operationId": database.MustID(), "mode": "write"}
	first, e := s.Probe(ctx, p, id, input)
	if e != nil || first["retrySameOperation"] != true {
		t.Fatalf("cleanup pending %v %v", first, e)
	}
	row, e := s.DB.One(ctx, "SELECT * FROM storage_policy_probes WHERE operation_id=?", input["operationId"])
	if e != nil || row.String("state") != "cleanup" || row.Int("lease_until") != 0 {
		t.Fatalf("durable cleanup %v %v", row, e)
	}
	second, e := s.Probe(ctx, p, id, input)
	if e != nil || second["ok"] != false || second["retrySameOperation"] != nil || driver.removeCalls != 2 {
		t.Fatalf("cleanup resumed %v %v calls=%d", second, e, driver.removeCalls)
	}
	if !strings.HasPrefix(driver.lastKey, "assets/.sedge-probes/") {
		t.Fatal("probe escaped assigned prefix")
	}
	third, e := s.Probe(ctx, p, id, input)
	if e != nil || third["message"] != second["message"] || driver.removeCalls != 2 {
		t.Fatal("completed replay changed", e)
	}
	s.options.CredentialEnv = func(string) string { return `{"accessKeyId":"changed","secretAccessKey":"changed"}` }
	changed, e := s.Probe(ctx, p, id, input)
	if e != nil || changed["ok"] != false || changed["message"] == third["message"] {
		t.Fatal("stale credential evidence reused", e)
	}
}
