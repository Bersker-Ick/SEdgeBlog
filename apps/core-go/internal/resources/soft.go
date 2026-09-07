package resources

// SameExecutionLimits ignores only scheduler concurrency and idle retention.
// Every field affecting an executing process remains an immutable comparison.
func SameExecutionLimits(a, b Executor) bool {
	a.MaxConcurrent, b.MaxConcurrent = 0, 0
	a.IdleTTL, b.IdleTTL = 0, 0
	return a == b
}

// HardRevision identifies settings that require a controller restart.
func (c Config) HardRevision() string {
	copy := c
	copy.Executors = make(map[string]Executor, len(c.Executors))
	for kind, limits := range c.Executors {
		limits.MaxConcurrent, limits.IdleTTL = 0, 0
		copy.Executors[kind] = limits
	}
	return copy.Revision()
}
