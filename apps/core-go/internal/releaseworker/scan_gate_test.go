package releaseworker

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestScanRejectionFencesFrozenBuildAndQueuedDeployment(t *testing.T) {
	for _, stage := range []string{"before-build", "during-build", "before-deploy", "after-capacity"} {
		t.Run(stage, func(t *testing.T) {
			s, _, _ := fixture(t)
			rejected := stage == "before-build" || stage == "before-deploy"
			s.CheckBundleScan = func(context.Context, cryptox.OrderedObject) error {
				if rejected {
					return errors.New("rejected")
				}
				return nil
			}
			building := strings.Contains(stage, "build")
			status := "built"
			if building {
				status = "queued"
			}
			id := release(t, s, 1, status, building)
			deploymentID := ""
			if !building {
				deploymentID = deployment(t, s, id, 1, "queued")
			}
			s.Build = func(_ context.Context, _ cryptox.OrderedObject, dir string) (*build.Artifact, error) {
				if stage == "before-build" {
					t.Fatal("rejected content reached builder")
				}
				rejected = true
				return &build.Artifact{Directory: dir}, nil
			}
			s.Capacity = func(context.Context, string, []providers.Target, func() bool) (bool, error) {
				rejected = true
				return true, nil
			}
			s.Client.HTTP = &http.Client{Transport: transport(func(*http.Request) (*http.Response, error) {
				t.Fatal("rejected content reached cloud")
				return nil, errors.New("no")
			})}
			if _, e := s.RunOne(context.Background(), "owner", func() bool { return true }); e != nil {
				t.Fatal(e)
			}
			if building {
				state(t, s, "releases", id, "failed")
			} else {
				state(t, s, "deployments", deploymentID, "blocked")
			}
		})
	}
}
func TestReconcileRetainsRemoteReceiptButBlocksNewlyRejectedContent(t *testing.T) {
	s, _, target := fixture(t)
	id := release(t, s, 1, "built", false)
	d := deployment(t, s, id, 1, "unknown")
	s.CheckBundleScan = func(context.Context, cryptox.OrderedObject) error { return errors.New("rejected") }
	s.Client = providers.Client{Token: func(string) string { return "synthetic" }, HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" {
			t.Fatal("reconcile wrote to remote")
		}
		if r.URL.Host == "test.pages.dev" {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"releaseId":"` + id + `"}`))}, nil
		}

		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"success":true,"result":[{"id":"dep-1","environment":"preview","url":"https://test.pages.dev","latest_stage":{"status":"success"},"deployment_trigger":{"metadata":{"commit_message":"sedge:` + id + `","branch":"sedge-preview"}}}]}`))}, nil
	})}}
	// target binding is required for reconciling a historical cloud attempt.
	raw, _ := json.Marshal(target)
	exec(t, s.DB, "INSERT INTO deployment_target_bindings VALUES(?,?)", d, string(raw))
	if _, e := s.RunOne(context.Background(), "owner", func() bool { return true }); e != nil {
		t.Fatal(e)
	}
	state(t, s, "deployments", d, "blocked")
	row, e := s.DB.One(context.Background(), "SELECT provider_id,error FROM deployments WHERE id=?", d)
	if e != nil || row.String("provider_id") != "dep-1" || !strings.Contains(row.String("error"), "远端已有") {
		t.Fatal(row, e)
	}
}

func TestAcceptedButUnfinishedDeploymentKeepsBarrierAfterScanRejection(t *testing.T) {
	s, _, target := fixture(t)
	ctx := context.Background()
	id := release(t, s, 1, "built", false)
	d := deployment(t, s, id, 1, "uploading")
	next := release(t, s, 2, "built", false)
	nd := deployment(t, s, next, 2, "queued")
	raw, _ := json.Marshal(target)
	exec(t, s.DB, "INSERT INTO deployment_target_bindings VALUES(?,?)", d, string(raw))
	s.CheckBundleScan = func(context.Context, cryptox.OrderedObject) error { return errors.New("rejected") }
	providerID, providerURL := "dep-1", "https://test.pages.dev"
	if e := s.recordDeploymentResult(ctx, d, id, providers.Result{State: "verifying", DeploymentID: &providerID, URL: &providerURL}); e != nil {
		t.Fatal(e)
	}
	state(t, s, "deployments", d, "verifying")
	stage := "active"
	calls := 0
	s.Client = providers.Client{Token: func(string) string { return "synthetic" }, HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "GET" {
			t.Fatal("new deployment passed unfinished target barrier")
		}
		if r.URL.Host == "test.pages.dev" {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"releaseId":"` + id + `"}`))}, nil
		}

		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"success":true,"result":{"id":"dep-1","environment":"preview","url":"https://test.pages.dev","latest_stage":{"status":"` + stage + `"},"deployment_trigger":{"metadata":{"commit_message":"sedge:` + id + `","branch":"sedge-preview"}}}}`))}, nil
	})}}
	if _, e := s.RunOne(ctx, "owner", func() bool { return true }); e != nil {
		t.Fatal(e)
	}
	state(t, s, "deployments", d, "verifying")
	state(t, s, "deployments", nd, "queued")
	stage = "success"
	if _, e := s.RunOne(ctx, "owner", func() bool { return true }); e != nil {
		t.Fatal(e)
	}
	state(t, s, "deployments", d, "blocked")
	state(t, s, "deployments", nd, "queued")
	if calls != 3 {
		t.Fatal(calls)
	}
}
