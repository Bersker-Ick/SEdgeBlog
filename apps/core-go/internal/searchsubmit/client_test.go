package searchsubmit

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testKey(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return key, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}))
}

func TestSignJWTVerifiesWithPublicKey(t *testing.T) {
	key, pemKey := testKey(t)
	account := &ServiceAccount{
		ClientEmail: "push@example.iam.gserviceaccount.com",
		PrivateKey:  pemKey,
		TokenURI:    "https://oauth2.googleapis.com/token",
	}
	now := time.Unix(1_800_000_000, 0)
	token, err := SignJWT(account, "https://www.googleapis.com/auth/indexing", now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("want three segments, got %d", len(parts))
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err = rsa.VerifyPKCS1v15(&key.PublicKey, 0, []byte{}, nil); err == nil {
		t.Fatal("empty signature must not verify")
	}
	if err = rsa.VerifyPKCS1v15(&key.PublicKey, 5, digest[:], signature); err != nil {
		t.Fatalf("signature rejected: %v", err)
	}
	claimsRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims tokenClaims
	if err = json.Unmarshal(claimsRaw, &claims); err != nil {
		t.Fatal(err)
	}
	if claims.Iss != account.ClientEmail || claims.Aud != account.TokenURI {
		t.Fatalf("claims not bound to the account: %+v", claims)
	}
	if claims.Exp-claims.Iat != 3600 {
		t.Fatalf("token lifetime should be one hour, got %d", claims.Exp-claims.Iat)
	}
}

func TestSignJWTRejectsBrokenKey(t *testing.T) {
	_, err := SignJWT(&ServiceAccount{ClientEmail: "a@b.c", PrivateKey: "not a pem", TokenURI: "https://oauth2.googleapis.com/token"}, "scope", time.Now())
	if err == nil {
		t.Fatal("broken key must fail")
	}
}

func bundle(siteURL string, contents ...bundleContent) string {
	encoded, _ := json.Marshal(map[string]any{
		"settings": map[string]any{"siteUrl": siteURL},
		"contents": contents,
	})
	return string(encoded)
}

func TestCollectURLsComparesAgainstPreviousRelease(t *testing.T) {
	before := bundle("https://blog.example.com",
		bundleContent{ID: "a", Path: "/archives/a", Revision: 1, PublishedAt: "2026-01-01"},
		bundleContent{ID: "b", Path: "/archives/b", Revision: 1, PublishedAt: "2026-01-02"},
	)
	now := bundle("https://blog.example.com",
		bundleContent{ID: "a", Path: "/archives/a", Revision: 1, PublishedAt: "2026-01-01"},
		bundleContent{ID: "b", Path: "/archives/b", Revision: 2, PublishedAt: "2026-01-03"},
		bundleContent{ID: "c", Path: "/moments/c", Revision: 1, PublishedAt: "2026-01-04"},
	)
	urls, siteURL, truncated, err := CollectURLs(now, before)
	if err != nil {
		t.Fatal(err)
	}
	if siteURL != "https://blog.example.com" || truncated {
		t.Fatalf("unexpected site or truncation: %q %v", siteURL, truncated)
	}
	want := []string{"https://blog.example.com/moments/c", "https://blog.example.com/archives/b"}
	if strings.Join(urls, ",") != strings.Join(want, ",") {
		t.Fatalf("want %v, got %v", want, urls)
	}
}

func TestCollectURLsFirstReleaseIncludesEverythingAndCaps(t *testing.T) {
	contents := make([]bundleContent, 0, MaxURLsPerRelease+3)
	for i := 0; i < MaxURLsPerRelease+3; i++ {
		contents = append(contents, bundleContent{
			ID:          string(rune('a'+i%26)) + string(rune('a'+i/26)),
			Path:        "/p/" + string(rune('a'+i%26)) + string(rune('a'+i/26)),
			Revision:    1,
			PublishedAt: time.Unix(int64(1_700_000_000+i), 0).UTC().Format(time.RFC3339),
		})
	}
	urls, _, truncated, err := CollectURLs(bundle("https://blog.example.com", contents...), "")
	if err != nil {
		t.Fatal(err)
	}
	if !truncated || len(urls) != MaxURLsPerRelease {
		t.Fatalf("want %d truncated urls, got %d (%v)", MaxURLsPerRelease, len(urls), truncated)
	}
}

func TestCollectURLsEncodesNonASCIIPaths(t *testing.T) {
	urls, _, _, err := CollectURLs(bundle("https://blog.example.com", bundleContent{ID: "a", Path: "/archives/中文标题", Revision: 1}), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(urls) != 1 || !strings.Contains(urls[0], "%E4%B8%AD%E6%96%87") {
		t.Fatalf("path should be percent-encoded, got %v", urls)
	}
}

func TestCollectURLsRejectsUnusableSite(t *testing.T) {
	for _, site := range []string{"", "ftp://blog.example.com", "not a url"} {
		if _, _, _, err := CollectURLs(bundle(site, bundleContent{ID: "a", Path: "/a", Revision: 1}), ""); err == nil {
			t.Fatalf("site %q must be rejected", site)
		}
	}
}

func server(t *testing.T, handler http.HandlerFunc, wantPath string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc(wantPath, handler)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func hostOfServer(srv *httptest.Server) string {
	return strings.TrimPrefix(srv.URL, "http://")
}

func TestSendBaiduPostsNewlineSeparatedURLs(t *testing.T) {
	var gotSite, gotToken, gotBody, gotType string
	srv := server(t, func(w http.ResponseWriter, r *http.Request) {
		gotSite = r.URL.Query().Get("site")
		gotToken = r.URL.Query().Get("token")
		gotType = r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		_, _ = w.Write([]byte(`{"success":2,"remain":98}`))
	}, "/urls")

	result, failure := Send(context.Background(), srv.Client(), SendConfig{
		Engine:       EngineBaidu,
		Endpoint:     srv.URL + "/urls",
		AllowedHosts: []string{hostOfServer(srv)},
		SiteURL:      "https://blog.example.com",
		URLs:         []string{"https://blog.example.com/a", "https://blog.example.com/b"},
		Creds:        Credentials{BaiduToken: "token-123"},
	})
	if failure != nil {
		t.Fatal(failure)
	}
	if gotSite != "blog.example.com" || gotToken != "token-123" {
		t.Fatalf("bad query: site=%q token=%q", gotSite, gotToken)
	}
	if gotType != "text/plain" {
		t.Fatalf("baidu expects text/plain, got %q", gotType)
	}
	if gotBody != "https://blog.example.com/a\nhttps://blog.example.com/b" {
		t.Fatalf("unexpected body %q", gotBody)
	}
	if result.Submitted != 2 || result.StatusCode != 200 {
		t.Fatalf("unexpected result %+v", result)
	}
}

func TestSendBaiduTreatsClientErrorAsPermanent(t *testing.T) {
	srv := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":401,"message":"token is not valid"}`))
	}, "/urls")
	_, failure := Send(context.Background(), srv.Client(), SendConfig{
		Engine:       EngineBaidu,
		Endpoint:     srv.URL + "/urls",
		AllowedHosts: []string{hostOfServer(srv)},
		SiteURL:      "https://blog.example.com",
		URLs:         []string{"https://blog.example.com/a"},
		Creds:        Credentials{BaiduToken: "bad"},
	})
	if failure == nil || !failure.Permanent {
		t.Fatalf("401 must be permanent, got %+v", failure)
	}
}

func TestSendIndexNowSendsKeyAndList(t *testing.T) {
	var body map[string]any
	srv := server(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.WriteHeader(http.StatusAccepted)
	}, "/indexnow")
	_, failure := Send(context.Background(), srv.Client(), SendConfig{
		Engine:       EngineIndexNow,
		Endpoint:     srv.URL + "/indexnow",
		AllowedHosts: []string{hostOfServer(srv)},
		SiteURL:      "https://blog.example.com",
		URLs:         []string{"https://blog.example.com/a"},
		Creds:        Credentials{IndexNow: "key-1"},
		Settings:     Settings{IndexNowKeyLocation: "https://blog.example.com/key-1.txt"},
	})
	if failure != nil {
		t.Fatal(failure)
	}
	if body["host"] != "blog.example.com" || body["key"] != "key-1" {
		t.Fatalf("unexpected payload %+v", body)
	}
	if body["keyLocation"] != "https://blog.example.com/key-1.txt" {
		t.Fatalf("keyLocation missing: %+v", body)
	}
	if list, _ := body["urlList"].([]any); len(list) != 1 {
		t.Fatalf("urlList wrong: %+v", body["urlList"])
	}
}

func TestSendIndexNowRateLimitIsTransient(t *testing.T) {
	srv := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}, "/indexnow")
	_, failure := Send(context.Background(), srv.Client(), SendConfig{
		Engine:       EngineIndexNow,
		Endpoint:     srv.URL + "/indexnow",
		AllowedHosts: []string{hostOfServer(srv)},
		SiteURL:      "https://blog.example.com",
		URLs:         []string{"https://blog.example.com/a"},
		Creds:        Credentials{IndexNow: "key-1"},
	})
	if failure == nil || failure.Permanent {
		t.Fatalf("429 must be transient, got %+v", failure)
	}
}

func TestSendGoogleExchangesJWTThenPublishes(t *testing.T) {
	_, pemKey := testKey(t)
	var authorized []string
	publish := server(t, func(w http.ResponseWriter, r *http.Request) {
		authorized = append(authorized, r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"urlNotificationMetadata":{}}`))
	}, "/v1/urlNotifications:publish")
	token := server(t, func(w http.ResponseWriter, r *http.Request) {
		form, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(form), "grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Ajwt-bearer") {
			t.Errorf("unexpected token body %q", form)
		}
		_, _ = w.Write([]byte(`{"access_token":"access-1","expires_in":3599}`))
	}, "/token")

	_, failure := Send(context.Background(), publish.Client(), SendConfig{
		Engine:       EngineGoogle,
		Endpoint:     publish.URL + "/v1/urlNotifications:publish",
		AllowedHosts: []string{hostOfServer(publish)},
		SiteURL:      "https://blog.example.com",
		URLs:         []string{"https://blog.example.com/a", "https://blog.example.com/b"},
		Creds: Credentials{Google: &ServiceAccount{
			ClientEmail: "push@example.iam.gserviceaccount.com",
			PrivateKey:  pemKey,
			TokenURI:    token.URL + "/token",
		}},
	})
	if failure != nil {
		t.Fatal(failure)
	}
	if len(authorized) != 2 || authorized[0] != "Bearer access-1" {
		t.Fatalf("publish must carry the access token, got %v", authorized)
	}
}

func TestSendGoogleCapsBatch(t *testing.T) {
	_, pemKey := testKey(t)
	calls := 0
	publish := server(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{}`))
	}, "/publish")
	token := server(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"t"}`))
	}, "/token")
	urls := make([]string, 12)
	for i := range urls {
		urls[i] = "https://blog.example.com/" + string(rune('a'+i))
	}
	_, failure := Send(context.Background(), publish.Client(), SendConfig{
		Engine:       EngineGoogle,
		Endpoint:     publish.URL + "/publish",
		AllowedHosts: []string{hostOfServer(publish)},
		SiteURL:      "https://blog.example.com",
		URLs:         urls,
		Creds:        Credentials{Google: &ServiceAccount{ClientEmail: "a@b.c", PrivateKey: pemKey, TokenURI: token.URL + "/token"}},
	})
	if failure != nil {
		t.Fatal(failure)
	}
	if calls != googleBatch {
		t.Fatalf("want %d publish calls, got %d", googleBatch, calls)
	}
}

func TestSendRefusesEndpointOutsideAllowList(t *testing.T) {
	srv := server(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("must not reach the server")
	}, "/urls")
	_, failure := Send(context.Background(), srv.Client(), SendConfig{
		Engine:       EngineBaidu,
		Endpoint:     srv.URL + "/urls",
		AllowedHosts: []string{"data.zz.baidu.com"},
		SiteURL:      "https://blog.example.com",
		URLs:         []string{"https://blog.example.com/a"},
		Creds:        Credentials{BaiduToken: "t"},
	})
	if failure == nil || !failure.Permanent {
		t.Fatalf("unlisted host must be refused, got %+v", failure)
	}
}

func TestSettingsValidate(t *testing.T) {
	ok := Settings{Enabled: true, Engines: map[Engine]bool{EngineBaidu: true}, Proxy: "http://127.0.0.1:1080"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	cases := []Settings{
		{Proxy: "socks5://127.0.0.1:1080"},
		{Proxy: "http://127.0.0.1:1080/path"},
		{Proxy: "http://user:pass@127.0.0.1:1080"},
		{Enabled: true, Engines: map[Engine]bool{EngineGoogle: true}},
		{IndexNowKeyLocation: "ftp://blog.example.com/key.txt"},
	}
	for i, value := range cases {
		if err := value.Validate(); err == nil {
			t.Fatalf("case %d should be rejected", i)
		}
	}
	acknowledged := Settings{Enabled: true, Engines: map[Engine]bool{EngineGoogle: true}, GoogleAcknowledged: true}
	if err := acknowledged.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestNewClientOnlyProxiesGoogle(t *testing.T) {
	settings := Settings{Proxy: "http://127.0.0.1:1080"}
	for _, engine := range Engines {
		client, err := NewClient(engine, settings)
		if err != nil {
			t.Fatal(err)
		}
		transport, ok := client.Transport.(*http.Transport)
		if !ok {
			t.Fatal("unexpected transport")
		}
		if engine == EngineGoogle && transport.Proxy == nil {
			t.Fatal("google should use the proxy")
		}
		if engine != EngineGoogle && transport.Proxy != nil {
			t.Fatalf("%s must go direct", engine)
		}
	}
}

func TestNewClientBlocksMetadataProxyAndRedirects(t *testing.T) {
	for _, bad := range []string{
		"http://169.254.169.254",
		"http://100.100.100.200:80",
		"http://[fe80::1]:8080",
		"http://[fd00:ec2::254]:80",
		"http://metadata.google.internal",
	} {
		if err := (Settings{Proxy: bad}).Validate(); err == nil {
			t.Fatalf("metadata proxy %q must be rejected", bad)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1/redirected", http.StatusFound)
	}))
	defer srv.Close()

	client, err := NewClient(EngineBaidu, Settings{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Get(srv.URL); err == nil {
		t.Fatal("expected redirect to be rejected")
	}
}
