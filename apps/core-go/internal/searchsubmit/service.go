package searchsubmit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

// ErrRetryUnavailable marks user-facing retry preconditions (unknown engine or
// no eligible failed/skipped rows) so HTTP handlers can distinguish them from
// internal database errors.
var ErrRetryUnavailable = errors.New("retry unavailable")

// nowFunc is a seam for tests that assert on backoff windows.
var nowFunc = time.Now

// Service owns the queue. One release produces at most one row per engine, so a
// retried deploy cannot double-submit.
type Service struct {
	DB      *database.Store
	DataDir string
	// Endpoints overrides production hosts in tests only.
	Endpoints map[Engine]string
	// Client overrides the HTTP client in tests only.
	Client func(Engine, Settings) (*http.Client, error)
	// Reconcile state is per process: a restart may re-inspect a release whose
	// delta turned out empty, which is cheap and self-correcting.
	reconcileMu   sync.Mutex
	lastReconcile time.Time
	reconciled    map[string]bool
}

// endpoint returns the URL and the hosts Send may talk to. Production values
// come from the fixed table; test overrides carry their own loopback host.
func (s *Service) endpoint(engine Engine) (string, []string) {
	if s.Endpoints != nil {
		if value := s.Endpoints[engine]; value != "" {
			parsed, err := url.Parse(value)
			if err == nil && parsed.Host != "" {
				return value, []string{parsed.Host}
			}
		}
	}
	return DefaultEndpoint(engine), []string{Hosts[engine]}
}

func (s *Service) client(engine Engine, settings Settings) (*http.Client, error) {
	if s.Client != nil {
		return s.Client(engine, settings)
	}
	return NewClient(engine, settings)
}

func (s *Service) now() time.Time {
	if s == nil {
		return time.Now()
	}
	return nowFunc()
}

// LoadSettings returns the stored settings, or defaults when nothing is stored.
func (s *Service) LoadSettings(ctx context.Context) (Settings, int64, error) {
	row, err := s.DB.One(ctx, "SELECT value,revision FROM search_push_settings WHERE id=1")
	if err != nil {
		return Settings{}, 0, err
	}
	if row == nil {
		return DefaultSettings(), 0, nil
	}
	var stored Settings
	if err = json.Unmarshal([]byte(row.String("value")), &stored); err != nil {
		// A corrupt row must not wedge publishing: fall back to "everything off".
		return DefaultSettings(), row.Int("revision"), nil
	}
	return stored.Normalize(), row.Int("revision"), nil
}

// SaveSettings validates and stores the settings, bumping the revision so the
// admin UI can detect a concurrent edit.
func (s *Service) SaveSettings(ctx context.Context, settings Settings, revision int64) (Settings, int64, error) {
	settings = settings.Normalize()
	if err := settings.Validate(); err != nil {
		return Settings{}, 0, err
	}
	encoded, err := json.Marshal(settings)
	if err != nil {
		return Settings{}, 0, err
	}
	now := s.now().Format(time.RFC3339)
	var next int64
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		row, e := s.DB.One(ctx, "SELECT revision FROM search_push_settings WHERE id=1")
		if e != nil {
			return e
		}
		var current int64
		if row != nil {
			current = row.Int("revision")
		}
		if revision != current {
			return ErrRevisionConflict
		}
		next = current + 1
		_, e = s.DB.Exec(ctx, `INSERT INTO search_push_settings(id,value,revision,updated_at) VALUES(1,?,?,?)
ON CONFLICT(id) DO UPDATE SET value=excluded.value,revision=excluded.revision,updated_at=excluded.updated_at`, string(encoded), next, now)
		return e
	})
	if err != nil {
		return Settings{}, 0, err
	}
	return settings, next, nil
}

// ErrRevisionConflict means someone else saved the settings in the meantime.
var ErrRevisionConflict = errors.New("搜索推送设置已被其他页面修改")

// Enqueue records one row per enabled engine for a release that finished
// deploying. It is idempotent: a second call finds the unique index and does
// nothing.
func (s *Service) Enqueue(ctx context.Context, releaseID string) error {
	settings, _, err := s.LoadSettings(ctx)
	if err != nil || !settings.Enabled {
		return err
	}
	enabled := make([]Engine, 0, len(Engines))
	for _, engine := range Engines {
		if settings.Engines[engine] {
			enabled = append(enabled, engine)
		}
	}
	if len(enabled) == 0 {
		return nil
	}
	row, err := s.DB.One(ctx, "SELECT bundle,generation FROM releases WHERE id=?", releaseID)
	if err != nil {
		return err
	}
	if row == nil {
		return nil
	}
	var previous string
	before, err := s.DB.One(ctx, "SELECT bundle FROM releases WHERE generation<? ORDER BY generation DESC LIMIT 1", row.Int("generation"))
	if err != nil {
		return err
	}
	if before != nil {
		previous = before.String("bundle")
	}
	urls, _, truncated, err := CollectURLs(row.String("bundle"), previous)
	if err != nil || len(urls) == 0 {
		return nil
	}
	encoded, err := json.Marshal(urls)
	if err != nil {
		return err
	}
	now := s.now()
	created := now.Format(time.RFC3339)
	truncatedValue := 0
	if truncated {
		truncatedValue = 1
	}
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		for _, engine := range enabled {
			id, e := database.NewID()
			if e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, `INSERT OR IGNORE INTO search_submissions(id,release_id,engine,urls,truncated,state,attempts,next_attempt,created_at,updated_at) VALUES(?,?,?,?,?,'queued',0,?,?,?)`,
				id, releaseID, string(engine), string(encoded), truncatedValue, now.UnixMilli(), created, created); e != nil {
				return e
			}
		}
		return nil
	})
}

// Reconcile catches releases that finished deploying but never got a queue row.
// The enqueue hook runs after the deployment transaction commits, so a crash in
// that window would otherwise lose the push for good.
//
// Bounded on purpose: a short window, a few releases per pass, once per
// interval. Turning the feature on must not replay months of history at the
// search engines, and an idle daemon must not re-parse large bundles every
// second.
const (
	reconcileInterval = 5 * time.Minute
	reconcileWindow   = 7 * 24 * time.Hour
	reconcileLimit    = 5
	reconcileMemory   = 200
)

func (s *Service) Reconcile(ctx context.Context) (bool, error) {
	now := s.now()
	s.reconcileMu.Lock()
	if !s.lastReconcile.IsZero() && now.Sub(s.lastReconcile) < reconcileInterval {
		s.reconcileMu.Unlock()
		return false, nil
	}
	s.lastReconcile = now
	s.reconcileMu.Unlock()

	settings, _, err := s.LoadSettings(ctx)
	if err != nil || !settings.Enabled {
		return false, err
	}
	rows, err := s.DB.Query(ctx, `SELECT r.id FROM releases r
WHERE r.created_at>=?
  AND EXISTS (SELECT 1 FROM deployments d WHERE d.release_id=r.id)
  AND NOT EXISTS (SELECT 1 FROM deployments d WHERE d.release_id=r.id AND d.state<>'succeeded')
  AND NOT EXISTS (SELECT 1 FROM search_submissions s WHERE s.release_id=r.id)
ORDER BY r.generation LIMIT ?`, now.Add(-reconcileWindow).UTC().Format("2006-01-02T15:04:05.000Z"), reconcileLimit)
	if err != nil {
		return false, err
	}
	worked := false
	for _, row := range rows {
		id := row.String("id")
		if s.seen(id) {
			continue
		}
		if err := s.Enqueue(ctx, id); err != nil {
			return worked, err
		}
		s.remember(id)
		worked = true
	}
	return worked, nil
}

func (s *Service) seen(id string) bool {
	s.reconcileMu.Lock()
	defer s.reconcileMu.Unlock()
	return s.reconciled[id]
}

// remember keeps a bounded set of releases already inspected. A release whose
// delta was empty produces no row on purpose, so without this it would be
// re-parsed on every pass.
func (s *Service) remember(id string) {
	s.reconcileMu.Lock()
	defer s.reconcileMu.Unlock()
	if s.reconciled == nil || len(s.reconciled) >= reconcileMemory {
		s.reconciled = map[string]bool{}
	}
	s.reconciled[id] = true
}

// RunOne sends at most one due submission. It returns true when it did work, so
// the shared scheduler keeps cycling without waiting for its ticker.
func (s *Service) RunOne(ctx context.Context, owner string, owns func() bool) (bool, error) {
	row, err := s.DB.One(ctx, `SELECT id,release_id,engine,urls,attempts,truncated FROM search_submissions
WHERE state='queued' AND next_attempt<=? ORDER BY next_attempt,created_at LIMIT 1`, s.now().UnixMilli())
	if err != nil || row == nil {
		return false, err
	}
	claimed, err := s.DB.Exec(ctx, "UPDATE search_submissions SET state='sending',updated_at=? WHERE id=? AND state='queued'", s.now().Format(time.RFC3339), row.String("id"))
	if err != nil {
		return false, err
	}
	if n, _ := claimed.RowsAffected(); n == 0 {
		return false, nil
	}
	if owns != nil && !owns() {
		_, err = s.DB.Exec(ctx, "UPDATE search_submissions SET state='queued' WHERE id=?", row.String("id"))
		return false, err
	}
	s.send(ctx, row)
	return true, nil
}

func (s *Service) send(ctx context.Context, row database.Row) {
	id := row.String("id")
	engine := Engine(row.String("engine"))
	urls := []string{}
	_ = json.Unmarshal([]byte(row.String("urls")), &urls)
	attempts := row.Int("attempts") + 1
	now := s.now()

	fail := func(failure *Failure) {
		state, next := "failed", now.UnixMilli()
		if !failure.Permanent && attempts < MaxAttempts {
			state = "queued"
			next = now.Add(backoff(attempts)).UnixMilli()
		}
		if _, dbErr := s.DB.Exec(ctx, `UPDATE search_submissions SET state=?,attempts=?,next_attempt=?,status_code=?,message=?,updated_at=? WHERE id=?`,
			state, attempts, next, failure.Status, failure.Message, now.Format(time.RFC3339), id); dbErr != nil {
			slog.Error("searchsubmit: failed to persist failure state", "id", id, "engine", engine, "error", dbErr)
		}
	}

	settings, _, err := s.LoadSettings(ctx)
	if err != nil {
		fail(transient(0, "读取推送设置失败"))
		return
	}
	if !settings.Enabled || !settings.Engines[engine] {
		if _, dbErr := s.DB.Exec(ctx, "UPDATE search_submissions SET state='skipped',attempts=?,message='通道已关闭',updated_at=? WHERE id=?", attempts, now.Format(time.RFC3339), id); dbErr != nil {
			slog.Error("searchsubmit: failed to persist skipped state", "id", id, "engine", engine, "error", dbErr)
		}
		return
	}
	siteURL, err := s.releaseSiteURL(ctx, row.String("release_id"))
	if err != nil {
		fail(transient(0, "读取发布包失败"))
		return
	}
	dir := CredentialDir(s.DataDir)
	creds, err := LoadCredentials(dir)
	if err != nil {
		slog.Error("searchsubmit: failed to load credentials", "id", id, "engine", engine, "error", err)
		fail(permanent(0, "读取搜索推送凭据失败，请检查文件格式与权限"))
		return
	}
	if !creds.Configured(engine, settings) {
		if _, dbErr := s.DB.Exec(ctx, "UPDATE search_submissions SET state='skipped',attempts=?,message=?,updated_at=? WHERE id=?",
			attempts, credentialHint(engine), now.Format(time.RFC3339), id); dbErr != nil {
			slog.Error("searchsubmit: failed to persist missing-credential state", "id", id, "engine", engine, "error", dbErr)
		}
		return
	}
	client, err := s.client(engine, settings)
	if err != nil {
		slog.Error("searchsubmit: failed to initialize client", "id", id, "engine", engine, "error", err)
		fail(permanent(0, "推送客户端配置无效，请检查代理设置"))
		return
	}
	endpoint, hosts := s.endpoint(engine)
	result, failure := Send(ctx, client, SendConfig{
		Engine:       engine,
		Endpoint:     endpoint,
		AllowedHosts: hosts,
		SiteURL:      siteURL,
		URLs:         urls,
		Creds:        creds,
		Settings:     settings,
	})
	if failure != nil {
		fail(failure)
		return
	}
	message := result.Message
	if row.Int("truncated") == 1 {
		message += "（本次变更超过上限，只推送了最新的一批）"
	}
	if _, dbErr := s.DB.Exec(ctx, `UPDATE search_submissions SET state='succeeded',attempts=?,status_code=?,submitted=?,message=?,next_attempt=0,updated_at=? WHERE id=?`,
		attempts, result.StatusCode, result.Submitted, message, s.now().Format(time.RFC3339), id); dbErr != nil {
		slog.Error("searchsubmit: failed to persist succeeded state", "id", id, "engine", engine, "error", dbErr)
	}
}

func credentialHint(engine Engine) string {
	switch engine {
	case EngineBaidu:
		return "未配置凭据：credentials/search/baidu.token"
	case EngineIndexNow:
		return "未配置凭据：credentials/search/indexnow.key"
	case EngineGoogle:
		return "未配置凭据：credentials/search/google-service-account.json"
	}
	return "未配置凭据"
}

// backoff gives 1, 5 minutes — enough for a transient engine hiccup, short
// enough that an operator sees the result in the release detail.
func backoff(attempt int64) time.Duration {
	switch attempt {
	case 1:
		return time.Minute
	case 2:
		return 5 * time.Minute
	}
	return 15 * time.Minute
}

func (s *Service) releaseSiteURL(ctx context.Context, releaseID string) (string, error) {
	row, err := s.DB.One(ctx, "SELECT bundle FROM releases WHERE id=?", releaseID)
	if err != nil || row == nil {
		return "", errors.New("发布包不存在")
	}
	var shape struct {
		Settings struct {
			SiteURL string `json:"siteUrl"`
		} `json:"settings"`
	}
	if err = json.Unmarshal([]byte(row.String("bundle")), &shape); err != nil {
		return "", err
	}
	return shape.Settings.SiteURL, nil
}

// Detail lists the submissions of one release for the admin UI.
func (s *Service) Detail(ctx context.Context, releaseID string) ([]map[string]any, error) {
	rows, err := s.DB.Query(ctx, `SELECT engine,state,attempts,status_code,submitted,message,truncated,urls,updated_at
FROM search_submissions WHERE release_id=? ORDER BY engine`, releaseID)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		count := row.Int("submitted")
		var urls []string
		_ = json.Unmarshal([]byte(row.String("urls")), &urls)
		out = append(out, map[string]any{
			"engine":     row.String("engine"),
			"state":      row.String("state"),
			"attempts":   row.Int("attempts"),
			"statusCode": row.Int("status_code"),
			"submitted":  count,
			"message":    row.String("message"),
			"truncated":  row.Int("truncated") == 1,
			"urlCount":   len(urls),
			"updatedAt":  row.String("updated_at"),
		})
	}
	return out, nil
}

// Retry resets a submission so the next worker pass sends it again. Used by the
// "重试" button after an operator fixes a token or a proxy.
func (s *Service) Retry(ctx context.Context, releaseID, engine string) error {
	if engine != "" && !validEngine(Engine(engine)) {
		return fmt.Errorf("%w: 未知的推送通道", ErrRetryUnavailable)
	}
	query := "UPDATE search_submissions SET state='queued',attempts=0,next_attempt=0,message='已手动重试',updated_at=? WHERE release_id=? AND state IN ('failed','skipped')"
	args := []any{s.now().Format(time.RFC3339), releaseID}
	if engine != "" {
		query += " AND engine=?"
		args = append(args, engine)
	}
	change, err := s.DB.Exec(ctx, query, args...)
	if err != nil {
		return err
	}
	if n, _ := change.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: 没有可重试的推送记录", ErrRetryUnavailable)
	}
	return nil
}

func validEngine(engine Engine) bool {
	for _, known := range Engines {
		if known == engine {
			return true
		}
	}
	return false
}

// CredentialStatus reports which credential files are present, without reading
// their contents into the response.
func (s *Service) CredentialStatus() map[string]bool {
	dir := CredentialDir(s.DataDir)
	creds, err := LoadCredentials(dir)
	if err != nil {
		return map[string]bool{"baidu": false, "indexnow": false, "google": false}
	}
	return map[string]bool{
		"baidu":    creds.BaiduToken != "",
		"indexnow": creds.IndexNow != "",
		"google":   creds.Google != nil,
	}
}
