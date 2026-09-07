package resources

import (
	"os"
	"strings"
	"testing"
)

func files(values map[string]string) ReadFile {
	return func(path string) ([]byte, error) {
		v, ok := values[path]
		if !ok {
			return nil, os.ErrNotExist
		}
		return []byte(v), nil
	}
}
func TestCgroupV2AncestorQuotaAndCPUSet(t *testing.T) {
	values := map[string]string{"/proc/meminfo": "MemTotal: 33554432 kB\n", "/proc/self/cgroup": "0::/tenant/worker\n", "/proc/self/mountinfo": "29 23 0:26 / /sys/fs/cgroup rw - cgroup2 cgroup rw\n", "/sys/fs/cgroup/tenant/worker/memory.max": "max", "/sys/fs/cgroup/tenant/memory.max": "6442450944", "/sys/fs/cgroup/memory.max": "max", "/sys/fs/cgroup/tenant/worker/cpu.max": "max 100000", "/sys/fs/cgroup/tenant/cpu.max": "350000 100000", "/sys/fs/cgroup/tenant/worker/cpuset.cpus.effective": "2-3"}
	m, e := DetectLinux(files(values), 16)
	if e != nil {
		t.Fatal(e)
	}
	if m.Memory != 6144*MiB || m.CPUs != 2 || m.HostMemory != 32768*MiB || m.HostCPUs != 16 {
		t.Fatal(m)
	}
	proposal, e := Propose("auto", &m, Reservation{}, false)
	if e != nil || proposal.Config.Profile != "compact" {
		t.Fatal(proposal.Config.Profile, e)
	}
	values["/sys/fs/cgroup/tenant/worker/cpu.max"] = "50000 100000"
	m, e = DetectLinux(files(values), 16)
	if e != nil || m.CPUs != 0.5 {
		t.Fatal(m, e)
	}
	if _, e = Propose("auto", &m, Reservation{}, false); e == nil {
		t.Fatal("sub-core cgroup proposed full host resources")
	}
}
func TestCgroupV1QuotaMemoryAndNamespacedMount(t *testing.T) {
	values := map[string]string{"/proc/meminfo": "MemTotal: 16777216 kB\n", "/proc/self/cgroup": "2:cpu,cpuacct:/docker/fixture\n3:memory:/docker/fixture\n4:cpuset:/docker/fixture\n", "/proc/self/mountinfo": "21 1 0:3 /docker/fixture /sys/fs/cgroup/cpu rw - cgroup cgroup rw,cpu,cpuacct\n22 1 0:4 /docker/fixture /sys/fs/cgroup/memory rw - cgroup cgroup rw,memory\n23 1 0:5 /docker/fixture /sys/fs/cgroup/cpuset rw - cgroup cgroup rw,cpuset\n", "/sys/fs/cgroup/cpu/cpu.cfs_quota_us": "200000", "/sys/fs/cgroup/cpu/cpu.cfs_period_us": "100000", "/sys/fs/cgroup/memory/memory.limit_in_bytes": "3221225472", "/sys/fs/cgroup/cpuset/cpuset.cpus": "0-3,6,8-9"}
	m, e := DetectLinux(files(values), 12)
	if e != nil || m.Memory != 3072*MiB || m.CPUs != 2 {
		t.Fatal(m, e)
	}
	values["/proc/self/cgroup"] = "2:cpu,cpuacct:/\n3:memory:/\n4:cpuset:/\n"
	m, e = DetectLinux(files(values), 12)
	if e != nil || m.CPUs != 2 {
		t.Fatal("namespace root", m, e)
	}
	values["/sys/fs/cgroup/cpu/cpu.cfs_quota_us"] = "-1"
	values["/sys/fs/cgroup/memory/memory.limit_in_bytes"] = "9223372036854771712"
	m, e = DetectLinux(files(values), 12)
	if e != nil || m.Memory != 16384*MiB || m.CPUs != 7 {
		t.Fatal("unlimited sentinel", m, e)
	}
}
func TestInvalidCgroupEvidenceFailsClosed(t *testing.T) {
	baseline := map[string]string{"/proc/meminfo": "MemTotal: 8388608 kB", "/proc/self/cgroup": "0::/", "/proc/self/mountinfo": "29 23 0:26 / /sys/fs/cgroup rw - cgroup2 cgroup rw"}
	for _, item := range []struct{ path, value string }{{"/sys/fs/cgroup/memory.max", "nonsense"}, {"/sys/fs/cgroup/memory.max", "-1"}, {"/sys/fs/cgroup/cpu.max", "200000"}, {"/sys/fs/cgroup/cpu.max", "max 0"}, {"/sys/fs/cgroup/cpu.max", "-1 100000"}, {"/sys/fs/cgroup/cpuset.cpus.effective", "0-3,2"}, {"/proc/meminfo", "MemTotal: 8 MB"}, {"/proc/self/cgroup", "broken"}, {"/proc/self/mountinfo", ""}} {
		t.Run(strings.ReplaceAll(item.path, "/", "_"), func(t *testing.T) {
			values := map[string]string{}
			for k, v := range baseline {
				values[k] = v
			}
			values[item.path] = item.value
			if _, e := DetectLinux(files(values), 4); e == nil {
				t.Fatal("invalid hard limit ignored", item)
			}
		})
	}
	for _, raw := range []string{"", ",", "-1", "1-0", "1,,3", "0-2,2-4", "2147483648", "1-2-3"} {
		if _, e := ParseCPUSet(raw); e == nil {
			t.Fatal("invalid CPU set", raw)
		}
	}
}
