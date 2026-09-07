package httpapi

import (
	"context"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"strings"
	"testing"
)

func TestBrowserPreviewContextDoesNotExposeAnotherAuthorsPrivateMedia(t *testing.T) {
	app, token, _ := themeHTTPFixture(t)
	ctx := context.Background()
	owner, e := app.Security.ResolveActor(ctx, "owner")
	if e != nil {
		t.Fatal(e)
	}
	for _, item := range []struct {
		id, account string
		shared      int
	}{{"own", owner.AccountID, 0}, {"shared", "another-author", 1}, {"private", "another-author", 0}} {
		_, e = app.DB.Exec(ctx, `INSERT INTO asset_sources(id,account_id,name,mime,kind,size,sha256,path,alt,group_name,shared,scan_state,created_at) VALUES(?,?,'image','image/png','image',12,?,'source','','',?,'not-required',?)`, item.id, item.account, strings.Repeat("a", 64), item.shared, database.Now())
		if e != nil {
			t.Fatal(e)
		}
		_, e = app.DB.Exec(ctx, `INSERT INTO asset_versions(id,source_id,recipe,processor_version,identity,state,created_at) VALUES(?,?,'{}','fixture',?,'ready',?)`, item.id, item.id, item.id, database.Now())
		if e != nil {
			t.Fatal(e)
		}
		_, e = app.DB.Exec(ctx, `INSERT INTO asset_files(id,version_id,role,path,mime,size,sha256,url,remote_verified) VALUES(?,?,'original','file','image/png',12,?,?,1)`, item.id, item.id, strings.Repeat("b", 64), "https://example.test/"+item.id+".png")
		if e != nil {
			t.Fatal(e)
		}
	}
	if _, e = app.DB.Exec(ctx, "UPDATE account_profiles SET role='author'"); e != nil {
		t.Fatal(e)
	}
	w := themeCall(app, token, "", "GET", "/api/admin/preview-context", nil)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var v struct {
		Data struct {
			MediaManifest struct {
				Images []struct {
					SourceID string `json:"sourceId"`
				} `json:"images"`
			} `json:"mediaManifest"`
		} `json:"data"`
	}
	if e = json.Unmarshal(w.Body.Bytes(), &v); e != nil {
		t.Fatal(e)
	}
	ids := map[string]bool{}
	for _, image := range v.Data.MediaManifest.Images {
		ids[image.SourceID] = true
	}
	if len(ids) != 2 || !ids["own"] || !ids["shared"] || ids["private"] {
		t.Fatal("private inventory leaked", w.Body.String())
	}
	if w = themeCall(app, "", "", "GET", "/api/admin/preview-context", nil); w.Code != 401 {
		t.Fatal("anonymous context", w.Code)
	}
}
