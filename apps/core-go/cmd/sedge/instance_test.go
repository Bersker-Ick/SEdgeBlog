package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/installation"
)

func instanceCall(t *testing.T, args ...string) (map[string]any, error) {
	t.Helper()
	var out bytes.Buffer
	err := instanceCommand(args, &out)
	if err != nil {
		return nil, err
	}
	var result map[string]any
	if err = json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal("invalid CLI JSON", err)
	}
	return result, nil
}
func instanceFixture(t *testing.T) (string, map[string]any) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "db", "blog.sqlite")
	result, err := instanceCall(t, "init", "--db", path)
	if err != nil {
		t.Fatal(err)
	}
	return path, result
}
func instanceOwner(t *testing.T, path string) {
	t.Helper()
	db, err := database.Open(path, database.Options{ReadConnections: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, query := range []string{
		`INSERT INTO admins(username,password_hash) VALUES('owner','synthetic-hash-not-a-secret')`,
		`INSERT INTO account_ids(username,id) VALUES('owner','synthetic-owner-id')`,
		`INSERT INTO account_profiles(account_id,role,status,created_at) VALUES('synthetic-owner-id','owner','active','2026-09-07T00:00:00.000Z')`,
	} {
		if _, err = db.Exec(context.Background(), query); err != nil {
			t.Fatal(err)
		}
	}
}
func instanceInput(t *testing.T, input any) string {
	t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "input.json")
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
func instanceCurrentSettings(t *testing.T, path string) map[string]any {
	t.Helper()
	db, err := instanceOpen(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var raw string
	if err = db.QueryRow("SELECT value FROM settings WHERE id=1").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err = json.Unmarshal([]byte(raw), &settings); err != nil {
		t.Fatal(err)
	}
	return settings
}
func TestInstanceMissingInspectHasNoFilesystemSideEffect(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "absent", "blog.sqlite")
	result, err := instanceCall(t, "inspect", "--db", path)
	if err != nil || !reflect.DeepEqual(result, map[string]any{"exists": false}) {
		t.Fatal(result, err)
	}
	if _, err = os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatal("inspect created missing directory", err)
	}
}
func TestInstanceInitInspectAndNoOverwrite(t *testing.T) {
	path, created := instanceFixture(t)
	if created["exists"] != true || created["prepared"] != true || created["adminCount"] != float64(0) || created["instanceId"] == "" {
		t.Fatal(created)
	}
	marker, err := os.ReadFile(path + ".installation.json")
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	inspected, err := instanceCall(t, "inspect", "--db", path)
	if err != nil || !reflect.DeepEqual(created, inspected) {
		t.Fatal(inspected, err)
	}
	if _, err = instanceCall(t, "init", "--db", path); err == nil {
		t.Fatal("init overwrote existing DB")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("inspect/init changed database", err)
	}
	currentMarker, err := os.ReadFile(path + ".installation.json")
	if err != nil || !bytes.Equal(marker, currentMarker) {
		t.Fatal("marker changed", err)
	}
	for _, name := range []string{path, path + ".installation.json", path + ".core.lock"} {
		st, err := os.Stat(name)
		if err != nil || st.Mode().Perm() != 0600 {
			t.Fatal("private file permissions", name, err)
		}
	}
	instanceOwner(t, path)
	inspected, err = instanceCall(t, "inspect", "--db", path)
	if err != nil || inspected["adminCount"] != float64(1) || inspected["username"] != "owner" || inspected["prepared"] != true {
		t.Fatal(inspected, err)
	}
}
func TestInstanceInspectRejectsCorruptUnknownAndSymlinks(t *testing.T) {
	t.Run("unknown file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "blog.sqlite")
		original := []byte("not SQLite or an empty instance")
		if err := os.WriteFile(path, original, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := instanceCall(t, "inspect", "--db", path); err == nil {
			t.Fatal("accepted corrupt file")
		}
		current, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(original, current) {
			t.Fatal("changed corrupt input", err)
		}
	})
	t.Run("missing table", func(t *testing.T) {
		path, _ := instanceFixture(t)
		db, err := instanceOpen(context.Background(), path, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec("DROP TABLE audit"); err != nil {
			t.Fatal(err)
		}
		db.Close()
		if _, err = instanceCall(t, "inspect", "--db", path); err == nil {
			t.Fatal("accepted missing table")
		}
	})
	for _, suffix := range []string{"", ".installation.json", "-wal", ".core.lock"} {
		t.Run("symlink"+suffix, func(t *testing.T) {
			path, _ := instanceFixture(t)
			target := path + suffix
			actual := target + ".original"
			if _, err := os.Stat(target); os.IsNotExist(err) {
				if err = os.WriteFile(target, []byte("original"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Rename(target, actual); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(actual, target); err != nil {
				t.Fatal(err)
			}
			if _, err := instanceCall(t, "inspect", "--db", path); err == nil {
				t.Fatal("accepted symlink")
			}
		})
	}
	t.Run("foreign marker", func(t *testing.T) {
		path, _ := instanceFixture(t)
		raw, _ := json.Marshal(instanceMarker{Version: 1, InstanceID: "unrelated", AdminCount: 0})
		if err := os.WriteFile(path+".installation.json", raw, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := instanceCall(t, "inspect", "--db", path); err == nil {
			t.Fatal("accepted mismatched marker")
		}
	})
	t.Run("no marker is not prepared", func(t *testing.T) {
		path, _ := instanceFixture(t)
		if err := os.Remove(path + ".installation.json"); err != nil {
			t.Fatal(err)
		}
		result, err := instanceCall(t, "inspect", "--db", path)
		if err != nil || result["prepared"] != false {
			t.Fatal(result, err)
		}
	})
}
func TestInstanceOperationsRespectCoreLock(t *testing.T) {
	path, _ := instanceFixture(t)
	lock, err := instanceLock(path + ".core.lock")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	for _, action := range []string{"inspect", "configure", "restore-settings"} {
		t.Run(action, func(t *testing.T) {
			args := []string{action, "--db", path}
			if action != "inspect" {
				args = append(args, "--input-file", instanceInput(t, map[string]any{}))
			}
			if _, err := instanceCall(t, args...); err == nil {
				t.Fatal("accessed database held by core")
			}
		})
	}
}
func TestInstanceConfigurePreservesMetadataChecksConflictsAndRestores(t *testing.T) {
	path, _ := instanceFixture(t)
	instanceOwner(t, path)
	db, err := instanceOpen(context.Background(), path, false)
	if err != nil {
		t.Fatal(err)
	}
	original := instanceCurrentSettings(t, path)
	original["footer"] = "保留页脚"
	original["description"] = "保留描述"
	original["customMetadata"] = map[string]any{"value": "preserve"}
	raw, _ := json.Marshal(original)
	if _, err = db.Exec("UPDATE settings SET value=? WHERE id=1", string(raw)); err != nil {
		t.Fatal(err)
	}
	db.Close()
	settings := installation.Settings{AdminOrigin: "https://admin.example.test", SiteTitle: "新标题", SiteURL: "https://blog.example.test", Profile: "compact"}
	title, siteURL := original["title"].(string), original["siteUrl"].(string)
	request := instanceConfigureInput{Settings: settings, ExpectedTitle: &title, ExpectedSiteURL: &siteURL}
	result, err := instanceCall(t, "configure", "--db", path, "--input-file", instanceInput(t, request))
	if err != nil || !reflect.DeepEqual(result["previous"], original) {
		t.Fatal(result, err)
	}
	changed := instanceCurrentSettings(t, path)
	if changed["title"] != settings.SiteTitle || changed["siteUrl"] != settings.SiteURL || changed["apiUrl"] != settings.AdminOrigin || changed["footer"] != original["footer"] || !reflect.DeepEqual(changed["customMetadata"], original["customMetadata"]) {
		t.Fatal(changed)
	}
	if _, err = instanceCall(t, "configure", "--db", path, "--input-file", instanceInput(t, request)); err == nil {
		t.Fatal("accepted stale expected title/site URL")
	}
	if current := instanceCurrentSettings(t, path); !reflect.DeepEqual(current, changed) {
		t.Fatal("conflict changed settings")
	}
	result, err = instanceCall(t, "restore-settings", "--db", path, "--input-file", instanceInput(t, original))
	if err != nil || !reflect.DeepEqual(result["previous"], changed) {
		t.Fatal(result, err)
	}
	if restored := instanceCurrentSettings(t, path); !reflect.DeepEqual(restored, original) {
		t.Fatal("settings restore lost metadata", restored)
	}
	settings.SiteURL = ""
	request = instanceConfigureInput{Settings: settings}
	if _, err = instanceCall(t, "configure", "--db", path, "--input-file", instanceInput(t, request)); err != nil {
		t.Fatal(err)
	}
	if current := instanceCurrentSettings(t, path); current["siteUrl"] != original["siteUrl"] {
		t.Fatal("blank URL erased original")
	}
}
func TestInstanceSettingsRejectMissingOwnerAndInvalidRestore(t *testing.T) {
	path, _ := instanceFixture(t)
	settings := installation.Settings{AdminOrigin: "https://admin.example.test", SiteTitle: "site", Profile: "compact"}
	before := instanceCurrentSettings(t, path)
	if _, err := instanceCall(t, "configure", "--db", path, "--input-file", instanceInput(t, instanceConfigureInput{Settings: settings})); err == nil {
		t.Fatal("configured without owner")
	}
	instanceOwner(t, path)
	invalid := map[string]any{"title": "valid", "apiUrl": "file:///etc/passwd"}
	if _, err := instanceCall(t, "restore-settings", "--db", path, "--input-file", instanceInput(t, invalid)); err == nil {
		t.Fatal("restored invalid settings")
	}
	if current := instanceCurrentSettings(t, path); !reflect.DeepEqual(current, before) {
		t.Fatal("rejected operation changed settings")
	}
}

func TestInstanceRejectsPartialRestoreAndUnsafeInputFile(t *testing.T) {
	path, _ := instanceFixture(t)
	instanceOwner(t, path)
	if _, err := instanceCall(t, "restore-settings", "--db", path, "--input-file", instanceInput(t, map[string]any{})); err == nil {
		t.Fatal("accepted partial restore")
	}
	input := instanceInput(t, instanceCurrentSettings(t, path))
	if err := os.Chmod(input, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := instanceCall(t, "restore-settings", "--db", path, "--input-file", input); err == nil {
		t.Fatal("accepted public input")
	}
	if err := os.Chmod(input, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "input-link")
	if err := os.Symlink(input, link); err != nil {
		t.Fatal(err)
	}
	if _, err := instanceCall(t, "restore-settings", "--db", path, "--input-file", link); err == nil {
		t.Fatal("accepted symlinked input")
	}
	if err := os.WriteFile(input, make([]byte, instanceMaxInput+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := instanceCall(t, "restore-settings", "--db", path, "--input-file", input); err == nil {
		t.Fatal("accepted oversized input")
	}
}

func TestCoreLockRefusesSymlinkAndForeignPermissions(t *testing.T) {
	path, _ := instanceFixture(t)
	link := path + ".core.lock"
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := instanceLock(link); err == nil {
		t.Fatal("core lock followed a symlink")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := instanceLock(link); err == nil {
		t.Fatal("core lock accepted a world readable lock file")
	}
}
