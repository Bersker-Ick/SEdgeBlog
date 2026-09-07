package runner_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/runner"
)

// Exercises the actual core HTTP client, durable Go controller, Docker sandbox,
// Node renderer, and checked output download. It never uses the user's database.
func TestActualRenderThroughControllerClient(t *testing.T) {
	if os.Getenv("SEDGE_RUNNER_RENDER_TEST") != "1" {
		t.Skip("set SEDGE_RUNNER_RENDER_TEST=1 after building Dockerfile.executor")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	imageOut, e := exec.CommandContext(ctx, "docker", "image", "inspect", "sedge-executor:migration-v2", "--format={{.Id}}").Output()
	if e != nil {
		t.Fatal("build Dockerfile.executor first", e)
	}
	image := strings.TrimSpace(string(imageOut))
	t.Logf("executor image %s", image)
	res, e := resources.Resolve([]byte("profile: compact"), nil, false)
	if e != nil {
		t.Fatal(e)
	}
	root := t.TempDir()
	token := strings.Repeat("t", 40)
	identity := strings.Repeat("b", 64)
	c, e := runner.Open(runner.Config{Root: filepath.Join(root, "state"), Resources: res, Templates: map[string]runner.Template{"render": {Image: image, ExecutorDigest: identity}}, Tokens: map[string]string{"render-test": token}}, runner.DockerCLI{})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	server := httptest.NewServer(c.Handler())
	defer server.Close()
	client, e := executor.New(executor.Options{URL: server.URL, InstanceID: "render-test", Token: token})
	if e != nil {
		t.Fatal(e)
	}
	if e = client.RegisterEpoch(ctx, "epoch-1", ""); e != nil {
		t.Fatal(e)
	}
	body := []byte(`{"format":"markdown","body":"# 标题\n\n$x^2$\n\n<script>alert(1)</script>","siteUrl":"http://localhost:4321"}`)
	path := filepath.Join(root, "render.json")
	if e = os.WriteFile(path, body, 0600); e != nil {
		t.Fatal(e)
	}
	input := filepath.Join(root, "input.bin")
	if e = executor.CreateInput(input, "render", map[string]string{"render.json": path}); e != nil {
		t.Fatal(e)
	}
	digest, e := client.PutFile(ctx, input)
	if e != nil {
		t.Fatal(e)
	}
	req := runner.Request{SchemaVersion: 2, InstanceID: "render-test", ExecutionEpoch: "epoch-1", JobID: "render-1", Attempt: 1, Fence: 1, Kind: "render", InputDigest: digest, ExecutorDigest: identity, ResourceRevision: res.Revision()}
	record, e := client.Submit(ctx, req)
	if e != nil {
		t.Fatal(e)
	}
	loopCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- c.Run(loopCtx) }()
	defer func() {
		stop()
		if e := <-done; e != nil {
			t.Error(e)
		}
	}()
	for record.State != runner.Succeeded {
		if ctx.Err() != nil {
			t.Fatal("render timeout", record.State, record.ErrorCode)
		}
		if record.State == runner.Failed || record.State == runner.Unknown {
			t.Fatal("render failed", record.State, record.ErrorCode)
		}
		time.Sleep(100 * time.Millisecond)
		record, e = client.Get(ctx, record.Key)
		if e != nil {
			t.Fatal(e)
		}
	}
	output := filepath.Join(root, "output.json")
	if e = client.Output(ctx, *record, output, 16<<20); e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(output)
	if e != nil {
		t.Fatal(e)
	}
	var result struct {
		HTML string `json:"html"`
		TOC  []struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		} `json:"toc"`
		Warnings []string `json:"warnings"`
	}
	if e = json.Unmarshal(b, &result); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(result.HTML, "katex") || !strings.Contains(result.HTML, "标题") || strings.Contains(result.HTML, "<script") || len(result.TOC) != 1 || len(result.Warnings) == 0 {
		t.Fatalf("renderer contract failed: %s", b)
	}
	t.Logf("render checked: %d bytes, %d TOC entry, KaTeX present, script removed", len(b), len(result.TOC))
}

func TestActualWarmRenderReuseAndIdleExpiry(t *testing.T) {
	if os.Getenv("SEDGE_RUNNER_RENDER_TEST") != "1" {
		t.Skip("set SEDGE_RUNNER_RENDER_TEST=1 after building Dockerfile.executor")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	imageOut, e := exec.CommandContext(ctx, "docker", "image", "inspect", "sedge-executor:migration-v2", "--format={{.Id}}").Output()
	if e != nil {
		t.Fatal(e)
	}
	image := strings.TrimSpace(string(imageOut))
	t.Logf("warm image %s", image)
	res, e := resources.Resolve([]byte("profile: balanced\nexecutors:\n  render:\n    idleTtl: 2s\n    minWarm: 0\n"), nil, false)
	if e != nil {
		t.Fatal(e)
	}
	root := t.TempDir()
	token := strings.Repeat("w", 40)
	identity := strings.Repeat("c", 64)
	c, e := runner.Open(runner.Config{Root: filepath.Join(root, "state"), Resources: res, Templates: map[string]runner.Template{"render": {Image: image, ExecutorDigest: identity, WarmProtocol: "render-unix-v1"}}, Tokens: map[string]string{"warm-test": token}}, runner.DockerCLI{})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	server := httptest.NewServer(c.Handler())
	defer server.Close()
	client, e := executor.New(executor.Options{URL: server.URL, InstanceID: "warm-test", Token: token})
	if e != nil {
		t.Fatal(e)
	}
	if e = client.RegisterEpoch(ctx, "epoch-1", ""); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(root, "render.json")
	if e = os.WriteFile(path, []byte(`{"format":"markdown","body":"# 热实例\n\n$x^2$"}`), 0600); e != nil {
		t.Fatal(e)
	}
	input := filepath.Join(root, "input.bin")
	if e = executor.CreateInput(input, "render", map[string]string{"render.json": path}); e != nil {
		t.Fatal(e)
	}
	digest, e := client.PutFile(ctx, input)
	if e != nil {
		t.Fatal(e)
	}
	loopCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- c.Run(loopCtx) }()
	defer func() {
		stop()
		if e := <-done; e != nil {
			t.Error(e)
		}
	}()
	var records []*runner.Record
	for _, job := range []string{"render-1", "render-2"} {
		r, e := client.Submit(ctx, runner.Request{SchemaVersion: 2, InstanceID: "warm-test", ExecutionEpoch: "epoch-1", JobID: job, Attempt: 1, Fence: 1, Kind: "render", InputDigest: digest, ExecutorDigest: identity, ResourceRevision: res.Revision()})
		if e != nil {
			t.Fatal(e)
		}
		for r.State != runner.Succeeded {
			if ctx.Err() != nil {
				t.Fatal("warm render timeout", r.State, r.ErrorCode)
			}
			if r.State == runner.Failed {
				t.Fatal("warm render failed", r.ErrorCode)
			}
			time.Sleep(100 * time.Millisecond)
			r, e = client.Get(ctx, r.Key)
			if e != nil {
				t.Fatal(e)
			}
		}
		records = append(records, r)
	}
	if records[0].WarmSlot == "" || records[0].WarmSlot != records[1].WarmSlot || records[0].Container != records[1].Container {
		t.Fatal("renderer process was not reused")
	}
	if records[0].OutputDigest != records[1].OutputDigest {
		t.Fatal("warm rendering changed output")
	}
	engine := runner.DockerCLI{}
	deadline := time.Now().Add(8 * time.Second)
	for {
		v, e := engine.Inspect(ctx, records[1].Container)
		if e != nil {
			t.Fatal(e)
		}
		if !v.Exists {
			break
		}
		if time.Now().After(deadline) {
			_ = engine.Remove(ctx, records[1].Container)
			t.Fatal("idle warm container not reaped")
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Log("two rendering jobs reused one Node process; idle TTL released its container")
}

func TestActualWarmRenderSoftReload(t *testing.T) {
	if os.Getenv("SEDGE_RUNNER_RENDER_TEST") != "1" {
		t.Skip("set SEDGE_RUNNER_RENDER_TEST=1 after building Dockerfile.executor")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	imageOut, e := exec.CommandContext(ctx, "docker", "image", "inspect", "sedge-executor:migration-v2", "--format={{.Id}}").Output()
	if e != nil {
		t.Fatal(e)
	}
	image := strings.TrimSpace(string(imageOut))
	t.Logf("warm image %s", image)
	res, e := resources.Resolve([]byte("profile: balanced\nexecutors:\n  render:\n    idleTtl: 0s\n    minWarm: 0\n"), nil, false)
	if e != nil {
		t.Fatal(e)
	}
	root := t.TempDir()
	token := strings.Repeat("w", 40)
	identity := strings.Repeat("c", 64)
	c, e := runner.Open(runner.Config{Root: filepath.Join(root, "state"), Resources: res, Templates: map[string]runner.Template{"render": {Image: image, ExecutorDigest: identity, WarmProtocol: "render-unix-v1"}}, Tokens: map[string]string{"warm-test": token}}, runner.DockerCLI{})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	server := httptest.NewServer(c.Handler())
	defer server.Close()
	client, e := executor.New(executor.Options{URL: server.URL, InstanceID: "warm-test", Token: token})
	if e != nil {
		t.Fatal(e)
	}
	if e = client.RegisterEpoch(ctx, "epoch-1", ""); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(root, "render.json")
	if e = os.WriteFile(path, []byte(`{"format":"markdown","body":"# 热实例\n\n$x^2$"}`), 0600); e != nil {
		t.Fatal(e)
	}
	input := filepath.Join(root, "input.bin")
	if e = executor.CreateInput(input, "render", map[string]string{"render.json": path}); e != nil {
		t.Fatal(e)
	}
	digest, e := client.PutFile(ctx, input)
	if e != nil {
		t.Fatal(e)
	}
	loopCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- c.Run(loopCtx) }()
	defer func() {
		stop()
		if e := <-done; e != nil {
			t.Error(e)
		}
	}()
	warm, e := resources.Resolve([]byte("profile: balanced\nexecutors:\n  render:\n    idleTtl: 10s\n    minWarm: 0\n"), nil, false)
	if e != nil {
		t.Fatal(e)
	}
	if e = c.ReloadResources(warm); e != nil {
		t.Fatal(e)
	}
	var records []*runner.Record
	for _, job := range []string{"render-1", "render-2", "render-3"} {
		if job == "render-2" {
			v := warm.Executors["render"]
			v.MaxConcurrent++
			warm.Executors["render"] = v
			if e = c.ReloadResources(warm); e != nil {
				t.Fatal(e)
			}
		}
		if job == "render-3" {
			if e = c.ReloadResources(res); e != nil {
				t.Fatal(e)
			}
		}
		r, e := client.Submit(ctx, runner.Request{SchemaVersion: 2, InstanceID: "warm-test", ExecutionEpoch: "epoch-1", JobID: job, Attempt: 1, Fence: 1, Kind: "render", InputDigest: digest, ExecutorDigest: identity, ResourceRevision: res.Revision()})
		if e != nil {
			t.Fatal(e)
		}
		for r.State != runner.Succeeded {
			if ctx.Err() != nil {
				t.Fatal("warm render timeout", r.State, r.ErrorCode)
			}
			if r.State == runner.Failed {
				t.Fatal("warm render failed", r.ErrorCode)
			}
			time.Sleep(100 * time.Millisecond)
			r, e = client.Get(ctx, r.Key)
			if e != nil {
				t.Fatal(e)
			}
		}
		records = append(records, r)
	}
	if records[0].WarmSlot == "" || records[0].WarmSlot != records[1].WarmSlot || records[0].Container != records[1].Container {
		t.Fatal("renderer process was not reused")
	}
	if records[0].OutputDigest != records[1].OutputDigest {
		t.Fatal("warm rendering changed output")
	}
	if records[2].WarmSlot != "" {
		t.Fatal("disabled warm policy retained process for old queued revision")
	}
	if records[2].OutputDigest != records[0].OutputDigest {
		t.Fatal("soft reload changed render output")
	}
	engine := runner.DockerCLI{}
	deadline := time.Now().Add(8 * time.Second)
	for {
		v, e := engine.Inspect(ctx, records[1].Container)
		if e != nil {
			t.Fatal(e)
		}
		if !v.Exists {
			break
		}
		if time.Now().After(deadline) {
			_ = engine.Remove(ctx, records[1].Container)
			t.Fatal("idle warm container not reaped")
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Log("soft enable and concurrency change reused one Node process; disable reaped it and old revision executed once")
}
