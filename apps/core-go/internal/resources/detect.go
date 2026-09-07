package resources

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// Machine reports hard visible capacity, not currently free memory. Shared
// workload reservations are explicit installation inputs rather than guesses.
type Machine struct {
	HostMemory Bytes    `json:"hostMemory"`
	Memory     Bytes    `json:"effectiveMemory"`
	HostCPUs   float64  `json:"hostCpus"`
	CPUs       float64  `json:"effectiveCpus"`
	Limits     []string `json:"limits"`
}
type ReadFile func(string) ([]byte, error)

func Detect() (Machine, error) {
	switch runtime.GOOS {
	case "linux":
		return DetectLinux(os.ReadFile, float64(runtime.NumCPU()))
	case "darwin":
		raw, e := exec.Command("sysctl", "-n", "hw.memsize").Output()
		if e != nil {
			return Machine{}, fmt.Errorf("cannot read host memory")
		}
		size, e := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
		if e != nil || size <= 0 {
			return Machine{}, fmt.Errorf("invalid host memory")
		}
		cpu := float64(runtime.NumCPU())
		return Machine{HostMemory: Bytes(size), Memory: Bytes(size), HostCPUs: cpu, CPUs: cpu, Limits: []string{"host"}}, nil
	default:
		return Machine{}, fmt.Errorf("automatic resource detection is unsupported on %s; choose an explicit profile", runtime.GOOS)
	}
}
func DetectLinux(read ReadFile, hostCPU float64) (Machine, error) {
	if !finitePositive(hostCPU) {
		return Machine{}, fmt.Errorf("invalid visible host CPU count")
	}
	raw, e := read("/proc/meminfo")
	if e != nil {
		return Machine{}, fmt.Errorf("host memory unavailable")
	}
	var memory Bytes
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == "MemTotal:" {
			if len(fields) != 3 || fields[2] != "kB" {
				return Machine{}, fmt.Errorf("invalid host memory units")
			}
			n, e := strconv.ParseInt(fields[1], 10, 64)
			if e != nil || n <= 0 || n > math.MaxInt64/1024 {
				return Machine{}, fmt.Errorf("invalid host memory")
			}
			memory = Bytes(n * 1024)
		}
	}
	if memory == 0 {
		return Machine{}, fmt.Errorf("host memory missing")
	}
	machine := Machine{HostMemory: memory, Memory: memory, HostCPUs: hostCPU, CPUs: hostCPU, Limits: []string{"host"}}
	members, e := read("/proc/self/cgroup")
	if e != nil {
		return Machine{}, fmt.Errorf("cgroup membership unavailable")
	}
	memberships := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(members)), "\n") {
		if line == "" {
			continue
		}
		p := strings.SplitN(line, ":", 3)
		if len(p) != 3 || !strings.HasPrefix(p[2], "/") {
			return Machine{}, fmt.Errorf("invalid cgroup membership")
		}
		if p[1] == "" {
			memberships["v2"] = p[2]
		} else {
			for _, controller := range strings.Split(p[1], ",") {
				memberships[controller] = p[2]
			}
		}
	}
	mounts, e := read("/proc/self/mountinfo")
	if e != nil {
		return Machine{}, fmt.Errorf("cgroup mounts unavailable")
	}
	found := map[string]bool{}
	for _, line := range strings.Split(string(mounts), "\n") {
		pair := strings.SplitN(line, " - ", 2)
		if len(pair) != 2 {
			continue
		}
		before, after := strings.Fields(pair[0]), strings.Fields(pair[1])
		if len(before) < 5 || len(after) < 3 {
			continue
		}
		kind := after[0]
		if kind != "cgroup" && kind != "cgroup2" {
			continue
		}
		mountRoot, mountPoint := unescapeMount(before[3]), unescapeMount(before[4])
		controllers := strings.Split(after[2], ",")
		if kind == "cgroup2" {
			controllers = []string{"v2"}
		}
		for _, controller := range controllers {
			membership, ok := memberships[controller]
			if !ok || controller != "v2" && controller != "memory" && controller != "cpu" && controller != "cpuset" {
				continue
			}
			leaf, e := cgroupLeaf(mountRoot, mountPoint, membership)
			if e != nil {
				return Machine{}, e
			}
			found[controller] = true
			for path := leaf; ; path = filepath.Dir(path) {
				if e = applyCgroup(read, &machine, path, controller); e != nil {
					return Machine{}, e
				}
				if path == filepath.Clean(mountPoint) {
					break
				}
			}
		}
	}
	for _, controller := range []string{"v2", "memory", "cpu", "cpuset"} {
		if _, ok := memberships[controller]; ok && !found[controller] {
			return Machine{}, fmt.Errorf("cgroup %s hierarchy is not visible", controller)
		}
	}
	return machine, nil
}
func unescapeMount(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}
func cgroupLeaf(root, mount, membership string) (string, error) {
	root, mount, membership = filepath.Clean(root), filepath.Clean(mount), filepath.Clean(membership)
	if !filepath.IsAbs(root) || !filepath.IsAbs(mount) || !filepath.IsAbs(membership) {
		return "", fmt.Errorf("invalid cgroup path")
	}
	var relative string
	switch {
	case membership == "/":
		relative = "" // A cgroup namespace exposes its membership at the mount root.
	case root == "/":
		relative = strings.TrimPrefix(membership, "/")
	case membership == root:
		relative = ""
	case strings.HasPrefix(membership, root+"/"):
		relative = strings.TrimPrefix(membership, root+"/")
	default:
		return "", fmt.Errorf("cgroup hierarchy mapping unavailable")
	}
	return filepath.Join(mount, relative), nil
}
func optional(read ReadFile, path string) (string, bool, error) {
	b, e := read(path)
	if os.IsNotExist(e) {
		return "", false, nil
	}
	if e != nil {
		return "", false, fmt.Errorf("cgroup limit unavailable: %s", path)
	}
	return strings.TrimSpace(string(b)), true, nil
}
func applyCgroup(read ReadFile, m *Machine, path, controller string) error {
	if controller == "v2" || controller == "memory" {
		name := "memory.max"
		if controller == "memory" {
			name = "memory.limit_in_bytes"
		}
		raw, ok, e := optional(read, filepath.Join(path, name))
		if e != nil {
			return e
		}
		if ok && raw != "max" {
			n, e := strconv.ParseUint(raw, 10, 64)
			if e != nil || n == 0 {
				return fmt.Errorf("invalid cgroup memory limit")
			}
			if n < uint64(m.Memory) {
				m.Memory = Bytes(n)
				m.Limits = append(m.Limits, filepath.Join(path, name))
			}
		}
	}
	if controller == "v2" {
		raw, ok, e := optional(read, filepath.Join(path, "cpu.max"))
		if e != nil {
			return e
		}
		if ok {
			fields := strings.Fields(raw)
			if len(fields) != 2 {
				return fmt.Errorf("invalid cgroup v2 CPU limit")
			}
			period, e := strconv.ParseInt(fields[1], 10, 64)
			if e != nil || period <= 0 {
				return fmt.Errorf("invalid cgroup CPU period")
			}
			if fields[0] != "max" {
				quota, e := strconv.ParseInt(fields[0], 10, 64)
				if e != nil || quota <= 0 {
					return fmt.Errorf("invalid cgroup CPU quota")
				}
				m.limitCPU(float64(quota)/float64(period), filepath.Join(path, "cpu.max"))
			}
		}
	}
	if controller == "cpu" {
		quota, qok, e := optional(read, filepath.Join(path, "cpu.cfs_quota_us"))
		if e != nil {
			return e
		}
		period, pok, e := optional(read, filepath.Join(path, "cpu.cfs_period_us"))
		if e != nil {
			return e
		}
		if qok != pok {
			return fmt.Errorf("incomplete cgroup v1 CPU limit")
		}
		if qok {
			q, e := strconv.ParseInt(quota, 10, 64)
			p, pe := strconv.ParseInt(period, 10, 64)
			if e != nil || pe != nil || q != -1 && q <= 0 || p <= 0 {
				return fmt.Errorf("invalid cgroup v1 CPU limit")
			}
			if q > 0 {
				m.limitCPU(float64(q)/float64(p), filepath.Join(path, "cpu.cfs_quota_us"))
			}
		}
	}
	if controller == "v2" || controller == "cpuset" {
		name := "cpuset.cpus.effective"
		if controller == "cpuset" {
			name = "cpuset.cpus"
		}
		raw, ok, e := optional(read, filepath.Join(path, name))
		if e != nil {
			return e
		}
		if ok && raw != "" {
			cpus, e := ParseCPUSet(raw)
			if e != nil {
				return e
			}
			m.limitCPU(float64(cpus), filepath.Join(path, name))
		}
	}
	return nil
}
func (m *Machine) limitCPU(n float64, source string) {
	if n < m.CPUs {
		m.CPUs = n
		m.Limits = append(m.Limits, source)
	}
}

// ParseCPUSet counts disjoint inclusive ranges without allocating per-CPU maps.
func ParseCPUSet(raw string) (int64, error) {
	var total, end int64
	end = -1
	for _, part := range strings.Split(raw, ",") {
		rangeParts := strings.Split(part, "-")
		if len(rangeParts) < 1 || len(rangeParts) > 2 {
			return 0, fmt.Errorf("invalid cgroup CPU set")
		}
		start, e := strconv.ParseInt(rangeParts[0], 10, 32)
		if e != nil || start < 0 || start <= end {
			return 0, fmt.Errorf("invalid cgroup CPU set")
		}
		last := start
		if len(rangeParts) == 2 {
			last, e = strconv.ParseInt(rangeParts[1], 10, 32)
			if e != nil || last < start {
				return 0, fmt.Errorf("invalid cgroup CPU set")
			}
		}
		total += last - start + 1
		end = last
	}
	if total == 0 {
		return 0, fmt.Errorf("empty cgroup CPU set")
	}
	return total, nil
}
