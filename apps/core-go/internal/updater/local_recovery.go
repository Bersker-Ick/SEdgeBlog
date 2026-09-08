package updater

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type localRecoveryToken struct {
	InstanceID        string `json:"instanceId"`
	Epoch             string `json:"installationEpoch"`
	FailedOperationID string `json:"failedOperationId"`
	Mode              string `json:"mode"`
	Token             string `json:"token"`
	ExpiresAt         string `json:"expiresAt"`
}

func IssueRecoveryToken(store *Store, registration Registration, failed, mode, out string) error {
	if os.Geteuid() != 0 || !validOperationID(failed) || !filepath.IsAbs(out) || !contains([]string{"resume-precommit-recovery", "rollback-compatible-program", "restore-checkpoint"}, mode) {
		return fault("AUTH_STALE")
	}
	token := localRecoveryToken{registration.InstanceID, registration.Epoch, failed, mode, randomToken(), time.Now().Add(30 * time.Minute).UTC().Format(time.RFC3339)}
	raw, err := json.Marshal(token)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	if _, err = file.Write(raw); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	return store.Put("local-recovery-tokens/"+digest([]byte(token.Token))+".json", map[string]any{"expiresAt": token.ExpiresAt, "failedOperationId": failed, "mode": mode})
}
func (e *Engine) LocalRecovery(ctx context.Context, registration Registration, tokenFile, action string, raw json.RawMessage) (any, error) {
	if os.Geteuid() != 0 || !contains([]string{"recovery-plan", "recover"}, action) {
		return nil, fault("AUTH_STALE")
	}
	st, err := os.Lstat(tokenFile)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
		return nil, fault("AUTH_STALE")
	}
	data, err := os.ReadFile(tokenFile)
	if err != nil {
		return nil, err
	}
	var token localRecoveryToken
	if json.Unmarshal(data, &token) != nil || token.InstanceID != registration.InstanceID || token.Epoch != registration.Epoch {
		return nil, fault("AUTH_STALE")
	}
	expires, err := time.Parse(time.RFC3339, token.ExpiresAt)
	if err != nil || time.Now().After(expires) || expires.After(time.Now().Add(30*time.Minute)) {
		return nil, fault("AUTH_STALE")
	}
	var saved struct {
		FailedOperationID string `json:"failedOperationId"`
		Mode              string `json:"mode"`
		ExpiresAt         string `json:"expiresAt"`
	}
	if e.Store.Read("local-recovery-tokens/"+digest([]byte(token.Token))+".json", &saved) != nil || saved.FailedOperationID != token.FailedOperationID || saved.Mode != token.Mode || saved.ExpiresAt != token.ExpiresAt {
		return nil, fault("AUTH_STALE")
	}
	var in struct {
		OperationID       string `json:"operationId"`
		FailedOperationID string `json:"failedOperationId"`
		Mode              string `json:"mode"`
		PlanID            string `json:"recoveryPlanId"`
		Digest            string `json:"digest"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return nil, fault("PLAN_STALE")
	}
	actor, err := LocalActor(ctx, e.Store)
	if err != nil {
		return nil, err
	}
	rt, ok := e.Runtime.(*DockerRuntime)
	if !ok {
		return nil, fault("RECOVERY_REQUIRED")
	}
	localEngine := Engine{Store: e.Store, Feed: e.Feed, Runtime: &localRecoveryRuntime{rt}, Profile: e.Profile, Now: e.Now}
	if action == "recovery-plan" {
		if in.FailedOperationID != token.FailedOperationID || in.Mode != token.Mode {
			return nil, fault("AUTH_STALE")
		}
		return localEngine.RecoveryPlan(ctx, actor, raw)
	}
	p, err := localEngine.actionPlan(in.PlanID, in.Digest, actor)
	if err != nil {
		return nil, err
	}
	var target recoveryInput
	if p.Kind != "recovery" || json.Unmarshal(p.Payload, &target) != nil || target.FailedOperationID != token.FailedOperationID || target.Mode != token.Mode {
		return nil, fault("AUTH_STALE")
	}
	// Persist token-to-operation association; retries reconcile exactly that operation.
	key := "local-recovery-use/" + digest([]byte(token.Token)) + ".json"
	var prior struct {
		OperationID string `json:"operationId"`
		PlanID      string `json:"planId"`
		Digest      string `json:"digest"`
	}
	err = e.Store.Read(key, &prior)
	if err == nil {
		if prior.OperationID != in.OperationID || prior.PlanID != in.PlanID || prior.Digest != in.Digest {
			return nil, fault("AUTH_STALE")
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	} else {
		prior.OperationID = in.OperationID
		prior.PlanID = in.PlanID
		prior.Digest = in.Digest
		data, _ := json.Marshal(prior)
		if err = e.Store.Once(key, data); err != nil {
			return nil, err
		}
	}
	result, err := localEngine.ExecuteAction(ctx, in.OperationID, in.PlanID, in.Digest, actor)
	if err != nil {
		return result, err
	}
	for {
		localEngine.mu.Lock()
		active := localEngine.active
		localEngine.mu.Unlock()
		if active == "" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	return localEngine.Operation(in.OperationID, actor)
}

type localRecoveryRuntime struct{ *DockerRuntime }

func (r *localRecoveryRuntime) Baseline(ctx context.Context) (Baseline, error) {
	b, err := r.DockerRuntime.Baseline(ctx)
	if err == nil {
		return b, nil
	}
	var active Generation
	err = r.Store.Read("active.json", &active)
	return active.Baseline, err
}
func (r *localRecoveryRuntime) Revalidate(ctx context.Context, a updateprotocol.Actor, b Baseline) error {
	current, err := LocalActor(ctx, r.Store)
	if err != nil || !sameAuthority(current, a) {
		return fault("AUTH_STALE")
	}
	var active Generation
	if err = r.Store.Read("active.json", &active); err != nil {
		return err
	}
	if active.Generation != b.Generation {
		return fault("PLAN_STALE")
	}
	return nil
}
func (r *localRecoveryRuntime) Drain(ctx context.Context, id string, a updateprotocol.Actor) error {
	if err := r.DockerRuntime.Drain(ctx, id, a); err == nil {
		return nil
	}
	// An unavailable core is recoverable only when its registered container has
	// stopped and durable tasks have no unfinished or unknown external outcomes.
	running, err := r.command(ctx, "ps", "-q", "--filter", "label=com.docker.compose.project="+r.Registration.Project, "--filter", "label=com.docker.compose.service=core")
	if err != nil || strings.TrimSpace(string(running)) != "" {
		return errors.New("stop the registered core before offline recovery")
	}
	var active Generation
	if err = r.Store.Read("active.json", &active); err != nil {
		return err
	}
	db, err := sql.Open("sqlite3", "file:"+url.PathEscape(active.Database)+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	for _, query := range []string{"SELECT count(*) FROM deployments WHERE state IN ('uploading','verifying','unknown')", "SELECT count(*) FROM asset_jobs WHERE state IN ('processing','uploading','scanning','unknown')", "SELECT count(*) FROM go_executor_tasks WHERE state NOT IN ('accepted','failed','cancelled','released') OR acknowledged=0"} {
		var count int
		if err = db.QueryRowContext(ctx, query).Scan(&count); err != nil || count != 0 {
			return errors.New("unfinished outcomes require reconciliation")
		}
	}
	return nil
}

func WriteGatewayEpoch(path, epoch string) error {
	if path == "" {
		return nil
	}
	gid := 0
	if st, err := os.Stat(path); err == nil {
		if sys, ok := st.Sys().(*syscall.Stat_t); ok {
			gid = int(sys.Gid)
		}
	}
	if err := WritePrivateJSON(path, epoch); err != nil {
		return err
	}
	if err := os.Chown(path, 0, gid); err != nil {
		return err
	}
	return os.Chmod(path, 0640)
}
