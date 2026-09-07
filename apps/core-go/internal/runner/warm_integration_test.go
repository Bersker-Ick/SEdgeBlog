package runner

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
)

func TestActualWarmMinimumAndControllerRestart(t *testing.T) {
	if os.Getenv("SEDGE_RUNNER_RENDER_TEST") != "1" {
		t.Skip("set SEDGE_RUNNER_RENDER_TEST=1 after building Dockerfile.executor")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "docker", "image", "inspect", "sedge-executor:migration-v2", "--format={{.Id}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	res, err := resources.Resolve([]byte("profile: balanced\nexecutors:\n  render:\n    minWarm: 1\n    idleTtl: 500ms\n"), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Root: t.TempDir(), Resources: res, Tokens: map[string]string{"warm-restart": strings.Repeat("w", 40)}, Templates: map[string]Template{"render": {Image: strings.TrimSpace(string(output)), ExecutorDigest: strings.Repeat("a", 64), WarmProtocol: "render-unix-v1"}}}
	engine := DockerCLI{}
	c, err := Open(cfg, engine)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.RegisterEpoch("warm-restart", "epoch-1", ""); err != nil {
		t.Fatal(err)
	}
	stop := startLoop(t, c)
	defer func() {
		stop()
		c.mu.Lock()
		var names []string
		for _, w := range c.warm {
			names = append(names, w.Container)
		}
		c.mu.Unlock()
		for _, name := range names {
			_ = engine.Remove(context.Background(), name)
		}
		_ = c.Close()
	}()
	idle := func() WarmRecord {
		t.Helper()
		for ctx.Err() == nil {
			c.mu.Lock()
			for _, w := range c.warm {
				if w.State == "idle" {
					c.mu.Unlock()
					return w
				}
			}
			c.mu.Unlock()
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal("warm minimum never ready")
		return WarmRecord{}
	}
	first := idle()
	time.Sleep(1500 * time.Millisecond)
	current := idle()
	if first.ID != current.ID {
		t.Fatal("minimum instance expired with idle TTL")
	}
	stop()
	stop = func() {}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	c, err = Open(cfg, engine)
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	state := c.warm[first.ID].State
	c.mu.Unlock()
	if state != "creating" {
		t.Fatal("restart skipped warm readiness reconciliation", state)
	}
	stop = startLoop(t, c)
	recovered := idle()
	if recovered.ID != first.ID {
		t.Fatal("controller restart replaced healthy warm instance")
	}
	t.Log("minWarm retained one renderer after TTL and controller restart recovered the same container")
}
