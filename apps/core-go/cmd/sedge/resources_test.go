package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
	"gopkg.in/yaml.v3"
)

func TestCLIResourcesGenerateCheckComposeAndRefuseOverwrite(t *testing.T) {
	root := t.TempDir()
	runtimePath := filepath.Join(root, "resources.yaml")
	composePath := filepath.Join(root, "compose.resources.yml")
	out, e := cli(t, "resources", "generate", "--profile", "compact", "--reserve-memory", "128MiB", "--output", runtimePath)
	if e != nil || len(out) != 0 {
		t.Fatal(string(out), e)
	}
	raw, e := os.ReadFile(runtimePath)
	if e != nil {
		t.Fatal(e)
	}
	c, e := resources.Resolve(raw, nil, false)
	if e != nil || c.Profile != "compact" || c.Resources.HostReserve != 640*resources.MiB {
		t.Fatal(c.Profile, e)
	}
	out, e = cli(t, "resources", "check", "--source", runtimePath)
	if e != nil {
		t.Fatal(string(out), e)
	}
	var check struct {
		Valid    bool   `json:"valid"`
		Revision string `json:"revision"`
	}
	if e = json.Unmarshal(out, &check); e != nil || !check.Valid || check.Revision != c.Revision() {
		t.Fatal(string(out), e)
	}
	if out, e = cli(t, "resources", "compose", "--source", runtimePath, "--output", composePath); e != nil {
		t.Fatal(string(out), e)
	}
	override, e := os.ReadFile(composePath)
	if e != nil {
		t.Fatal(e)
	}
	var compose map[string]any
	if e = yaml.Unmarshal(override, &compose); e != nil {
		t.Fatal(e)
	}
	metadata := compose["x-sedge-resources"].(map[string]any)
	if metadata["revision"] != c.Revision() {
		t.Fatal("compose revision differs")
	}
	if out, e = cli(t, "resources", "generate", "--profile", "throughput", "--output", runtimePath); e == nil {
		t.Fatal("existing resource config overwritten", string(out))
	}
	after, _ := os.ReadFile(runtimePath)
	if string(after) != string(raw) {
		t.Fatal("existing file changed")
	}
	files, e := os.ReadDir(root)
	if e != nil || len(files) != 2 {
		t.Fatal("resource commands created unrelated files", files, e)
	}
}
func TestCLIResourcesAutoUsesVisibleCapacity(t *testing.T) {
	machine, e := resources.Detect()
	if e != nil {
		t.Skip("automatic probe unsupported on this host: " + e.Error())
	}
	expected, expectedError := resources.Propose("auto", &machine, resources.Reservation{}, false)
	out, e := cli(t, "resources", "generate")
	if expectedError != nil {
		if e == nil {
			t.Fatal("resource auto ignored hard limits", string(out))
		}
		return
	}
	if e != nil {
		t.Fatal(string(out), e)
	}
	c, e := resources.Resolve(out, nil, false)
	if e != nil || c.Profile != expected.Config.Profile || c.Revision() != expected.Config.Revision() {
		t.Fatal("CLI auto diverged from hard-limit probe", c.Profile, expected.Config.Profile, e)
	}
}
func TestCLIResourcesInvalidInputAndNoFileMutation(t *testing.T) {
	root := t.TempDir()
	invalid := filepath.Join(root, "invalid.yaml")
	if e := os.WriteFile(invalid, []byte("profile: compact\nunknown: true\n"), 0600); e != nil {
		t.Fatal(e)
	}
	cases := [][]string{{"generate", "--profile", "invalid"}, {"generate", "--reserve-memory", "-1MiB"}, {"generate", "--reserve-cpus", "NaN"}, {"generate", "--profile", "compact", "--check-scan"}, {"generate", "--format", "json"}, {"generate", "--profile", "compact", "--source", invalid}, {"check", "--source", invalid}, {"check"}, {"check", "--source", invalid, "--profile", "balanced"}, {"compose", "--source", invalid}, {"bogus"}, {""}}
	for _, args := range cases {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			if out, e := cli(t, append([]string{"resources"}, args...)...); e == nil {
				t.Fatal("invalid arguments accepted", args, string(out))
			}
		})
	}
	dangling := filepath.Join(root, "dangling")
	if e := os.Symlink(filepath.Join(root, "must-not-create"), dangling); e != nil {
		t.Fatal(e)
	}
	if out, e := cli(t, "resources", "generate", "--profile", "compact", "--output", dangling); e == nil {
		t.Fatal("followed output symlink", string(out))
	}
	if _, e := os.Stat(filepath.Join(root, "must-not-create")); !os.IsNotExist(e) {
		t.Fatal("symlink target created")
	}
}

func TestCLIResourcesFreezesExplicitEnvironmentWithoutOpeningDatabase(t *testing.T) {
	root := t.TempDir()
	command := exec.Command(os.Args[0], "-test.run=TestCLIHelper", "--", "resources", "generate", "--profile", "standard")
	env := []string{}
	for _, value := range os.Environ() {
		key, _, _ := strings.Cut(value, "=")
		if strings.HasPrefix(key, "SEDGE_") {
			continue
		}
		env = append(env, value)
	}
	command.Env = append(env, "SEDGE_CLI_HELPER=1", "SEDGE_DB="+filepath.Join(root, "private", "blog.sqlite"), "SEDGE_RESOURCES_FILE="+filepath.Join(root, "unavailable.yaml"), "SEDGE_CORE_MAX_REQUESTS=17", "SEDGE_CORE_REQUEST_TIMEOUT=35s")
	out, e := command.CombinedOutput()
	if e != nil {
		t.Fatal(string(out), e)
	}
	c, e := resources.Resolve(out, nil, false)
	if e != nil || c.Core.MaxRequests != 17 || c.Core.RequestTimeout != resources.Duration(35*time.Second) {
		t.Fatal("explicit environment not frozen", c.Core, e)
	}
	if _, e = os.Stat(filepath.Join(root, "private")); !os.IsNotExist(e) {
		t.Fatal("resource command opened database")
	}
}
