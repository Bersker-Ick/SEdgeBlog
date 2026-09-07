package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
)

// Explicit opt-in creates only a fresh image and owned test containers. The base
// must already be local; this test does not pull or change an existing image.
func TestDockerBinaryExecutionAndRestart(t *testing.T) {
	if os.Getenv("SEDGE_RUNNER_DOCKER_TEST") != "1" {
		t.Skip("set SEDGE_RUNNER_DOCKER_TEST=1 with an existing Node image")
	}
	base := os.Getenv("SEDGE_RUNNER_TEST_BASE")
	if base == "" {
		t.Fatal("SEDGE_RUNNER_TEST_BASE is required")
	}
	if !strings.Contains(base, "sedgeblog") || strings.ContainsAny(base, "\n\r \t") {
		t.Fatal("use an existing sedgeblog Node test base")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if out, e := exec.CommandContext(ctx, "docker", "image", "inspect", base).CombinedOutput(); e != nil {
		t.Fatalf("base unavailable: %v %s", e, out)
	}
	script := `const {createHash}=require('node:crypto'); const chunks=[]; process.stdin.on('data',c=>chunks.push(c)); process.stdin.on('end',()=>{const b=Buffer.concat(chunks); setTimeout(()=>{process.stdout.write(JSON.stringify({schemaVersion:2,size:b.length,sha256:createHash('sha256').update(b).digest('hex')})+'\n');process.stdout.write(b)},500)});`
	entry, _ := json.Marshal([]string{"node", "-e", script})
	dockerfile := "FROM " + base + "\nENTRYPOINT " + string(entry) + "\n"
	build := exec.CommandContext(ctx, "docker", "build", "--pull=false", "--network=none", "-q", "-")
	build.Stdin = strings.NewReader(dockerfile)
	var stderr bytes.Buffer
	build.Stderr = &stderr
	out, e := build.Output()
	if e != nil {
		t.Fatalf("fixture image build: %v %s", e, stderr.String())
	}
	image := strings.TrimSpace(string(out))
	if !imagePattern.MatchString(image) {
		t.Fatalf("unexpected image ID %q", image)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "image", "rm", image).Run() })
	for _, restart := range []bool{false, true} {
		name := "normal"
		if restart {
			name = "adopt"
		}
		t.Run(name, func(t *testing.T) {
			res, e := resources.Resolve([]byte("profile: compact"), nil, false)
			if e != nil {
				t.Fatal(e)
			}
			cfg := Config{Root: t.TempDir(), Resources: res, Templates: map[string]Template{"build": {Image: image, ExecutorDigest: strings.Repeat("b", 64)}}}
			engine := DockerCLI{}
			c, e := Open(cfg, engine)
			if e != nil {
				t.Fatal(e)
			}
			defer c.Close()
			if e = c.RegisterEpoch("site-a", "epoch-1", ""); e != nil {
				t.Fatal(e)
			}
			body := make([]byte, 4096)
			for i := range body {
				body[i] = byte(i)
			}
			req := request(t, c, body)
			r, e := c.Submit(req)
			if e != nil {
				t.Fatal(e)
			}
			t.Cleanup(func() {
				if t.Failed() {
					out, _ := exec.Command("docker", "inspect", "--format={{json .State}}", r.Container).CombinedOutput()
					t.Logf("fixture container state: %s", out)
				}
				_ = c.removeOwned(context.Background(), r)
			})
			if restart {
				if e = engine.Create(ctx, r); e != nil {
					t.Fatal(e)
				}
				now := time.Now().UTC()
				r.State = Running
				r.StartedAt = &now
				c.mu.Lock()
				e = c.saveLocked(r)
				c.mu.Unlock()
				if e != nil {
					t.Fatal(e)
				}
				started := make(chan error, 1)
				go func() { started <- engine.Start(ctx, r, bytes.NewReader(body), io.Discard) }()
				deadline := time.Now().Add(5 * time.Second)
				for {
					v, e := engine.Inspect(ctx, r.Container)
					if e != nil {
						t.Fatal(e)
					}
					if v.Status == "running" || v.Status == "exited" {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("container not started")
					}
					time.Sleep(10 * time.Millisecond)
				}
				if e = c.Close(); e != nil {
					t.Fatal(e)
				}
				next, e := Open(cfg, engine)
				if e != nil {
					t.Fatal(e)
				}
				c = next
				defer c.Close()
				defer func() {
					if e := <-started; e != nil {
						t.Error(e)
					}
				}()
			}
			stop := startLoop(t, c)
			defer stop()
			r = awaitState(t, c, r.Key, Succeeded)
			f, _, e := c.Output("site-a", r.Key)
			if e != nil {
				t.Fatal(e)
			}
			got, e := io.ReadAll(f)
			f.Close()
			if e != nil || !bytes.Equal(got, body) {
				t.Fatal("Docker output did not preserve all binary bytes", e)
			}
			if r.OutputDigest != hashBytes(body) {
				t.Fatal("wrong execution digest")
			}
		})
	}
}
