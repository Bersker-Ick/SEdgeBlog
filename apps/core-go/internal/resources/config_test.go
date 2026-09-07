package resources

import (
	"strings"
	"testing"
)

func TestPresetsAndScanBudget(t *testing.T) {
	for _, p := range []string{"compact", "standard", "balanced", "throughput"} {
		t.Run(p, func(t *testing.T) {
			c, e := Resolve([]byte("schemaVersion: 1\nprofile: "+p+"\n"), nil, false)
			if e != nil {
				t.Fatal(e)
			}
			if c.Resources.CoreMemory+c.Resources.ControllerMemory+c.Resources.TaskMemoryPool+c.Resources.ExtraReserve != c.Resources.MemoryBudget {
				t.Fatal("budget does not balance")
			}
			if len(c.Revision()) != 64 {
				t.Fatal("missing revision")
			}
		})
	}
	if _, e := Resolve([]byte("profile: compact"), nil, true); e == nil {
		t.Fatal("2GiB scan task admitted into 1GiB pool")
	}
	if _, e := Resolve([]byte("profile: balanced"), nil, true); e != nil {
		t.Fatal(e)
	}
}
func TestLayeredOverridesPreserveExecutorDefaults(t *testing.T) {
	c, e := Resolve([]byte("profile: balanced\nexecutors:\n  build:\n    cpu: 1\n    timeout: 5m\n"), map[string]string{"SEDGE_GO_MEMORY_TARGET": "256MiB"}, false)
	if e != nil {
		t.Fatal(e)
	}
	if c.Executors["build"].Memory != 2048*MiB || c.Executors["build"].CPU != 1 || c.Core.GoMemoryTarget != 256*MiB {
		t.Fatalf("lost inherited defaults: %+v", c)
	}
}
func TestRejectUnsafeOrUnimplementedSettings(t *testing.T) {
	cases := []string{"schemaVersion: 2", "unknown: 5", "profile: auto", "resources:\n  taskMemoryPool: 999GiB", "resources:\n  taskCpuPool: .nan", "resources:\n  taskCpuPool: .inf", "resources:\n  coreMemory: -1MiB", "core:\n  goMemoryTarget: 512MiB", "executors:\n  build:\n    workStorage: disk", "executors:\n  build:\n    minWarm: 1", "executors:\n  render:\n    idleTtl: -1s", "executors:\n  shell:\n    cpu: 1", "executors:\n  build:\n    arbitraryCommand: hello", "profile: balanced\n---\nprofile: compact"}
	for _, raw := range cases {
		t.Run(strings.ReplaceAll(raw, "\n", "/"), func(t *testing.T) {
			if _, e := Resolve([]byte(raw), nil, false); e == nil {
				t.Fatalf("accepted %s", raw)
			}
		})
	}
}
func TestScanInitializationNeverEnablesExecutor(t *testing.T) {
	c, e := Resolve([]byte("profile: compact\nassets:\n  antivirus:\n    enabled: true"), nil, false)
	if e != nil {
		t.Fatal(e)
	}
	if c.Assets.Antivirus.Enabled == nil || !*c.Assets.Antivirus.Enabled {
		t.Fatal("initialization intent lost")
	}
	if _, e = Resolve([]byte("profile: compact"), map[string]string{"SEDGE_ANTIVIRUS_ENABLED": "false"}, false); e == nil {
		t.Fatal("environment may not rewrite persisted site policy")
	}
}

func TestMediaWorkspaceFitsSourceVariantsAndArchive(t *testing.T) {
	c, e := Resolve([]byte("profile: balanced"), nil, false)
	if e != nil {
		t.Fatal(e)
	}
	media := c.Executors["media"]
	// The transform retains its source, bounded derived files and ZIP together.
	required := (15 + 80 + 81) * MiB
	if media.WorkBytes < required || media.WorkBytes != 192*MiB || media.Memory != 768*MiB {
		t.Fatalf("media workspace cannot hold concurrent artifacts: %+v", media)
	}
	if media.WorkBytes+media.TempBytes >= media.Memory {
		t.Fatal("workspace leaves no processing memory")
	}
}
