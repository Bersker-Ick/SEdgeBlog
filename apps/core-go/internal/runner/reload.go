package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
)

const maxSoftResourceRevisions = 128

type softLimits struct {
	MaxConcurrent int                `json:"maxConcurrent"`
	IdleTTL       resources.Duration `json:"idleTtl"`
}
type softPolicy struct {
	Revision  string                `json:"revision"`
	Executors map[string]softLimits `json:"executors"`
}
type softHistory struct {
	SchemaVersion int          `json:"schemaVersion"`
	HardRevision  string       `json:"hardRevision"`
	Policies      []softPolicy `json:"policies"`
}

func policyOf(cfg resources.Config) softPolicy {
	p := softPolicy{Revision: cfg.Revision(), Executors: map[string]softLimits{}}
	for kind, e := range cfg.Executors {
		p.Executors[kind] = softLimits{e.MaxConcurrent, e.IdleTTL}
	}
	return p
}
func policyConfig(base resources.Config, p softPolicy) resources.Config {
	copy := base
	copy.Executors = make(map[string]resources.Executor, len(base.Executors))
	for kind, e := range base.Executors {
		v := p.Executors[kind]
		e.MaxConcurrent, e.IdleTTL = v.MaxConcurrent, v.IdleTTL
		copy.Executors[kind] = e
	}
	return copy
}
func (c *Controller) openResourceHistory() error {
	var history softHistory
	path := filepath.Join(c.cfg.Root, "resource-history.json")
	e := readJSON(path, &history)
	if e != nil && !os.IsNotExist(e) {
		return e
	}
	c.resourcePolicies = map[string]softPolicy{}
	if e == nil {
		if history.SchemaVersion != 1 || len(history.Policies) > maxSoftResourceRevisions || !digestPattern.MatchString(history.HardRevision) {
			return fail(500, "INVALID_RESOURCE_HISTORY")
		}
		if history.HardRevision == c.cfg.Resources.HardRevision() {
			for _, p := range history.Policies {
				cfg := policyConfig(c.cfg.Resources, p)
				if len(p.Executors) != len(cfg.Executors) || cfg.Revision() != p.Revision || cfg.Validate(c.cfg.ScanEnabled) != nil {
					return fail(500, "INVALID_RESOURCE_HISTORY")
				}
				if _, duplicate := c.resourcePolicies[p.Revision]; duplicate {
					return fail(500, "INVALID_RESOURCE_HISTORY")
				}
				c.resourcePolicies[p.Revision] = p
			}
		}
	}
	return c.persistResourcePolicy(c.cfg.Resources)
}

// persistResourcePolicy writes before publication; a failed write cannot expose
// a revision that is unavailable after a controller restart.
func (c *Controller) persistResourcePolicy(cfg resources.Config) error {
	policy := policyOf(cfg)
	if _, exists := c.resourcePolicies[policy.Revision]; !exists && len(c.resourcePolicies) >= maxSoftResourceRevisions {
		return fail(409, "RESOURCE_HISTORY_FULL")
	}
	policies := make(map[string]softPolicy, len(c.resourcePolicies)+1)
	for revision, p := range c.resourcePolicies {
		policies[revision] = p
	}
	policies[policy.Revision] = policy
	keys := make([]string, 0, len(policies))
	for key := range policies {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	history := softHistory{SchemaVersion: 1, HardRevision: cfg.HardRevision(), Policies: make([]softPolicy, 0, len(keys))}
	for _, key := range keys {
		history.Policies = append(history.Policies, policies[key])
	}
	if e := atomicJSON(filepath.Join(c.cfg.Root, "resource-history.json"), history); e != nil {
		return e
	}
	c.resourcePolicies = policies
	return nil
}
func (c *Controller) compatibleRevisionsLocked() []string {
	out := make([]string, 0, len(c.resourcePolicies))
	for revision := range c.resourcePolicies {
		out = append(out, revision)
	}
	sort.Strings(out)
	return out
}
func (c *Controller) ResourceRevision() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg.Resources.Revision()
}

// ReloadResources accepts only maxConcurrent and idleTtl. Running attempts keep
// their original receipt and container limits; admission uses the new targets.
func (c *Controller) ReloadResources(next resources.Config) error {
	raw, e := json.Marshal(next)
	if e != nil {
		return e
	}
	var owned resources.Config
	if e = json.Unmarshal(raw, &owned); e != nil {
		return e
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return fail(503, "RUNNER_CLOSED")
	}
	if e = owned.Validate(c.cfg.ScanEnabled); e != nil {
		return e
	}
	if owned.HardRevision() != c.cfg.Resources.HardRevision() {
		return fail(409, "RESOURCE_RESTART_REQUIRED")
	}
	for kind, limits := range owned.Executors {
		if warmEnabled(limits) && limits.Placement == "local" {
			if c.cfg.Templates[kind].WarmProtocol != "render-unix-v1" {
				return fail(400, "WARM_TEMPLATE_REQUIRED")
			}
			if _, ok := c.engine.(WarmEngine); !ok {
				return fail(400, "WARM_ENGINE_REQUIRED")
			}
		}
	}
	if e = c.persistResourcePolicy(owned); e != nil {
		return e
	}
	c.cfg.Resources = owned
	return nil
}
