package storage

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func ProbeBytes() []byte {
	v, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAIAAAACCAIAAAD91JpzAAAACXBIWXMAAAPoAAAD6AG1e1JrAAAAEklEQVQImWPQiFqlEbWKAUIBAB7WBLFk2KfyAAAAAElFTkSuQmCC")
	return v
}
func (s *Service) Probe(ctx context.Context, p *security.Principal, id string, raw any) (map[string]any, error) {
	var input struct {
		OperationID string `json:"operationId"`
		Mode        string `json:"mode"`
	}
	o, e := parse("StorageProbeInputSchema", raw, &input)
	if e != nil {
		return nil, e
	}
	if e = s.authorize(ctx, p, "storage.manage"); e != nil {
		return nil, e
	}
	selected, e := s.Select(ctx, p, id, "", true)
	if e != nil {
		return nil, e
	}
	if selected.Driver == "local-bundle" {
		return map[string]any{"ok": true, "message": "本地素材随站点发布，无需连接远端存储"}, nil
	}
	// The resident control plane only transmits the fixed tiny probe. One
	// operation runs at a time and every check has a bounded overall deadline.
	select {
	case s.probeSlots <- struct{}{}:
		defer func() { <-s.probeSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
		return nil, fail(429, "STORAGE_PROBE_BUSY", "已有存储检查正在进行，请稍后重试")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	requestHash, e := cryptox.LegacyJSONHash([]any{id, o})
	if e != nil {
		return nil, e
	}
	var record database.Row
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		if e := s.authorize(ctx, p, "storage.manage"); e != nil {
			return e
		}
		prior, e := s.DB.One(ctx, "SELECT * FROM storage_policy_probes WHERE actor_id=? AND operation_id=?", p.AccountID, input.OperationID)
		if e != nil {
			return e
		}
		if prior != nil {
			if prior.String("request_hash") != requestHash {
				return fail(409, "OPERATION_CONFLICT", "操作编号已用于不同请求")
			}
			var b Binding
			if e = json.Unmarshal([]byte(prior.String("binding")), &b); e != nil {
				return e
			}
			if e = s.AuthorizeBinding(ctx, p, b, "", true); e != nil {
				return e
			}
			if prior.String("state") == "completed" {
				record = prior
				return nil
			}
			if prior.Int("lease_until") > s.options.Now().UnixMilli() {
				return fail(409, "STORAGE_PROBE_RUNNING", "此检查仍在进行，请稍后查看")
			}
		} else {
			config, e := s.Config(ctx, selected)
			if e != nil {
				return e
			}
			probe, e := database.NewID()
			if e != nil {
				return e
			}
			key := config.Prefix + "/.sedge-probes/" + probe + ".png"
			bytes := ProbeBytes()
			digest := sha256.Sum256(bytes)
			expected := Object{"storage-probe:" + p.AccountID + ":" + input.OperationID, hex.EncodeToString(digest[:]), int64(len(bytes)), "image/png"}
			fingerprint, e := s.CredentialFingerprint(ctx, config.CredentialRef)
			if e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, "INSERT INTO storage_policy_probes(actor_id,operation_id,request_hash,binding,object_key,expected,state,credential_fingerprint) VALUES(?,?,?,?,?,?,?,?)", p.AccountID, input.OperationID, requestHash, jsonText(selected), key, jsonText(expected), "reserved", fingerprint); e != nil {
				return e
			}
		}
		if _, e = s.DB.Exec(ctx, "UPDATE storage_policy_probes SET lease_until=? WHERE actor_id=? AND operation_id=?", s.options.Now().UnixMilli()+180000, p.AccountID, input.OperationID); e != nil {
			return e
		}
		record, e = s.DB.One(ctx, "SELECT * FROM storage_policy_probes WHERE actor_id=? AND operation_id=?", p.AccountID, input.OperationID)
		return e
	})
	if e != nil {
		return nil, e
	}
	var binding Binding
	var expected Object
	if e = json.Unmarshal([]byte(record.String("binding")), &binding); e != nil {
		return nil, e
	}
	if e = json.Unmarshal([]byte(record.String("expected")), &expected); e != nil {
		return nil, e
	}
	if record.String("state") == "completed" {
		config, e := s.Config(ctx, selected)
		if e != nil {
			return nil, e
		}
		fingerprint, e := s.CredentialFingerprint(ctx, config.CredentialRef)
		if e != nil {
			return nil, e
		}
		if binding.PolicyRevision != selected.PolicyRevision || fingerprint != record.String("credential_fingerprint") {
			return map[string]any{"ok": false, "message": "存储配置或凭据已更新，请开始新的检查"}, nil
		}
		var result map[string]any
		e = json.Unmarshal([]byte(record.String("result")), &result)
		return result, e
	}
	storage, e := s.Adapter(ctx, binding, true)
	if e != nil {
		_, _ = s.DB.Exec(ctx, "UPDATE storage_policy_probes SET lease_until=0 WHERE actor_id=? AND operation_id=?", p.AccountID, input.OperationID)
		return nil, e
	}
	reauthorize := func() error {
		if e := s.authorize(ctx, p, "storage.manage"); e != nil {
			return e
		}
		return s.AuthorizeBinding(ctx, p, binding, "", true)
	}
	checkpoint := json.RawMessage(record.String("checkpoint"))
	save := func(cp Checkpoint) error {
		if e := reauthorize(); e != nil {
			return e
		}
		checkpoint = json.RawMessage(jsonText(cp))
		_, e := s.DB.Exec(ctx, "UPDATE storage_policy_probes SET checkpoint=?,lease_until=? WHERE actor_id=? AND operation_id=?", string(checkpoint), s.options.Now().UnixMilli()+180000, p.AccountID, input.OperationID)
		return e
	}
	message := "存储读取检查通过"
	if input.Mode == "write" {
		message = "探针上传、内容核对与交付检查通过，探针已清理"
	}
	result := map[string]any{"ok": true, "message": message}
	cleanup := record.String("state") == "cleanup"
	key := record.String("object_key")
	operationErr := func() error {
		if e := reauthorize(); e != nil {
			return e
		}
		if e := storage.Check(ctx); e != nil {
			return e
		}
		if input.Mode != "write" || cleanup {
			return nil
		}
		tmp, e := os.MkdirTemp("", "sedge-storage-probe-")
		if e != nil {
			return e
		}
		defer os.RemoveAll(tmp)
		path := filepath.Join(tmp, "probe.png")
		if e = os.WriteFile(path, ProbeBytes(), 0600); e != nil {
			return e
		}
		exists, e := storage.Inspect(ctx, key, expected)
		if e != nil {
			return e
		}
		if !exists {
			if e = reauthorize(); e != nil {
				return e
			}
			if e = storage.Write(ctx, key, path, expected, checkpoint, save); e != nil {
				return e
			}
		}
		if e = reauthorize(); e != nil {
			return e
		}
		exists, e = storage.Inspect(ctx, key, expected)
		if e != nil {
			return e
		}
		if !exists {
			return errors.New("probe unconfirmed")
		}
		cleanup = true
		if binding.Driver == "s3" {
			if e = reauthorize(); e != nil {
				return e
			}
			if e = storage.AbortOwnedUpload(ctx, key, expected, checkpoint); e != nil {
				return e
			}
			if e = reauthorize(); e != nil {
				return e
			}
			e = storage.Write(ctx, key, path, expected, nil, save)
			var conflict *WriteConflict
			if !errors.As(e, &conflict) {
				return errors.New("condition write unsupported")
			}
			exists, e = storage.Inspect(ctx, key, expected)
			if e != nil {
				return e
			}
			if !exists {
				return errors.New("probe changed")
			}
		}
		return storage.VerifyDelivery(ctx, storage.PublicURL+"/"+key, expected, false)
	}()
	if operationErr != nil {
		result = map[string]any{"ok": false, "message": "检查未通过，请核对存储权限、媒体域名和响应设置后重试"}
		cleanup = input.Mode == "write"
	}
	if cleanup {
		if _, e = s.DB.Exec(ctx, "UPDATE storage_policy_probes SET state='cleanup',result=? WHERE actor_id=? AND operation_id=?", jsonText(result), p.AccountID, input.OperationID); e != nil {
			return nil, e
		}
		cleanupErr := func() error {
			if e := reauthorize(); e != nil {
				return e
			}
			if e := storage.RemoveOwned(ctx, key, expected); e != nil {
				return e
			}
			if e := reauthorize(); e != nil {
				return e
			}
			return storage.AbortOwnedUpload(ctx, key, expected, checkpoint)
		}()
		if cleanupErr != nil {
			_, e = s.DB.Exec(ctx, "UPDATE storage_policy_probes SET lease_until=0 WHERE actor_id=? AND operation_id=?", p.AccountID, input.OperationID)
			return map[string]any{"ok": false, "message": "探针清理尚未完成，请使用相同操作重试核对", "retrySameOperation": true}, e
		}
		if record.String("state") == "cleanup" && record.String("result") != "" {
			if e = json.Unmarshal([]byte(record.String("result")), &result); e != nil {
				return nil, e
			}
		}
	}
	if e = reauthorize(); e != nil {
		return nil, e
	}
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		if e := s.authorize(ctx, p, "storage.manage"); e != nil {
			return e
		}
		if input.Mode == "write" && result["ok"] == true {
			if e := s.RecordWriteCapability(ctx, binding, record.String("credential_fingerprint")); e != nil {
				result = map[string]any{"ok": false, "message": "凭据已更新，请重新完成写入测试"}
			}
		}
		_, e := s.DB.Exec(ctx, "UPDATE storage_policy_probes SET state='completed',result=?,lease_until=0 WHERE actor_id=? AND operation_id=?", jsonText(result), p.AccountID, input.OperationID)
		return e
	})
	return result, e
}
