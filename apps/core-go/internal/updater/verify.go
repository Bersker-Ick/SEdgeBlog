package updater

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"strings"
	"time"
)

func (e *Engine) VerifyOperation(ctx context.Context, id string, a updateprotocol.Actor) (any, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	o, err := e.Operation(id, a)
	if err != nil {
		return nil, err
	}
	var active Generation
	if err = e.Store.Read("active.json", &active); err != nil {
		return nil, err
	}
	target := o.Candidate
	if o.Phase == "rolled_back" || o.Phase == "blocked" {
		target = o.Previous
	}
	checks := []Check{}
	verified := false
	if target.Generation == "" || active.Generation != target.Generation {
		checks = append(checks, Check{"generation", "当前版本", "blocked", "此回执对应的运行世代已不再活动"})
	} else {
		bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if runtime, ok := e.Runtime.(interface {
			VerifyOnline(context.Context, Generation) error
		}); ok {
			err = runtime.VerifyOnline(bounded, active)
		} else {
			err = e.Runtime.Verify(bounded, active)
		}
		if err == nil {
			checks = append(checks, Check{"runtime", "当前运行检查", "ok", "当前版本、镜像和数据库世代检查通过"})
			verified = true
		} else {
			checks = append(checks, Check{"runtime", "当前运行检查", "blocked", "当前运行检查未通过，请查看维护记录"})
		}
	}
	return map[string]any{"operation": o, "verified": verified, "checks": checks, "observedAt": e.now()}, nil
}
func (d *DockerRuntime) VerifyOnline(ctx context.Context, g Generation) error {
	running, err := d.command(ctx, "ps", "-q", "--filter", "label=com.docker.compose.project="+d.Registration.Project)
	if err != nil || len(strings.Fields(string(running))) != 2 {
		return errors.New("managed services are not running")
	}
	if err = d.Verify(ctx, g); err != nil {
		return err
	}
	b, err := d.Baseline(ctx)
	if err != nil {
		return err
	}
	if b.Version != g.Version || b.Generation != g.Generation || b.SchemaFingerprint != g.SchemaFingerprint {
		return errors.New("live baseline differs from operation")
	}
	output, err := d.command(ctx, "run", "--rm", "--network=none", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--read-only", "--tmpfs=/tmp:rw,nosuid,nodev,noexec,size=64m", g.Images["executor"], "--describe")
	if err != nil {
		return err
	}
	var runtime struct {
		RuntimeDigest string `json:"runtimeDigest"`
	}
	if json.Unmarshal(output, &runtime) != nil || runtime.RuntimeDigest == "" || runtime.RuntimeDigest != b.RuntimeDigest {
		return errors.New("executor runtime identity differs from running core")
	}
	return nil
}
