// Package builder implements the Windows local builder channel: paired devices,
// device tokens, build task leases and artifact upload verification. The core
// never trusts a client artifact; every upload is revalidated here.
package builder

import (
	"context"
	"crypto/rand"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

const (
	DevicePending = "pending"
	DeviceActive  = "active"
	DeviceRevoked = "revoked"

	// pairingAlphabet omits characters which are easy to confuse when an
	// administrator reads a code aloud or types it on another machine.
	pairingAlphabet = "23456789ABCDEFGHJKMNPQRSTVWXYZ"
	stampLayout     = "2006-01-02T15:04:05.000Z"

	// RuntimeNodeVersion is the Node version the frozen theme build contract
	// pins. It is part of the runtime digest identity, not the executor image.
	RuntimeNodeVersion = "24.20.0"
)

// Service owns the builder state machine. It is safe for concurrent use.
type Service struct {
	DB                *database.Store
	DataDir           string
	ServerCommit      string
	ServerNodeVersion string
	RuntimeDigest     string

	PairingTTL   time.Duration
	Lease        time.Duration
	MaxLease     time.Duration
	OnlineWindow time.Duration

	// ValidateArtifact is wired to build.ValidateDeviceArtifact. Keeping it a
	// callback avoids an import cycle between builder and build.
	ValidateArtifact func(releaseID string, bundleJSON []byte, directory string) error

	limitMu sync.Mutex
	limits  map[string]*window
}

type window struct {
	start time.Time
	count int
}

type PairInput struct {
	Code                 string `json:"code"`
	Name                 string `json:"name"`
	Commit               string `json:"commit"`
	NodeVersion          string `json:"nodeVersion"`
	Platform             string `json:"platform"`
	Arch                 string `json:"arch"`
	RuntimeDigest        string `json:"runtimeDigest"`
	SourceManifestSHA256 string `json:"sourceManifestSha256"`
}

type PairResult struct {
	DeviceID          string `json:"deviceId"`
	Token             string `json:"token"`
	ServerCommit      string `json:"serverCommit"`
	ServerNodeVersion string `json:"serverNodeVersion"`
}

type HeartbeatInput struct {
	Commit        string `json:"commit"`
	RuntimeDigest string `json:"runtimeDigest"`
	Busy          bool   `json:"busy"`
}

type HeartbeatResult struct {
	State        string `json:"state"`
	PendingTasks int64  `json:"pendingTasks"`
	ServerTime   string `json:"serverTime"`
	ServerCommit string `json:"serverCommit"`
}

type DeviceView struct {
	ID                  string       `json:"id"`
	Name                string       `json:"name"`
	Commit              string       `json:"commit"`
	Platform            string       `json:"platform"`
	Arch                string       `json:"arch"`
	NodeVersion         string       `json:"nodeVersion"`
	RuntimeDigestPrefix string       `json:"runtimeDigestPrefix"`
	SourcePrefix        string       `json:"sourceManifestPrefix"`
	Status              string       `json:"status"`
	LastSeenAt          string       `json:"lastSeenAt"`
	CurrentTask         *TaskSummary `json:"currentTask"`
	CreatedAt           string       `json:"createdAt"`
}

type TaskSummary struct {
	ID        string `json:"id"`
	ReleaseID string `json:"releaseId"`
	State     string `json:"state"`
}

func stamp(t time.Time) string { return t.UTC().Format(stampLayout) }

func (s *Service) pairingTTL() time.Duration {
	if s.PairingTTL <= 0 {
		return 10 * time.Minute
	}
	return s.PairingTTL
}

func (s *Service) onlineWindow() time.Duration {
	if s.OnlineWindow <= 0 {
		return 90 * time.Second
	}
	return s.OnlineWindow
}

// Allow applies a fixed one-minute window per key. It is intentionally simple:
// the builder endpoints have one device owner, and a lost counter only means a
// client is retried sooner, never that work is duplicated.
func (s *Service) Allow(key string, perMinute int) bool {
	if perMinute <= 0 {
		return true
	}
	now := time.Now()
	s.limitMu.Lock()
	defer s.limitMu.Unlock()
	if s.limits == nil {
		s.limits = map[string]*window{}
	}
	w := s.limits[key]
	if w == nil || now.Sub(w.start) >= time.Minute {
		if len(s.limits) > 1024 {
			s.limits = map[string]*window{}
		}
		s.limits[key] = &window{start: now, count: 1}
		return true
	}
	if w.count >= perMinute {
		return false
	}
	w.count++
	return true
}

func randomCode(length int) (string, error) {
	out := make([]byte, length)
	limit := big.NewInt(int64(len(pairingAlphabet)))
	for i := range out {
		n, e := rand.Int(rand.Reader, limit)
		if e != nil {
			return "", e
		}
		out[i] = pairingAlphabet[n.Int64()]
	}
	return string(out), nil
}

// CreatePairingCode creates a pending device row which holds only the code
// hash. Pairing fills the identity and activates it; until then the row is
// invisible to the device list.
func (s *Service) CreatePairingCode(ctx context.Context, actorID string) (string, string, error) {
	code, e := randomCode(32)
	if e != nil {
		return "", "", e
	}
	id, e := database.NewID()
	if e != nil {
		return "", "", e
	}
	now := time.Now().UTC()
	expires := now.Add(s.pairingTTL())
	if _, e = s.DB.Exec(ctx, `INSERT INTO builder_devices(id,name,token_sha256,code_sha256,code_expires_at,created_by,source_commit,node_version,platform,arch,runtime_digest,source_manifest_sha256,state,created_at,last_seen_at,revoked_at)
VALUES(?,?,NULL,?,?,?,'','','','','','',?,?,NULL,NULL)`, id, "", cryptox.SHA256(code), stamp(expires), actorID, DevicePending, stamp(now)); e != nil {
		return "", "", e
	}
	if e = s.audit(ctx, actorID, "builder.pairing_code", id); e != nil {
		return "", "", e
	}
	return code, stamp(expires), nil
}

// Pair consumes a one-time code. The conditional UPDATE is the concurrency
// guard: two devices racing on the same code produce exactly one active row.
func (s *Service) Pair(ctx context.Context, in PairInput) (PairResult, error) {
	if len(in.Code) != 32 {
		return PairResult{}, apierr.New(400, "VALIDATION", "配对码格式无效")
	}
	token, e := cryptox.RandomToken(32)
	if e != nil {
		return PairResult{}, e
	}
	now := time.Now().UTC()
	result := PairResult{Token: token, ServerCommit: s.ServerCommit, ServerNodeVersion: s.ServerNodeVersion}
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		row, e := s.DB.One(ctx, "SELECT id,created_by FROM builder_devices WHERE code_sha256=? AND state=? AND code_expires_at>?", cryptox.SHA256(in.Code), DevicePending, stamp(now))
		if e != nil {
			return e
		}
		if row == nil {
			return apierr.New(401, "BUILDER_PAIRING_CODE_INVALID", "配对码无效、已使用或已过期")
		}
		updated, e := s.DB.Exec(ctx, `UPDATE builder_devices SET name=?,token_sha256=?,code_sha256=NULL,code_expires_at=NULL,source_commit=?,node_version=?,platform=?,arch=?,runtime_digest=?,source_manifest_sha256=?,state=?,last_seen_at=? WHERE id=? AND state=?`,
			strings.TrimSpace(in.Name), cryptox.SHA256(token), in.Commit, in.NodeVersion, in.Platform, in.Arch, in.RuntimeDigest, in.SourceManifestSHA256, DeviceActive, stamp(now), row.String("id"), DevicePending)
		if e != nil {
			return e
		}
		if n, e := updated.RowsAffected(); e != nil || n != 1 {
			return apierr.New(401, "BUILDER_PAIRING_CODE_INVALID", "配对码无效、已使用或已过期")
		}
		result.DeviceID = row.String("id")
		return s.audit(ctx, row.String("created_by"), "builder.pair", result.DeviceID)
	})
	if e != nil {
		return PairResult{}, e
	}
	return result, nil
}

// Device resolves a bearer token to an active device row. Revocation takes
// effect on the next request because the row state is read every time.
func (s *Service) Device(ctx context.Context, token string) (database.Row, error) {
	if len(token) < 20 || len(token) > 128 {
		return nil, apierr.New(401, "BUILDER_TOKEN_INVALID", "设备令牌无效或已撤销")
	}
	row, e := s.DB.One(ctx, "SELECT * FROM builder_devices WHERE token_sha256=?", cryptox.SHA256(token))
	if e != nil {
		return nil, e
	}
	if row == nil || row.String("state") != DeviceActive {
		return nil, apierr.New(401, "BUILDER_TOKEN_INVALID", "设备令牌无效或已撤销")
	}
	return row, nil
}

// Drifted reports whether the device identity still matches this core. A
// drifted device is never dispatched work.
func (s *Service) Drifted(row database.Row) bool {
	return row.String("source_commit") != s.ServerCommit || row.String("runtime_digest") != s.RuntimeDigest
}

func (s *Service) Heartbeat(ctx context.Context, row database.Row, in HeartbeatInput) (HeartbeatResult, error) {
	now := time.Now().UTC()
	if _, e := s.DB.Exec(ctx, "UPDATE builder_devices SET last_seen_at=? WHERE id=?", stamp(now), row.String("id")); e != nil {
		return HeartbeatResult{}, e
	}
	pending, e := s.DB.One(ctx, "SELECT count(*) n FROM builder_tasks WHERE state='queued'")
	if e != nil {
		return HeartbeatResult{}, e
	}
	state := "online"
	if s.Drifted(row) {
		state = "drifted"
	}
	return HeartbeatResult{State: state, PendingTasks: pending.Int("n"), ServerTime: stamp(now), ServerCommit: s.ServerCommit}, nil
}

// Available reports whether at least one paired device is online and its
// commit/runtime digest still matches this core.
func (s *Service) Available(ctx context.Context) (bool, error) {
	rows, e := s.DB.Query(ctx, "SELECT * FROM builder_devices WHERE state=?", DeviceActive)
	if e != nil {
		return false, e
	}
	now := time.Now().UTC()
	for _, row := range rows {
		if !s.Drifted(row) && s.status(row, now) == "online" {
			return true, nil
		}
	}
	return false, nil
}

// Devices lists paired devices. Pending pairing codes are not devices yet.
func (s *Service) Devices(ctx context.Context) ([]DeviceView, error) {
	rows, e := s.DB.Query(ctx, `SELECT * FROM builder_devices WHERE state IN (?,?) ORDER BY created_at DESC`, DeviceActive, DeviceRevoked)
	if e != nil {
		return nil, e
	}
	now := time.Now().UTC()
	out := make([]DeviceView, 0, len(rows))
	for _, row := range rows {
		view := DeviceView{
			ID:                  row.String("id"),
			Name:                row.String("name"),
			Commit:              row.String("source_commit"),
			Platform:            row.String("platform"),
			Arch:                row.String("arch"),
			NodeVersion:         row.String("node_version"),
			RuntimeDigestPrefix: prefix(row.String("runtime_digest")),
			SourcePrefix:        prefix(row.String("source_manifest_sha256")),
			LastSeenAt:          row.String("last_seen_at"),
			CreatedAt:           row.String("created_at"),
			Status:              s.status(row, now),
		}
		out = append(out, view)
	}
	return out, nil
}

func prefix(value string) string {
	if len(value) > 8 {
		return value[:8]
	}
	return value
}

func (s *Service) status(row database.Row, now time.Time) string {
	if row.String("state") == DeviceRevoked {
		return "revoked"
	}
	if s.Drifted(row) {
		return "drifted"
	}
	seen, e := time.Parse(time.RFC3339Nano, row.String("last_seen_at"))
	if e != nil || now.Sub(seen) > s.onlineWindow() {
		return "offline"
	}
	return "online"
}

// Revoke disconnects a device immediately. Cancelling its in-flight task is
// part of the task queue (P2); the row state alone already stops dispatch.
func (s *Service) Revoke(ctx context.Context, actorID, id string) error {
	now := stamp(time.Now().UTC())
	var changed bool
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		row, e := s.DB.One(ctx, "SELECT state FROM builder_devices WHERE id=?", id)
		if e != nil {
			return e
		}
		if row == nil || row.String("state") == DevicePending {
			return apierr.New(404, "BUILDER_DEVICE_NOT_FOUND", "设备不存在")
		}
		if row.String("state") == DeviceRevoked {
			return nil
		}
		result, e := s.DB.Exec(ctx, "UPDATE builder_devices SET state=?,revoked_at=?,last_seen_at=NULL WHERE id=? AND state=?", DeviceRevoked, now, id, DeviceActive)
		if e != nil {
			return e
		}
		if n, e := result.RowsAffected(); e != nil {
			return e
		} else if n == 0 {
			return apierr.New(409, "BUILDER_DEVICE_CHANGED", "设备状态已改变，请刷新后重试")
		}
		changed = true
		return s.audit(ctx, actorID, "builder.revoke", id)
	})
	if e != nil {
		return e
	}
	if changed {
		if _, e = s.DB.Exec(ctx, "UPDATE builder_tasks SET state='cancelled',device_id=NULL,lease_expires_at=NULL,updated_at=? WHERE device_id=? AND state IN ('claimed','uploaded')", now, id); e != nil {
			return e
		}
	}
	return nil
}

func (s *Service) audit(ctx context.Context, account, event, subject string) error {
	if account == "" {
		return nil
	}
	id, e := database.NewID()
	if e != nil {
		return e
	}
	_, e = s.DB.Exec(ctx, "INSERT INTO security_events VALUES(?,?,?,?,?,?,?,NULL)", id, account, event, database.Now(), "", "", "success")
	return e
}
