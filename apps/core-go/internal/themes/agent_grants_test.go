package themes

import (
	"context"
	buildservice "github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"net/http"
	"testing"
	"time"
)

func TestRevokedAgentPreviewDoesNotBuild(t *testing.T) {
	s := themeFixture(t)
	ctx := context.Background()
	var e error
	s.Security, e = security.Register(http.NewServeMux(), s.DB, security.Options{})
	if e != nil {
		t.Fatal(e)
	}
	theme, e := s.DB.One(ctx, "SELECT selected_digest FROM theme_state WHERE id=1")
	if e != nil {
		t.Fatal(e)
	}
	id := database.MustID()
	end := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	_, e = s.DB.Exec(ctx, "INSERT INTO theme_previews(id,bundle,base_fingerprint,selection_revision,package_digest,config_revision,created_at,expires_at) VALUES(?,'{}','synthetic',1,?,1,?,?)", id, theme.String("selected_digest"), database.Now(), end)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.DB.Exec(ctx, "INSERT INTO agent_job_grants(kind,job_id,grant_id,operation) VALUES('theme-preview',?,'removed-grant','themes.preview')", id); e != nil {
		t.Fatal(e)
	}
	calls := 0
	s.Build = func(context.Context, Object, string) (*buildservice.Artifact, error) {
		calls++
		t.Error("revoked preview reached builder")
		return nil, nil
	}
	ran, e := s.RunPreviewJob(ctx, nil)
	if e != nil || !ran || calls != 0 {
		t.Fatal(ran, e, calls)
	}
	row, e := s.DB.One(ctx, "SELECT state FROM theme_previews WHERE id=?", id)
	if e != nil || row.String("state") != "failed" {
		t.Fatal(row, e)
	}
}
