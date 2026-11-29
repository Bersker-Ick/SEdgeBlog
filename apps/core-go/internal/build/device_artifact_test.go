package build

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func artifactFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"index.html":           `<html><head><title>首页</title></head></html>`,
		"404.html":             `<html><head><title>404</title></head></html>`,
		"rss.xml":              `<rss></rss>`,
		"sitemap.xml":          `<urlset></urlset>`,
		"robots.txt":           "User-agent: *",
		"pagefind/pagefind.js": "x",
		"hello/index.html":     `<html><head><title>文章</title><link rel="canonical" href="/hello/"></head></html>`,
	}
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(path, []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	return dir
}

func bundleFor(releaseID string) []byte {
	return []byte(`{"releaseId":"` + releaseID + `","settings":{"enhancements":{"pwa":false}},"contents":[{"path":"/hello/"}]}`)
}

func artifactCode(err error) string {
	var api interface{ ErrorCode() string }
	if errors.As(err, &api) {
		return api.ErrorCode()
	}
	return ""
}

func TestValidateDeviceArtifactAcceptsCompleteSite(t *testing.T) {
	if e := ValidateDeviceArtifact("rel-1", bundleFor("rel-1"), artifactFixture(t)); e != nil {
		t.Fatalf("complete artifact rejected: %v", e)
	}
}

func TestValidateDeviceArtifactRejectsReleaseMismatch(t *testing.T) {
	if e := ValidateDeviceArtifact("rel-2", bundleFor("rel-1"), artifactFixture(t)); artifactCode(e) != "RELEASE_MISMATCH" {
		t.Fatalf("foreign release accepted: %v", e)
	}
}

func TestValidateDeviceArtifactRejectsMissingRoutesAndFiles(t *testing.T) {
	cases := []struct {
		name   string
		remove string
		code   string
	}{
		{"missing content page", "hello/index.html", "THEME_OUTPUT_ROUTES"},
		{"missing rss", "rss.xml", "THEME_OUTPUT_REQUIRED"},
		{"missing pagefind", "pagefind/pagefind.js", "THEME_OUTPUT_REQUIRED"},
		{"missing 404", "404.html", "THEME_OUTPUT_REQUIRED"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			dir := artifactFixture(t)
			if e := os.Remove(filepath.Join(dir, filepath.FromSlash(test.remove))); e != nil {
				t.Fatal(e)
			}
			if e := ValidateDeviceArtifact("rel-1", bundleFor("rel-1"), dir); artifactCode(e) != test.code {
				t.Fatalf("wanted %s got %v", test.code, e)
			}
		})
	}
}

func TestValidateDeviceArtifactRejectsReservedAndPrivateFiles(t *testing.T) {
	dir := artifactFixture(t)
	if e := os.WriteFile(filepath.Join(dir, "_headers"), []byte("x"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := ValidateDeviceArtifact("rel-1", bundleFor("rel-1"), dir); artifactCode(e) != "THEME_OUTPUT_RESERVED" {
		t.Fatalf("reserved file accepted: %v", e)
	}
	dir = artifactFixture(t)
	if e := os.WriteFile(filepath.Join(dir, ".env"), []byte("SECRET=1"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := ValidateDeviceArtifact("rel-1", bundleFor("rel-1"), dir); artifactCode(e) != "PRIVATE_ARTIFACT" {
		t.Fatalf("private file accepted: %v", e)
	}
}

func TestValidateDeviceArtifactRejectsDuplicateHead(t *testing.T) {
	dir := artifactFixture(t)
	if e := os.WriteFile(filepath.Join(dir, "index.html"), []byte(`<html><head><title>a</title><title>b</title></head></html>`), 0600); e != nil {
		t.Fatal(e)
	}
	if e := ValidateDeviceArtifact("rel-1", bundleFor("rel-1"), dir); artifactCode(e) != "THEME_OUTPUT_HEAD" {
		t.Fatalf("duplicate title accepted: %v", e)
	}
}

func TestValidateDeviceArtifactIgnoresTagsInsideScripts(t *testing.T) {
	dir := artifactFixture(t)
	page := `<html><head><title>a</title></head><body><script>const sample = "<html><head><title>";</script></body></html>`
	if e := os.WriteFile(filepath.Join(dir, "index.html"), []byte(page), 0600); e != nil {
		t.Fatal(e)
	}
	if e := ValidateDeviceArtifact("rel-1", bundleFor("rel-1"), dir); e != nil {
		t.Fatalf("inline script sample rejected: %v", e)
	}
}

func TestValidateDeviceArtifactRequiresPWAAssets(t *testing.T) {
	dir := artifactFixture(t)
	bundle := []byte(`{"releaseId":"rel-1","settings":{"enhancements":{"pwa":true}},"contents":[{"path":"/hello/"}]}`)
	if e := ValidateDeviceArtifact("rel-1", bundle, dir); artifactCode(e) != "THEME_OUTPUT_REQUIRED" {
		t.Fatalf("pwa artifact without assets accepted: %v", e)
	}
}
