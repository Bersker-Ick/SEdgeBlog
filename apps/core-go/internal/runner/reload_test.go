package runner

import (
	"context"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func resourceCopy(t *testing.T, c resources.Config) resources.Config {
	t.Helper()
	raw, e := json.Marshal(c)
	if e != nil {
		t.Fatal(e)
	}
	var out resources.Config
	if e = json.Unmarshal(raw, &out); e != nil {
		t.Fatal(e)
	}
	return out
}
func TestSoftReloadPreservesAttemptsAcrossRestart(t *testing.T) {
	c, engine, cfg := setup(t)
	req := request(t, c, []byte("frozen before reload"))
	old, e := c.Submit(req)
	if e != nil {
		t.Fatal(e)
	}
	next := resourceCopy(t, cfg.Resources)
	limit := next.Executors["build"]
	limit.MaxConcurrent = 2
	next.Executors["build"] = limit
	if e = c.ReloadResources(next); e != nil {
		t.Fatal(e)
	}
	if c.ResourceRevision() != next.Revision() {
		t.Fatal("new revision not exposed")
	}
	pending := req
	pending.JobID = "pending-before-reload"
	pendingRecord, e := c.Submit(pending)
	if e != nil || pendingRecord.Limits != old.Limits {
		t.Fatal("pre-reload queue rejected or rewritten", pendingRecord, e)
	}
	current := req
	current.JobID = "after-reload"
	current.ResourceRevision = next.Revision()
	currentRecord, e := c.Submit(current)
	if e != nil || currentRecord.Limits.MaxConcurrent != 2 {
		t.Fatal("new policy not frozen", currentRecord, e)
	}
	existing, e := c.Get(req.InstanceID, old.Key)
	if e != nil || existing.Request != old.Request || existing.Limits != old.Limits {
		t.Fatal("accepted task changed", existing, e)
	}
	current.JobID = "forged"
	current.ResourceRevision = strings.Repeat("f", 64)
	if _, e = c.Submit(current); e == nil {
		t.Fatal("unknown policy admitted")
	}
	r := httptest.NewRequest("GET", "/v2/runtime", nil)
	r.Header.Set("Authorization", "Bearer "+cfg.Tokens["site-a"])
	r.Header.Set("X-Sedge-Instance", "site-a")
	w := httptest.NewRecorder()
	c.Handler().ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"compatibleResourceRevisions"`) || !strings.Contains(w.Body.String(), cfg.Resources.Revision()) {
		t.Fatal("handshake lost compatible revision", w.Code, w.Body.String())
	}
	if e = c.Close(); e != nil {
		t.Fatal(e)
	}
	cfg.Resources = next
	c, e = Open(cfg, engine)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	pending.JobID = "arrives-after-restart"
	restored, e := c.Submit(pending)
	if e != nil || restored.Limits != old.Limits {
		t.Fatal("soft history not restored", restored, e)
	}
}
func TestSoftReloadRejectsHardChangesAndBoundsHistory(t *testing.T) {
	c, _, cfg := setup(t)
	for _, field := range []string{"memory", "cpu", "timeout", "workBytes", "database", "warmMinimum", "template-kind"} {
		t.Run(field, func(t *testing.T) {
			next := resourceCopy(t, cfg.Resources)
			build := next.Executors["build"]
			switch field {
			case "memory":
				build.Memory -= resources.MiB
			case "cpu":
				build.CPU -= 0.01
			case "timeout":
				build.Timeout += resources.Duration(time.Second)
			case "workBytes":
				build.WorkBytes -= resources.MiB
			case "database":
				next.Database.ReadConnections++
			case "warmMinimum":
				v := next.Executors["render"]
				v.MinWarm = 1
				next.Executors["render"] = v
			case "template-kind":
				delete(next.Executors, "inspect")
			}
			next.Executors["build"] = build
			if e := c.ReloadResources(next); e == nil {
				t.Fatal("hard or invalid configuration accepted")
			}
			if c.ResourceRevision() != cfg.Resources.Revision() {
				t.Fatal("rejected configuration changed revision")
			}
		})
	}
	for i := 2; i <= maxSoftResourceRevisions; i++ {
		next := resourceCopy(t, cfg.Resources)
		v := next.Executors["build"]
		v.MaxConcurrent = i
		next.Executors["build"] = v
		if e := c.ReloadResources(next); e != nil {
			t.Fatal(i, e)
		}
	}
	before := c.ResourceRevision()
	next := resourceCopy(t, cfg.Resources)
	v := next.Executors["build"]
	v.MaxConcurrent = maxSoftResourceRevisions + 1
	next.Executors["build"] = v
	if e := c.ReloadResources(next); e == nil {
		t.Fatal("unbounded revision history")
	}
	if c.ResourceRevision() != before {
		t.Fatal("overflow changed active config")
	}
}
func TestWeightedAdmissionLetsAgedBuildOutrankFreshRender(t *testing.T) {
	for _, aged := range []bool{false, true} {
		t.Run(map[bool]string{false: "interactive-first", true: "aging-prevents-starvation"}[aged], func(t *testing.T) {
			c, f, _ := setup(t)
			f.hold = true
			c.cfg.Templates["render"] = Template{Image: "sha256:" + strings.Repeat("a", 64), ExecutorDigest: strings.Repeat("b", 64)}
			build := request(t, c, []byte("build"))
			build.JobID = "build"
			b, e := c.Submit(build)
			if e != nil {
				t.Fatal(e)
			}
			render := request(t, c, []byte("render"))
			render.Kind = "render"
			render.JobID = "render"
			r, e := c.Submit(render)
			if e != nil {
				t.Fatal(e)
			}
			c.mu.Lock()
			b.CreatedAt = time.Now().Add(-time.Second)
			if aged {
				b.CreatedAt = time.Now().Add(-2 * time.Minute)
			}
			c.records[b.Key] = b
			c.mu.Unlock()
			ctx, cancel := context.WithCancel(context.Background())
			defer func() { cancel(); c.wg.Wait() }()
			if e = c.tick(ctx); e != nil {
				t.Fatal(e)
			}
			latestBuild, e := c.Get("site-a", b.Key)
			if e != nil {
				t.Fatal(e)
			}
			latestRender, e := c.Get("site-a", r.Key)
			if e != nil {
				t.Fatal(e)
			}
			if aged && (latestBuild.State == Queued || latestRender.State != Queued) {
				t.Fatal("old build starved", latestBuild.State, latestRender.State)
			}
			if !aged && (latestRender.State == Queued || latestBuild.State != Queued) {
				t.Fatal("interactive priority missing", latestBuild.State, latestRender.State)
			}
		})
	}
}
