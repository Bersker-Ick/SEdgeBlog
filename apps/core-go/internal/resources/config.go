// Package resources resolves deployment budgets. Security policy is deliberately
// not inferred from machine size; EnableScan must come from persisted site policy.
package resources

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Bytes int64

const MiB Bytes = 1024 * 1024

func (b *Bytes) UnmarshalYAML(n *yaml.Node) error {
	s := n.Value
	for _, u := range []struct {
		suffix string
		factor int64
	}{{"GiB", 1024 * 1024 * 1024}, {"MiB", 1024 * 1024}, {"KiB", 1024}, {"B", 1}} {
		if strings.HasSuffix(s, u.suffix) {
			v, err := strconv.ParseInt(strings.TrimSuffix(s, u.suffix), 10, 64)
			if err != nil || v < 0 || v > math.MaxInt64/u.factor {
				return fmt.Errorf("invalid byte quantity %q", s)
			}
			*b = Bytes(v * u.factor)
			return nil
		}
	}
	return fmt.Errorf("byte quantity needs B/KiB/MiB/GiB unit")
}
func (b Bytes) MarshalYAML() (any, error) { return strconv.FormatInt(int64(b), 10) + "B", nil }

type Duration time.Duration

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, e := time.ParseDuration(n.Value)
	if e != nil || v < 0 {
		return fmt.Errorf("invalid duration %q", n.Value)
	}
	*d = Duration(v)
	return nil
}
func (d Duration) MarshalYAML() (any, error) { return time.Duration(d).String(), nil }

type Budget struct {
	ControllerCPU    float64 `yaml:"controllerCpu" json:"controllerCpu"`
	MemoryBudget     Bytes   `yaml:"memoryBudget" json:"memoryBudget"`
	HostReserve      Bytes   `yaml:"hostReserve" json:"hostReserve"`
	CoreMemory       Bytes   `yaml:"coreMemory" json:"coreMemory"`
	ControllerMemory Bytes   `yaml:"controllerMemory" json:"controllerMemory"`
	TaskMemoryPool   Bytes   `yaml:"taskMemoryPool" json:"taskMemoryPool"`
	ExtraReserve     Bytes   `yaml:"extraReserve" json:"extraReserve"`
	TaskCPUPool      float64 `yaml:"taskCpuPool" json:"taskCpuPool"`
	TaskDiskPool     Bytes   `yaml:"taskDiskPool" json:"taskDiskPool"`
}
type Executor struct {
	Memory         Bytes    `yaml:"memory" json:"memory"`
	CPU            float64  `yaml:"cpu" json:"cpu"`
	MaxConcurrent  int      `yaml:"maxConcurrent" json:"maxConcurrent"`
	Timeout        Duration `yaml:"timeout" json:"timeout"`
	QueueTimeout   Duration `yaml:"queueTimeout" json:"queueTimeout"`
	PIDs           int64    `yaml:"pids" json:"pids"`
	WorkStorage    string   `yaml:"workStorage" json:"workStorage"`
	WorkBytes      Bytes    `yaml:"workBytes" json:"workBytes"`
	WorkInodes     int64    `yaml:"workInodes" json:"workInodes"`
	DiskPool       string   `yaml:"diskPool" json:"diskPool,omitempty"`
	TempBytes      Bytes    `yaml:"tempBytes" json:"tempBytes"`
	MaxInputBytes  Bytes    `yaml:"maxInputBytes" json:"maxInputBytes"`
	MaxOutputBytes Bytes    `yaml:"maxOutputBytes" json:"maxOutputBytes"`
	Threads        int      `yaml:"threads" json:"threads"`
	MinWarm        int      `yaml:"minWarm" json:"minWarm"`
	IdleTTL        Duration `yaml:"idleTtl" json:"idleTtl"`
	Placement      string   `yaml:"placement" json:"placement"`
	Remote         string   `yaml:"remote" json:"remote,omitempty"`
}
type Config struct {
	SchemaVersion int    `yaml:"schemaVersion" json:"schemaVersion"`
	Profile       string `yaml:"profile" json:"profile"`
	Resources     Budget `yaml:"resources" json:"resources"`
	Core          struct {
		GoMemoryTarget    Bytes    `yaml:"goMemoryTarget" json:"goMemoryTarget"`
		CPU               float64  `yaml:"cpu" json:"cpu"`
		MaxRequests       int      `yaml:"maxRequests" json:"maxRequests"`
		RequestTimeout    Duration `yaml:"requestTimeout" json:"requestTimeout"`
		ReadHeaderTimeout Duration `yaml:"readHeaderTimeout" json:"readHeaderTimeout"`
	} `yaml:"core" json:"core"`
	Database struct {
		ReadConnections    int      `yaml:"readConnections" json:"readConnections"`
		CachePerConnection Bytes    `yaml:"cachePerConnection" json:"cachePerConnection"`
		BusyTimeout        Duration `yaml:"busyTimeout" json:"busyTimeout"`
	} `yaml:"database" json:"database"`
	// Assets is an initialization value only. Resolve never enables scan from it.
	Assets struct {
		Antivirus struct {
			Enabled *bool `yaml:"enabled" json:"enabled,omitempty"`
		} `yaml:"antivirus" json:"antivirus"`
	} `yaml:"assets" json:"assets"`
	Executors map[string]Executor `yaml:"executors" json:"executors"`
}

func Preset(name string) (Config, error) {
	rows := map[string][8]int64{"compact": {1536, 256, 96, 1024, 160, 1024, 1, 2}, "standard": {3072, 384, 128, 2304, 256, 1536, 1, 4}, "balanced": {6144, 512, 128, 5120, 384, 2048, 2, 8}, "throughput": {12288, 1024, 192, 10240, 832, 3072, 3, 12}}
	r, ok := rows[name]
	if !ok {
		return Config{}, fmt.Errorf("unknown profile %q; auto must be resolved at installation", name)
	}
	c := Config{SchemaVersion: 1, Profile: name, Resources: Budget{MemoryBudget: Bytes(r[0]) * MiB, CoreMemory: Bytes(r[1]) * MiB, ControllerMemory: Bytes(r[2]) * MiB, TaskMemoryPool: Bytes(r[3]) * MiB, ExtraReserve: Bytes(r[4]) * MiB, TaskCPUPool: 3}, Executors: map[string]Executor{}}
	c.Resources.HostReserve = c.Resources.MemoryBudget / 3
	c.Resources.TaskDiskPool = 8 * 1024 * MiB
	if name == "compact" {
		c.Resources.TaskCPUPool = 1.5
	}
	if name == "throughput" {
		c.Resources.TaskCPUPool = 7
	}
	c.Core.GoMemoryTarget = c.Resources.CoreMemory * 5 / 8
	c.Core.CPU = 0.75
	c.Resources.ControllerCPU = 0.25
	if name == "compact" {
		c.Core.CPU = 0.375
		c.Resources.ControllerCPU = 0.125
	}
	c.Core.MaxRequests = map[string]int{"compact": 64, "standard": 128, "balanced": 256, "throughput": 512}[name]
	c.Core.RequestTimeout = Duration(120 * time.Second)
	c.Core.ReadHeaderTimeout = Duration(10 * time.Second)
	c.Database.ReadConnections = int(r[7])
	c.Database.CachePerConnection = 4 * MiB
	c.Database.BusyTimeout = Duration(5 * time.Second)
	base := Executor{Memory: 384 * MiB, CPU: 0.5, MaxConcurrent: 1, Timeout: Duration(time.Minute), QueueTimeout: Duration(30 * time.Minute), PIDs: 128, WorkStorage: "tmpfs", WorkBytes: 128 * MiB, WorkInodes: 20000, TempBytes: 32 * MiB, MaxInputBytes: 48 * MiB, MaxOutputBytes: 96 * MiB, Threads: 1, Placement: "local"}
	for _, kind := range []string{"build", "render", "media", "inspect", "scan", "upload"} {
		c.Executors[kind] = base
	}
	b := base
	b.Memory = Bytes(r[5]) * MiB
	b.CPU = 1.5
	b.MaxConcurrent = int(r[6])
	b.Timeout = Duration(10 * time.Minute)
	b.WorkBytes = 256 * MiB
	c.Executors["build"] = b
	m := base
	m.Memory = 768 * MiB
	m.WorkBytes = 192 * MiB
	m.Timeout = Duration(2 * time.Minute)
	m.MaxInputBytes = 17 * MiB
	c.Executors["media"] = m
	i := base
	i.MaxInputBytes = 201 * MiB
	i.MaxOutputBytes = MiB
	i.WorkBytes = 224 * MiB
	c.Executors["inspect"] = i
	s := base
	s.Memory = 2048 * MiB
	s.Timeout = Duration(2 * time.Minute)
	s.MaxInputBytes = 201 * MiB
	s.MaxOutputBytes = MiB
	s.WorkBytes = 224 * MiB
	c.Executors["scan"] = s
	u := base
	u.Memory = 256 * MiB
	u.Timeout = Duration(15 * time.Minute)
	u.MaxInputBytes = 601 * MiB
	u.MaxOutputBytes = 2 * MiB
	u.WorkStorage = "disk"
	u.WorkBytes = 1024 * MiB
	u.DiskPool = "upload"
	c.Executors["upload"] = u
	return c, nil
}

// Resolve applies strict YAML over a preset, then a deliberately finite set of
// resource-only environment overrides. Scan policy is never an environment knob.
func Resolve(input []byte, env map[string]string, scanEnabled bool) (Config, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(input, &root); err != nil {
		return Config{}, err
	}
	profile := "balanced"
	if len(root.Content) > 0 {
		n := root.Content[0]
		if n.Kind != yaml.MappingNode {
			return Config{}, fmt.Errorf("configuration must be a mapping")
		}
		for i := 0; i < len(n.Content); i += 2 {
			if n.Content[i].Value == "profile" {
				profile = n.Content[i+1].Value
			}
		}
	}
	c, err := Preset(profile)
	if err != nil {
		return c, err
	}
	// yaml.v3 replaces values within maps, so seed each executor mapping explicitly.
	var patch struct {
		Executors map[string]yaml.Node `yaml:"executors"`
	}
	if err = yaml.Unmarshal(input, &patch); err != nil {
		return c, err
	}
	d := yaml.NewDecoder(bytes.NewReader(input))
	d.KnownFields(true)
	if err = d.Decode(&c); err != nil && err != io.EOF {
		return c, err
	}
	var trailing any
	if err = d.Decode(&trailing); err != io.EOF {
		return c, fmt.Errorf("only one YAML document is allowed")
	}
	defaults, _ := Preset(profile)
	for k, n := range patch.Executors {
		b, ok := defaults.Executors[k]
		if !ok {
			return c, fmt.Errorf("unknown executor %q", k)
		}
		raw, e := yaml.Marshal(n)
		if e != nil {
			return c, e
		}
		dec := yaml.NewDecoder(bytes.NewReader(raw))
		dec.KnownFields(true)
		if e = dec.Decode(&b); e != nil {
			return c, e
		}
		c.Executors[k] = b
	}
	for key, value := range env {
		if value == "" {
			continue
		}
		var target *Bytes
		switch key {
		case "SEDGE_MEMORY_BUDGET":
			target = &c.Resources.MemoryBudget
		case "SEDGE_CORE_MEMORY":
			target = &c.Resources.CoreMemory
		case "SEDGE_CONTROLLER_MEMORY":
			target = &c.Resources.ControllerMemory
		case "SEDGE_TASK_MEMORY_POOL":
			target = &c.Resources.TaskMemoryPool
		case "SEDGE_HOST_RESERVE":
			target = &c.Resources.HostReserve
		case "SEDGE_GO_MEMORY_TARGET":
			target = &c.Core.GoMemoryTarget
		case "SEDGE_CORE_CPU", "SEDGE_CONTROLLER_CPU":
			v, e := strconv.ParseFloat(value, 64)
			if e != nil {
				return c, e
			}
			if key == "SEDGE_CORE_CPU" {
				c.Core.CPU = v
			} else {
				c.Resources.ControllerCPU = v
			}
		case "SEDGE_CORE_MAX_REQUESTS":
			v, e := strconv.Atoi(value)
			if e != nil {
				return c, e
			}
			c.Core.MaxRequests = v
		case "SEDGE_CORE_REQUEST_TIMEOUT", "SEDGE_CORE_READ_HEADER_TIMEOUT":
			var v Duration
			if e := v.UnmarshalYAML(&yaml.Node{Value: value}); e != nil {
				return c, e
			}
			if key == "SEDGE_CORE_REQUEST_TIMEOUT" {
				c.Core.RequestTimeout = v
			} else {
				c.Core.ReadHeaderTimeout = v
			}
		case "SEDGE_TASK_CPU_POOL":
			v, e := strconv.ParseFloat(value, 64)
			if e != nil {
				return c, e
			}
			c.Resources.TaskCPUPool = v
		default:
			return c, fmt.Errorf("unsupported resource override %q", key)
		}
		if target != nil {
			if err = target.UnmarshalYAML(&yaml.Node{Value: value}); err != nil {
				return c, err
			}
		}
	}
	return c, c.Validate(scanEnabled)
}

func (c Config) Validate(scanEnabled bool) error {
	if c.SchemaVersion != 1 {
		return fmt.Errorf("unsupported resource schema")
	}
	r := c.Resources

	if !finitePositive(c.Core.CPU) || !finitePositive(r.ControllerCPU) || c.Core.MaxRequests < 1 || c.Core.MaxRequests > 65536 || c.Core.RequestTimeout < Duration(time.Millisecond) || c.Core.ReadHeaderTimeout < Duration(time.Millisecond) {
		return fmt.Errorf("invalid core request or CPU limits")
	}
	if r.MemoryBudget <= 0 || r.HostReserve < 0 || r.CoreMemory <= 0 || r.ControllerMemory <= 0 || r.TaskMemoryPool <= 0 || r.ExtraReserve < 0 || !finitePositive(r.TaskCPUPool) {
		return fmt.Errorf("invalid resource budget")
	}
	remaining := r.MemoryBudget
	for _, v := range []Bytes{r.CoreMemory, r.ControllerMemory, r.TaskMemoryPool, r.ExtraReserve} {
		if v > remaining {
			return fmt.Errorf("instance memory budget is oversubscribed")
		}
		remaining -= v
	}
	if c.Core.GoMemoryTarget <= 0 || c.Core.GoMemoryTarget >= r.CoreMemory {
		return fmt.Errorf("Go soft target must leave native memory headroom")
	}
	if c.Database.ReadConnections < 1 || c.Database.ReadConnections > 64 || c.Database.CachePerConnection <= 0 || c.Database.BusyTimeout <= 0 {
		return fmt.Errorf("invalid database resource settings")
	}
	if c.Database.CachePerConnection > r.CoreMemory/Bytes(c.Database.ReadConnections+1) {
		return fmt.Errorf("database caches exceed core memory")
	}
	for k, e := range c.Executors {
		if k == "scan" && !scanEnabled {
			continue
		}
		if e.Placement != "local" && e.Placement != "remote" {
			return fmt.Errorf("executor %s invalid placement", k)
		}
		if e.Placement == "remote" && e.Remote == "" {
			return fmt.Errorf("executor %s needs an explicit remote controller name", k)
		}
		if e.Memory <= 0 || (e.Placement == "local" && e.Memory > r.TaskMemoryPool) || !finitePositive(e.CPU) || (e.Placement == "local" && e.CPU > r.TaskCPUPool) || e.MaxConcurrent < 1 || e.PIDs < 8 || e.PIDs > 4096 || e.Timeout <= 0 || e.QueueTimeout <= 0 {
			return fmt.Errorf("executor %s cannot be admitted", k)
		}
		if e.WorkStorage != "tmpfs" && e.WorkStorage != "disk" {
			return fmt.Errorf("executor %s invalid work storage", k)
		}
		if e.WorkStorage == "disk" && (e.DiskPool == "" || r.TaskDiskPool <= 0) {
			return fmt.Errorf("executor %s disk requires an explicit bounded disk pool", k)
		}
		if e.WorkBytes <= 0 || e.WorkInodes < 100 || e.TempBytes <= 0 || e.TempBytes >= e.Memory {
			return fmt.Errorf("executor %s invalid work limits", k)
		}
		if e.WorkStorage == "tmpfs" && (e.WorkBytes >= e.Memory || e.TempBytes >= e.Memory-e.WorkBytes) {
			return fmt.Errorf("executor %s tmpfs leaves no process memory", k)
		}
		if e.MaxInputBytes <= 0 || e.MaxOutputBytes <= 0 || e.MaxInputBytes > 1<<30 || e.MaxOutputBytes > 1<<30 {
			return fmt.Errorf("executor %s invalid stream limits", k)
		}
		if e.Threads < 1 || e.Threads > 256 || e.MinWarm < 0 || e.MinWarm > e.MaxConcurrent || e.IdleTTL < 0 {
			return fmt.Errorf("executor %s invalid thread/warm pool settings", k)
		}
		if k != "render" && (e.MinWarm != 0 || e.IdleTTL != 0) {
			return fmt.Errorf("executor %s cannot reuse untrusted or side-effecting processes", k)
		}
	}
	for _, k := range []string{"build", "render", "media", "inspect", "upload"} {
		if _, ok := c.Executors[k]; !ok {
			return fmt.Errorf("missing executor %s", k)
		}
	}
	if scanEnabled {
		if _, ok := c.Executors["scan"]; !ok {
			return fmt.Errorf("scan policy needs an executor")
		}
	}
	var warmMemory Bytes
	var warmCPU float64
	for _, e := range c.Executors {
		if e.Placement == "local" {
			warmMemory += e.Memory * Bytes(e.MinWarm)
			warmCPU += e.CPU * float64(e.MinWarm)
		}
	}
	if warmMemory > r.TaskMemoryPool || warmCPU > r.TaskCPUPool {
		return fmt.Errorf("minimum warm instances exceed shared budget")
	}
	for k, e := range c.Executors {
		if e.Placement != "local" || k == "scan" && !scanEnabled || e.MinWarm > 0 {
			continue
		}
		if e.Memory > r.TaskMemoryPool-warmMemory || e.CPU > r.TaskCPUPool-warmCPU {
			return fmt.Errorf("minimum warm reserve prevents %s admission", k)
		}
	}
	return nil
}
func finitePositive(v float64) bool { return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) }
func (c Config) Revision() string {
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
