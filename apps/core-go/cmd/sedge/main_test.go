package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIHelper(t *testing.T) {
	if os.Getenv("SEDGE_CLI_HELPER") != "1" {
		return
	}
	args := []string{}
	for i, a := range os.Args {
		if a == "--" {
			args = os.Args[i+1:]
			break
		}
	}
	os.Args = append([]string{"sedge"}, args...)
	if e := run(); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
	os.Exit(0)
}
func cli(t *testing.T, args ...string) ([]byte, error) {
	t.Helper()
	command := exec.Command(os.Args[0], append([]string{"-test.run=TestCLIHelper", "--"}, args...)...)
	env := []string{}
	for _, v := range os.Environ() {
		key, _, _ := strings.Cut(v, "=")
		if strings.HasPrefix(key, "SEDGE_") || strings.HasPrefix(key, "OSS_") || key == "NODE_ENV" || key == "PORT" || key == "HOST" {
			continue
		}
		env = append(env, v)
	}
	command.Env = append(env, "SEDGE_CLI_HELPER=1")
	return command.CombinedOutput()
}
func TestCLILocalSetupBackupExportAndIsolatedRestore(t *testing.T) {
	root := t.TempDir()
	db := filepath.Join(root, "source", "blog.sqlite")
	password := filepath.Join(root, "password")
	if e := os.WriteFile(password, []byte("synthetic local CLI password 12345"), 0600); e != nil {
		t.Fatal(e)
	}
	if out, e := cli(t, "setup", "--db", db, "--username", "owner", "--password-file", password); e != nil {
		t.Fatalf("setup %s %v", out, e)
	}
	out, e := cli(t, "backup", "--db", db)
	if e != nil {
		t.Fatalf("backup %s %v", out, e)
	}
	var result struct{ ID string }
	if e = json.Unmarshal(out, &result); e != nil || result.ID == "" {
		t.Fatalf("backup receipt %s %v", out, e)
	}
	output := filepath.Join(root, "export.json")
	if out, e = cli(t, "export", "--db", db, "--output", output); e != nil {
		t.Fatalf("export %s %v", out, e)
	}
	raw, e := os.ReadFile(output)
	if e != nil {
		t.Fatal(e)
	}
	var exported map[string]any
	if e = json.Unmarshal(raw, &exported); e != nil || exported["schemaVersion"] != float64(1) {
		t.Fatalf("export json %v %v", exported, e)
	}
	if strings.Contains(string(raw), "password_hash") || strings.Contains(string(raw), "synthetic local CLI password") {
		t.Fatal("export contains auth credentials")
	}
	backup := filepath.Join(root, "source", "backups", result.ID+".sqlite")
	destination := filepath.Join(root, "restored", "blog.sqlite")
	if out, e = cli(t, "restore", "--source", backup, "--destination", destination); e != nil {
		t.Fatalf("restore %s %v", out, e)
	}
	if _, e = os.Stat(destination); e != nil {
		t.Fatal(e)
	}
	if _, e = cli(t, "restore", "--source", backup, "--destination", destination); e == nil {
		t.Fatal("existing destination overwritten")
	}
	if _, e = cli(t, "export", "--db", db, "--output", output); e == nil {
		t.Fatal("existing export overwritten")
	}
}
func TestCLIDryRunNeverCreatesDatabase(t *testing.T) {
	root := t.TempDir()
	inventory := filepath.Join(root, "inventory.json")
	raw, _ := json.Marshal(map[string]any{"source": root, "records": []any{}})
	if e := os.WriteFile(inventory, raw, 0600); e != nil {
		t.Fatal(e)
	}
	db := filepath.Join(root, "absent", "blog.sqlite")
	out, e := cli(t, "import-halo", "--db", db, "--inventory", inventory, "--report", filepath.Join(root, "report.json"))
	if e != nil {
		t.Fatalf("dry run %s %v", out, e)
	}
	if _, e = os.Stat(filepath.Dir(db)); !os.IsNotExist(e) {
		t.Fatal("dry run created database directory")
	}
}
