package resources

import (
	"strconv"
	"time"
)

// EnvironmentOverrides is the shared finite resource-only override surface for
// core, controller, and the installation configuration generator.
func EnvironmentOverrides(lookup func(string) string) map[string]string {
	out := map[string]string{}
	for _, key := range []string{"SEDGE_MEMORY_BUDGET", "SEDGE_CORE_MEMORY", "SEDGE_CONTROLLER_MEMORY", "SEDGE_TASK_MEMORY_POOL", "SEDGE_HOST_RESERVE", "SEDGE_GO_MEMORY_TARGET", "SEDGE_TASK_CPU_POOL", "SEDGE_CORE_CPU", "SEDGE_CONTROLLER_CPU", "SEDGE_CORE_MAX_REQUESTS", "SEDGE_CORE_REQUEST_TIMEOUT", "SEDGE_CORE_READ_HEADER_TIMEOUT"} {
		if value := lookup(key); value != "" {
			out[key] = value
		}
	}
	return out
}

// FrozenEnvironment prevents base Compose environment values from diverging
// from the same resolved YAML used to derive the container hard limits.
func FrozenEnvironment(c Config) map[string]string {
	return map[string]string{
		"SEDGE_MEMORY_BUDGET": HumanBytes(c.Resources.MemoryBudget), "SEDGE_CORE_MEMORY": HumanBytes(c.Resources.CoreMemory), "SEDGE_CONTROLLER_MEMORY": HumanBytes(c.Resources.ControllerMemory), "SEDGE_TASK_MEMORY_POOL": HumanBytes(c.Resources.TaskMemoryPool), "SEDGE_HOST_RESERVE": HumanBytes(c.Resources.HostReserve), "SEDGE_GO_MEMORY_TARGET": HumanBytes(c.Core.GoMemoryTarget), "SEDGE_TASK_CPU_POOL": strconv.FormatFloat(c.Resources.TaskCPUPool, 'f', -1, 64), "SEDGE_CORE_CPU": strconv.FormatFloat(c.Core.CPU, 'f', -1, 64), "SEDGE_CONTROLLER_CPU": strconv.FormatFloat(c.Resources.ControllerCPU, 'f', -1, 64), "SEDGE_CORE_MAX_REQUESTS": strconv.Itoa(c.Core.MaxRequests), "SEDGE_CORE_REQUEST_TIMEOUT": time.Duration(c.Core.RequestTimeout).String(), "SEDGE_CORE_READ_HEADER_TIMEOUT": time.Duration(c.Core.ReadHeaderTimeout).String(),
	}
}
