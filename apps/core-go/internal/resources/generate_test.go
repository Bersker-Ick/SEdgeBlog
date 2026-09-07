package resources

import (
	"gopkg.in/yaml.v3"
	"math"
	"strings"
	"testing"
	"time"
)

func TestAutomaticProfileMatrixAndReservations(t *testing.T) {
	for _, entry := range []struct {
		memory  Bytes
		cpu     float64
		profile string
	}{{2048 * MiB, 2, "compact"}, {4096 * MiB, 4, "standard"}, {8192 * MiB, 4, "balanced"}, {16384 * MiB, 8, "throughput"}, {32768 * MiB, 2, "compact"}, {8192 * MiB, 3.9, "compact"}} {
		m := Machine{Memory: entry.memory, CPUs: entry.cpu}
		p, e := Propose("auto", &m, Reservation{}, false)
		if e != nil || p.Config.Profile != entry.profile {
			t.Fatal(entry, p.Config.Profile, e)
		}
		if p.Config.Assets.Antivirus.Enabled != nil {
			t.Fatal("resource proposal changed scan policy")
		}
	}
	machine := Machine{Memory: 8192 * MiB, CPUs: 4}
	p, e := Propose("auto", &machine, Reservation{Memory: 1024 * MiB}, false)
	if e != nil || p.Config.Profile != "standard" || p.Config.Resources.HostReserve != 2048*MiB {
		t.Fatal(p.Config.Profile, e)
	}
	p, e = Propose("auto", &machine, Reservation{CPUs: 1}, false)
	if e != nil || p.Config.Profile != "compact" {
		t.Fatal(p.Config.Profile, e)
	}
	for _, reservation := range []Reservation{{Memory: 7168 * MiB}, {CPUs: 3}, {Memory: -1}, {CPUs: -1}, {CPUs: math.NaN()}, {CPUs: math.Inf(1)}} {
		if _, e = Propose("auto", &machine, reservation, false); e == nil {
			t.Fatal("invalid reservation accepted", reservation)
		}
	}
	small := Machine{Memory: 2048 * MiB, CPUs: 2}
	if _, e = Propose("auto", &small, Reservation{}, true); e == nil {
		t.Fatal("scan silently disabled to fit compact")
	}
	if _, e = Propose("compact", nil, Reservation{}, true); e == nil {
		t.Fatal("manual scan overcommit accepted")
	}
}
func TestGeneratedRuntimeAndComposeShareExactRevision(t *testing.T) {
	p, e := Propose("standard", nil, Reservation{Memory: 512 * MiB}, false)
	if e != nil {
		t.Fatal(e)
	}
	raw, e := RuntimeYAML(p.Config)
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(string(raw), "antivirus") || strings.Contains(string(raw), "profile: auto") {
		t.Fatal("generated runtime rewrites policy or remains auto")
	}
	c, e := Resolve(raw, nil, false)
	if e != nil || c.Revision() != p.Config.Revision() {
		t.Fatal("generated config is not stable", e)
	}
	override, e := ComposeOverride(c)
	if e != nil {
		t.Fatal(e)
	}
	var compose struct {
		Meta struct {
			Revision string `yaml:"revision"`
		} `yaml:"x-sedge-resources"`
		Services map[string]struct {
			Memory      int64             `yaml:"mem_limit"`
			CPU         string            `yaml:"cpus"`
			Environment map[string]string `yaml:"environment"`
		} `yaml:"services"`
	}
	if e = yaml.Unmarshal(override, &compose); e != nil {
		t.Fatal(e)
	}
	if compose.Meta.Revision != c.Revision() || compose.Services["core"].Memory != int64(c.Resources.CoreMemory) || compose.Services["controller"].Memory != int64(c.Resources.ControllerMemory) || compose.Services["core"].CPU != "0.75" || compose.Services["controller"].CPU != "0.25" || compose.Services["core"].Environment["GOMEMLIMIT"] != HumanBytes(c.Core.GoMemoryTarget) {
		t.Fatal("compose and runtime diverged", compose)
	}

	frozen, e := Resolve(raw, FrozenEnvironment(c), false)
	if e != nil || frozen.Revision() != c.Revision() {
		t.Fatal("compose frozen environment altered revision", e)
	}
	if c.Core.MaxRequests != 128 || time.Duration(c.Core.RequestTimeout) != 120*time.Second || time.Duration(c.Core.ReadHeaderTimeout) != 10*time.Second {
		t.Fatal("request defaults missing")
	}
}
func TestCoreOverridesValidateAndPreserveHardLimits(t *testing.T) {
	c, e := Resolve([]byte("profile: compact\ncore:\n  maxRequests: 12\n  requestTimeout: 75s\n  readHeaderTimeout: 3s\n  cpu: 0.25\nresources:\n  controllerCpu: 0.1\n"), map[string]string{"SEDGE_CORE_MAX_REQUESTS": "8", "SEDGE_CORE_REQUEST_TIMEOUT": "60s"}, false)
	if e != nil || c.Core.MaxRequests != 8 || time.Duration(c.Core.RequestTimeout) != time.Minute || c.Core.CPU != 0.25 || c.Resources.ControllerCPU != 0.1 {
		t.Fatal(c.Core, e)
	}
	for _, raw := range []string{"core:\n  cpu: .nan", "core:\n  cpu: 0", "core:\n  maxRequests: 0", "core:\n  maxRequests: 65537", "core:\n  requestTimeout: 0s", "core:\n  readHeaderTimeout: 0s", "resources:\n  controllerCpu: -1"} {
		if _, e := Resolve([]byte(raw), nil, false); e == nil {
			t.Fatal("invalid core limits accepted", raw)
		}
	}
}
