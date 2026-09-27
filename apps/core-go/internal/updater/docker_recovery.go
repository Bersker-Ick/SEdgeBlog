package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func fenceRestoredExecutionState(ctx context.Context, path string) error {
	db, err := database.Open(path, database.Options{ExistingOnly: true, NoMigrate: true})
	if err != nil {
		return err
	}
	defer db.Close()
	return db.Tx(ctx, func(ctx context.Context) error {
		if _, err := db.Exec(ctx, "DELETE FROM go_executor_disposals; DELETE FROM go_render_cache; DELETE FROM go_upload_tasks; DELETE FROM go_artifact_builds; UPDATE go_executor_tasks SET state='released',acknowledged=1,error_code='RESTORE_EPOCH_CHANGED',updated_at=?;", database.Now()); err != nil {
			return err
		}
		epoch, e := database.NewID()
		if e != nil {
			return e
		}
		_, e = db.Exec(ctx, "UPDATE go_execution_state SET epoch=? WHERE id=1;", epoch)
		return e
	})
}

// RecoveryCandidate only uses a previously registered immutable program set. It
// never runs migrations or overwrites a database generation.
func (d *DockerRuntime) RecoveryCandidate(ctx context.Context, current, program Generation, checkpoint, operationID string, restore bool) (Generation, error) {
	g := program
	g.Generation = uuid.NewString()
	if restore {
		g.Epoch = uuid.NewString()
	}
	g.Previous = current.Generation
	if !restore {
		g.Schema = current.Schema
		g.PublishedThemeRuntime = current.PublishedThemeRuntime
		g.SchemaFingerprint = current.SchemaFingerprint
	}
	root := filepath.Dir(checkpoint)
	var manifest map[string]string
	raw, err := os.ReadFile(filepath.Join(root, "manifest.json"))
	if err != nil || json.Unmarshal(raw, &manifest) != nil {
		return g, errors.New("checkpoint manifest unavailable")
	}
	for rel, expected := range manifest {
		if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, "../") {
			return g, errors.New("checkpoint path invalid")
		}
		path := filepath.Join(root, rel)
		st, err := os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() {
			return g, errors.New("checkpoint file invalid")
		}
		actual, err := fileDigest(path)
		if err != nil || actual != expected {
			return g, errors.New("checkpoint digest changed")
		}
		// Historical mutable shared files cannot be silently rewound. Immutable
		// additional objects are retained; changed or removed historical objects need
		// explicit operator reconciliation before the database can be restored.
		if restore && (strings.HasPrefix(rel, "data/") || strings.HasPrefix(rel, "credentials/") || strings.HasPrefix(rel, "console/")) {
			live, err := fileDigest(filepath.Join(d.Registration.Root, rel))
			if err != nil || live != expected {
				return g, errors.New("shared checkpoint inputs require operator reconciliation")
			}
		}
	}
	if manifest["blog.sqlite"] == "" {
		return g, errors.New("checkpoint database missing")
	}
	raw, err = os.ReadFile(program.Compose)
	if err != nil || digest(raw) != program.ComposeDigest {
		return g, errors.New("registered program template changed")
	}
	var document map[string]any
	if json.Unmarshal(raw, &document) != nil {
		return g, errors.New("invalid program template")
	}
	g.Database = filepath.Join(d.Registration.Root, "data", "db-generations", g.Generation, "blog.sqlite")
	if err = os.MkdirAll(filepath.Dir(g.Database), 0700); err != nil {
		return g, err
	}
	if err = backupSQLite(ctx, checkpoint, g.Database); err != nil {
		return g, err
	}
	if restore {
		if err = fenceRestoredExecutionState(ctx, g.Database); err != nil {
			return g, err
		}
	}
	if err = os.Chown(filepath.Dir(g.Database), 1000, 1000); err != nil {
		return g, err
	}
	if err = os.Chown(g.Database, 1000, 1000); err != nil {
		return g, err
	}
	sourceConfig := program.ConfigDirectory
	if restore {
		sourceConfig = filepath.Join(root, "config")
	}
	g.ConfigDirectory = filepath.Join(d.Store.root, "generations", g.Generation, "config")
	if err = copyTree(sourceConfig, g.ConfigDirectory, nil); err != nil {
		return g, err
	}
	if err = filepath.WalkDir(g.ConfigDirectory, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chown(path, 1000, 1000)
	}); err != nil {
		return g, err
	}
	services, ok := document["services"].(map[string]any)
	if !ok {
		return g, errors.New("program services missing")
	}
	for name, value := range services {
		service, ok := value.(map[string]any)
		if !ok {
			return g, errors.New("program service invalid")
		}
		service["labels"] = map[string]string{"io.sedge.instance": g.InstanceID, "io.sedge.generation": g.Generation}
		volumes, ok := service["volumes"].([]any)
		if !ok {
			return g, errors.New("program mounts missing")
		}
		for _, value := range volumes {
			m, ok := value.(map[string]any)
			if !ok {
				continue
			}
			source, _ := m["source"].(string)
			if name == "core" && m["target"] == "/database" {
				m["source"] = filepath.Dir(g.Database)
			}
			if source == program.ConfigDirectory || strings.HasPrefix(source, program.ConfigDirectory+"/") {
				rel, _ := filepath.Rel(program.ConfigDirectory, source)
				m["source"] = filepath.Join(g.ConfigDirectory, rel)
			}
		}
		if name == "core" {
			env, ok := service["environment"].(map[string]any)
			if !ok {
				return g, errors.New("program environment missing")
			}
			env["SEDGE_UPDATE_INSTALLATION_EPOCH"] = g.Epoch
			env["SEDGE_UPDATE_GENERATION"] = g.Generation
			env["SEDGE_GENERATION"] = g.Generation
			if _, ok := service["env_file"]; ok {
				service["env_file"] = []string{filepath.Join(g.ConfigDirectory, "provider.env")}
			}
		}
	}
	g.Compose = filepath.Join(d.Store.root, "generations", g.Generation, "compose.json")
	raw, err = json.Marshal(document)
	if err != nil {
		return g, err
	}
	g.ComposeDigest = digest(raw)
	if err = d.Store.PutBytes("generations/"+g.Generation+"/compose.json", raw); err != nil {
		return g, err
	}
	if restore {
		_, err = d.command(ctx, "run", "--rm", "--network=none", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--read-only", "--user=1000:1000", "--tmpfs=/tmp:rw,nosuid,nodev,noexec,size=64m", "--mount", "type=bind,src="+filepath.Dir(g.Database)+",dst=/database", "--mount", "type=bind,src="+filepath.Dir(d.Registration.WriterLock)+",dst=/update-channel", "--env", "SEDGE_UPDATE_WRITER_LOCK=/update-channel/writer.lock", g.Images["core"], "update-revoke-restored-auth", "--db=/database/blog.sqlite")
		if err != nil {
			return g, err
		}
	}
	return g, d.Store.Put("generations/"+g.Generation+"/generation.json", g)
}

func fileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
