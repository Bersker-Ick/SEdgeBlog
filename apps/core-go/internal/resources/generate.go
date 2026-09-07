package resources

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

type Reservation struct {
	Memory Bytes   `json:"memory"`
	CPUs   float64 `json:"cpus"`
}
type Proposal struct {
	Config        Config      `json:"config"`
	Machine       *Machine    `json:"machine,omitempty"`
	OtherServices Reservation `json:"otherServices"`
}

func ParseBytes(raw string) (Bytes, error) {
	var b Bytes
	e := b.UnmarshalYAML(&yaml.Node{Value: raw})
	return b, e
}
func (r Reservation) Validate() error {
	if r.Memory < 0 || r.CPUs < 0 || math.IsNaN(r.CPUs) || math.IsInf(r.CPUs, 0) {
		return fmt.Errorf("invalid other-service reservation")
	}
	return nil
}
func RequiredCPUs(c Config) float64 {
	return c.Core.CPU + c.Resources.ControllerCPU + c.Resources.TaskCPUPool
}

// Fits accounts for host reserve already frozen into the configuration. Extra
// CPU reservation is an installation input; it is not assigned to any service.
func Fits(c Config, m Machine, reservedCPU float64) error {
	if m.Memory <= 0 || !finitePositive(m.CPUs) || reservedCPU < 0 || math.IsNaN(reservedCPU) || math.IsInf(reservedCPU, 0) {
		return fmt.Errorf("invalid visible machine budget")
	}
	if c.Resources.HostReserve > m.Memory || c.Resources.MemoryBudget > m.Memory-c.Resources.HostReserve {
		return fmt.Errorf("profile %s needs %s instance memory plus %s host/other-service reserve; visible limit is %s", c.Profile, HumanBytes(c.Resources.MemoryBudget), HumanBytes(c.Resources.HostReserve), HumanBytes(m.Memory))
	}
	if RequiredCPUs(c)+reservedCPU > m.CPUs+0.000001 {
		return fmt.Errorf("profile %s needs %.3g CPUs plus %.3g reserved CPUs; visible limit is %.3g", c.Profile, RequiredCPUs(c), reservedCPU, m.CPUs)
	}
	return nil
}
func Propose(profile string, machine *Machine, reserve Reservation, scanEnabled bool) (Proposal, error) {
	if e := reserve.Validate(); e != nil {
		return Proposal{}, e
	}
	candidates := []string{profile}
	if profile == "auto" {
		if machine == nil {
			return Proposal{}, fmt.Errorf("auto requires visible machine limits")
		}
		candidates = []string{"throughput", "balanced", "standard", "compact"}
	}
	for _, name := range candidates {
		c, e := Preset(name)
		if e != nil {
			return Proposal{}, e
		}
		if reserve.Memory > Bytes(math.MaxInt64)-c.Resources.HostReserve {
			return Proposal{}, fmt.Errorf("host reservation overflows")
		}
		c.Resources.HostReserve += reserve.Memory
		if e = c.Validate(scanEnabled); e != nil {
			if profile != "auto" {
				return Proposal{}, e
			}
			continue
		}
		if profile == "auto" {
			if e = Fits(c, *machine, reserve.CPUs); e != nil {
				continue
			}
		}
		return Proposal{Config: c, Machine: machine, OtherServices: reserve}, nil
	}
	return Proposal{}, fmt.Errorf("visible memory/CPU after declared reservations cannot fit the minimum profile and requested scan capacity; supply more resources or an explicit independently reviewed configuration")
}
func HumanBytes(b Bytes) string {
	for _, unit := range []struct {
		name string
		size Bytes
	}{{"GiB", 1024 * MiB}, {"MiB", MiB}, {"KiB", 1024}} {
		if b > 0 && b%unit.size == 0 {
			return strconv.FormatInt(int64(b/unit.size), 10) + unit.name
		}
	}
	return strconv.FormatInt(int64(b), 10) + "B"
}

// RuntimeYAML includes all resolved defaults and a content revision comment.
// Antivirus initialization is omitted unless explicitly supplied by the caller.
func RuntimeYAML(c Config) ([]byte, error) {
	raw, e := yaml.Marshal(c)
	if e != nil {
		return nil, e
	}
	var document yaml.Node
	if e = yaml.Unmarshal(raw, &document); e != nil {
		return nil, e
	}
	root := document.Content[0]
	if c.Assets.Antivirus.Enabled == nil {
		for i := 0; i < len(root.Content); i += 2 {
			if root.Content[i].Value == "assets" {
				root.Content = append(root.Content[:i], root.Content[i+2:]...)
				break
			}
		}
	}
	var units func(*yaml.Node)
	units = func(n *yaml.Node) {
		if n.Kind == yaml.ScalarNode && n.Tag == "!!str" && strings.HasSuffix(n.Value, "B") {
			if b, e := ParseBytes(n.Value); e == nil {
				n.Value = HumanBytes(b)
			}
		}
		for _, child := range n.Content {
			units(child)
		}
	}
	units(root)
	raw, e = yaml.Marshal(&document)
	if e != nil {
		return nil, e
	}
	return append([]byte("# 固定资源配置；profile: "+c.Profile+"; revision: "+c.Revision()+"\n"), raw...), nil
}

// ComposeOverride changes resource fields only. It deliberately leaves images,
// mounts, identities, network allowlists and site security policy to deployment.
func ComposeOverride(c Config) ([]byte, error) {
	if e := c.Validate(false); e != nil {
		return nil, e
	}
	service := func(memory Bytes, cpu float64, target Bytes) map[string]any {
		env := FrozenEnvironment(c)
		env["GOMEMLIMIT"] = HumanBytes(target)
		env["GOMAXPROCS"] = strconv.Itoa(int(math.Ceil(cpu)))
		return map[string]any{"mem_limit": int64(memory), "memswap_limit": int64(memory), "cpus": strconv.FormatFloat(cpu, 'f', -1, 64), "environment": env}
	}
	metadata := map[string]any{"schemaVersion": 1, "profile": c.Profile, "revision": c.Revision()}
	value := map[string]any{"x-sedge-resources": metadata, "services": map[string]any{"core": service(c.Resources.CoreMemory, c.Core.CPU, c.Core.GoMemoryTarget), "controller": service(c.Resources.ControllerMemory, c.Resources.ControllerCPU, c.Resources.ControllerMemory*5/8)}}
	raw, e := yaml.Marshal(value)
	if e != nil {
		return nil, e
	}
	return append([]byte("# 与 compose.go.yml 合并；执行器共享池及任务限额由同一资源 YAML 读取。\n"), raw...), nil
}
