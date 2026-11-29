package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
)

type WarmRecord struct {
	ID               string             `json:"id"`
	Container        string             `json:"container"`
	InstanceID       string             `json:"instanceId"`
	Kind             string             `json:"kind"`
	ExecutorDigest   string             `json:"executorDigest"`
	ResourceRevision string             `json:"resourceRevision"`
	Image            string             `json:"image"`
	Limits           resources.Executor `json:"limits"`
	State            string             `json:"state"`
	JobKey           string             `json:"jobKey,omitempty"`
	CreatedAt        time.Time          `json:"createdAt"`
	LastUsed         time.Time          `json:"lastUsed"`
	NextCheckAt      time.Time          `json:"nextCheckAt,omitempty"`
	CompletedJobs    int                `json:"completedJobs"`
	DiskSlot         string             `json:"diskSlot,omitempty"`
	HostWorkPath     string             `json:"hostWorkPath,omitempty"`
}
type WarmEngine interface {
	CreateWarm(context.Context, WarmRecord) error
	WarmAction(context.Context, WarmRecord, string, string, string, io.Reader, io.Writer) error
}

func warmEnabled(e resources.Executor) bool { return e.MinWarm > 0 || e.IdleTTL > 0 }
func warmOwned(v Container, w WarmRecord) bool {
	return v.Labels["org.sedge.warm-slot"] == w.ID && v.Labels["org.sedge.instance"] == w.InstanceID && v.Labels["org.sedge.executor-digest"] == w.ExecutorDigest
}
func (c *Controller) openWarm() error {
	c.warm = map[string]WarmRecord{}
	c.warmActive = map[string]bool{}
	for k, e := range c.cfg.Resources.Executors {
		if !warmEnabled(e) || e.Placement != "local" {
			continue
		}
		if c.cfg.Templates[k].WarmProtocol != "render-unix-v1" {
			return fail(400, "WARM_TEMPLATE_REQUIRED")
		}
		if _, ok := c.engine.(WarmEngine); !ok {
			return fail(400, "WARM_ENGINE_REQUIRED")
		}
	}
	var reserve int64
	var cpus float64
	instances := len(c.cfg.Tokens)
	if instances < 1 {
		instances = 1
	}
	for _, e := range c.cfg.Resources.Executors {
		if e.Placement == "local" {
			reserve += int64(e.Memory) * int64(e.MinWarm) * int64(instances)
			cpus += e.CPU * float64(e.MinWarm*instances)
		}
	}
	for k, e := range c.cfg.Resources.Executors {
		if e.Placement != "local" || k == "scan" && !c.cfg.ScanEnabled || e.MinWarm > 0 {
			continue
		}
		if reserve+int64(e.Memory) > int64(c.cfg.Resources.Resources.TaskMemoryPool) || cpus+e.CPU > c.cfg.Resources.Resources.TaskCPUPool {
			return fail(400, "INSTANCE_WARM_RESERVE_EXCEEDS_BUDGET")
		}
	}
	entries, err := os.ReadDir(filepath.Join(c.cfg.Root, "warm"))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		var w WarmRecord
		if err = readJSON(filepath.Join(c.cfg.Root, "warm", entry.Name()), &w); err != nil || !digestPattern.MatchString(w.ID) || w.Container != "sedge-warm-"+w.ID || entry.Name() != w.ID+".json" || !identifier.MatchString(w.InstanceID) || w.Kind != "render" || !imagePattern.MatchString(w.Image) {
			return fail(500, "INVALID_WARM_RECEIPT")
		}
		// Recheck the container and fixed protocol before admitting another job.
		if w.State == "idle" {
			w.State = "creating"
		}
		c.warm[w.ID] = w
	}
	for _, r := range c.records {
		if r.WarmSlot == "" || r.ContainerRemoved {
			continue
		}
		w, ok := c.warm[r.WarmSlot]
		if !ok {
			return fail(500, "WARM_EXECUTION_SLOT_MISSING")
		}
		if w.JobKey != "" && w.JobKey != r.Key {
			return fail(500, "WARM_EXECUTION_CONFLICT")
		}
		w.JobKey = r.Key
		w.State = "busy"
		if err = c.saveWarmLocked(w); err != nil {
			return err
		}
	}
	return nil
}
func (c *Controller) saveWarmLocked(w WarmRecord) error {
	if err := atomicJSON(filepath.Join(c.cfg.Root, "warm", w.ID+".json"), w); err != nil {
		return err
	}
	c.warm[w.ID] = w
	return nil
}
func (c *Controller) warmReservationsLocked() (int64, float64) {
	var mem int64
	var cpu float64
	for _, w := range c.warm {
		if w.State != "removed" {
			mem += int64(w.Limits.Memory)
			cpu += w.Limits.CPU
		}
	}
	return mem, cpu
}
func (c *Controller) allReservationsLocked() (int64, float64) {
	mem, cpu := c.warmReservationsLocked()
	for _, r := range c.records {
		if r.WarmSlot == "" && r.State != Queued && (!r.State.terminal() || !r.ContainerRemoved) {
			mem += int64(r.Limits.Memory)
			cpu += r.Limits.CPU
		}
	}
	return mem, cpu
}
func (c *Controller) warmCountLocked(instance, kind string) int {
	n := 0
	for _, w := range c.warm {
		if w.InstanceID == instance && w.Kind == kind && w.State != "removed" {
			n++
		}
	}
	return n
}
func (c *Controller) newWarmLocked(ctx context.Context, instance, kind string) (bool, error) {
	e := c.cfg.Resources.Executors[kind]
	t := c.cfg.Templates[kind]
	mem, cpu := c.allReservationsLocked()
	if mem+int64(e.Memory) > int64(c.cfg.Resources.Resources.TaskMemoryPool) || cpu+e.CPU > c.cfg.Resources.Resources.TaskCPUPool || c.warmCountLocked(instance, kind) >= e.MaxConcurrent {
		return false, nil
	}
	seed := make([]byte, 32)
	if _, err := rand.Read(seed); err != nil {
		return false, err
	}
	id := hex.EncodeToString(seed)
	now := time.Now().UTC()
	w := WarmRecord{ID: id, Container: "sedge-warm-" + id, InstanceID: instance, Kind: kind, ExecutorDigest: t.ExecutorDigest, ResourceRevision: c.cfg.Resources.Revision(), Image: t.Image, Limits: e, State: "creating", CreatedAt: now, LastUsed: now}
	if e.WorkStorage == "disk" {
		r := warmDiskRecord(w)
		if !c.assignDiskLocked(&r) {
			return false, nil
		}
		w.DiskSlot = r.DiskSlot
		w.HostWorkPath = r.HostWorkPath
	}
	if err := c.saveWarmLocked(w); err != nil {
		if w.DiskSlot != "" {
			c.disks[w.DiskSlot].lease = ""
		}
		return false, err
	}
	c.launchWarmLocked(ctx, w, true)
	return true, nil
}
func warmDiskRecord(w WarmRecord) Record {
	return Record{Key: w.ID, DiskSlot: w.DiskSlot, HostWorkPath: w.HostWorkPath, Limits: w.Limits}
}
func (c *Controller) launchWarmLocked(ctx context.Context, w WarmRecord, fresh bool) {
	if c.warmActive[w.ID] {
		return
	}
	c.warmActive[w.ID] = true
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer func() { c.mu.Lock(); delete(c.warmActive, w.ID); c.mu.Unlock() }()
		c.reconcileWarm(ctx, w, fresh)
	}()
}
func (c *Controller) reconcileWarm(parent context.Context, w WarmRecord, fresh bool) {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	v, err := c.engine.Inspect(ctx, w.Container)
	if err != nil {
		c.warmRetry(w)
		return
	}
	if w.State == "stopping" {
		c.removeWarm(ctx, w)
		return
	}
	if !v.Exists {
		if !fresh {
			c.markWarmRemoved(w)
			return
		}
		if err = c.prepareDisk(warmDiskRecord(w)); err != nil {
			c.markWarmRemoved(w)
			return
		}
		engine, ok := c.engine.(WarmEngine)
		if !ok {
			c.warmRetry(w)
			return
		}
		if err = engine.CreateWarm(ctx, w); err != nil {
			c.warmRetry(w)
			return
		}
		v, err = c.engine.Inspect(ctx, w.Container)
		if err != nil || !v.Exists {
			c.warmRetry(w)
			return
		}
	}
	if !warmOwned(v, w) {
		c.warmRetry(w)
		return
	}
	if v.Status != "running" {
		c.removeWarm(ctx, w)
		return
	}
	engine, ok := c.engine.(WarmEngine)
	if !ok {
		c.warmRetry(w)
		return
	}
	// The fixed bridge checks the Unix service; a running PID alone is not ready.
	for {
		err = engine.WarmAction(ctx, w, "health", "", "", nil, io.Discard)
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			c.warmRetry(w)
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	current := c.warm[w.ID]
	if current.State == "stopping" || current.State == "busy" {
		return
	}
	current.State = "idle"
	current.LastUsed = time.Now().UTC()
	current.NextCheckAt = time.Time{}
	_ = c.saveWarmLocked(current)
}
func (c *Controller) warmRetry(w WarmRecord) {
	c.mu.Lock()
	defer c.mu.Unlock()
	current := c.warm[w.ID]
	if current.State == "removed" {
		return
	}
	current.NextCheckAt = time.Now().UTC().Add(5 * time.Second)
	_ = c.saveWarmLocked(current)
}
func (c *Controller) markWarmRemoved(w WarmRecord) {
	c.mu.Lock()
	defer c.mu.Unlock()
	current := c.warm[w.ID]
	if err := c.releaseDiskLocked(warmDiskRecord(current)); err != nil {
		current.State = "stopping"
		current.NextCheckAt = time.Now().UTC().Add(5 * time.Second)
	} else {
		current.State = "removed"
		current.JobKey = ""
	}
	_ = c.saveWarmLocked(current)
}
func (c *Controller) removeWarm(parent context.Context, w WarmRecord) error {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	v, err := c.engine.Inspect(ctx, w.Container)
	if err != nil {
		c.warmRetry(w)
		return err
	}
	if v.Exists {
		if !warmOwned(v, w) {
			c.warmRetry(w)
			return fail(409, "WARM_OWNERSHIP_MISMATCH")
		}
		if err = c.engine.Remove(ctx, w.Container); err != nil {
			c.warmRetry(w)
			return err
		}
	}
	c.markWarmRemoved(w)
	return nil
}
func (c *Controller) manageWarmLocked(ctx context.Context) error {
	now := time.Now()
	for _, w := range c.warm {
		if w.State == "removed" {
			referenced := c.warmActive[w.ID]
			for _, r := range c.records {
				if r.WarmSlot == w.ID && !r.ContainerRemoved {
					referenced = true
					break
				}
			}
			if !referenced {
				path := filepath.Join(c.cfg.Root, "warm", w.ID+".json")
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					return err
				}
				if err := syncDir(filepath.Dir(path)); err != nil {
					return err
				}
				delete(c.warm, w.ID)
			}
			continue
		}
		if w.State == "idle" {
			e, ok := c.cfg.Resources.Executors[w.Kind]
			t := c.cfg.Templates[w.Kind]
			outdated := !ok || !warmEnabled(e) || !resources.SameExecutionLimits(w.Limits, e) || w.ExecutorDigest != t.ExecutorDigest || w.Image != t.Image
			excess := c.warmCountLocked(w.InstanceID, w.Kind) > e.MinWarm
			if outdated || w.CompletedJobs >= 1000 || (excess && now.Sub(w.LastUsed) >= time.Duration(e.IdleTTL)) {
				w.State = "stopping"
				if err := c.saveWarmLocked(w); err != nil {
					return err
				}
				c.launchWarmLocked(ctx, w, false)
			}
		} else if (w.State == "creating" || w.State == "stopping") && !now.Before(w.NextCheckAt) {
			c.launchWarmLocked(ctx, w, false)
		}
	}
	for instance := range c.epochs {
		if _, ok := c.cfg.Tokens[instance]; !ok {
			continue
		}
		for kind, e := range c.cfg.Resources.Executors {
			if e.Placement != "local" || !warmEnabled(e) {
				continue
			}
			for c.warmCountLocked(instance, kind) < e.MinWarm {
				made, err := c.newWarmLocked(ctx, instance, kind)
				if err != nil {
					return err
				}
				if !made {
					break
				}
			}
		}
	}
	return nil
}
func (c *Controller) assignWarmLocked(r *Record) bool {
	var candidates []WarmRecord
	for _, w := range c.warm {
		if w.State == "idle" && w.InstanceID == r.Request.InstanceID && w.Kind == r.Request.Kind && w.ExecutorDigest == r.Request.ExecutorDigest && w.Image == r.Image && resources.SameExecutionLimits(w.Limits, r.Limits) {
			candidates = append(candidates, w)
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].LastUsed.Before(candidates[j].LastUsed) })
	if len(candidates) == 0 {
		return false
	}
	w := candidates[0]
	r.WarmSlot = w.ID
	r.Container = w.Container
	return true
}
func (c *Controller) bindWarmLocked(r Record) error {
	w := c.warm[r.WarmSlot]
	w.State = "busy"
	w.JobKey = r.Key
	return c.saveWarmLocked(w)
}
func (c *Controller) reapWarmPressureLocked(ctx context.Context) {
	for _, w := range c.warm {
		if w.State == "idle" && c.warmCountLocked(w.InstanceID, w.Kind) > c.cfg.Resources.Executors[w.Kind].MinWarm {
			w.State = "stopping"
			if c.saveWarmLocked(w) == nil {
				c.launchWarmLocked(ctx, w, false)
			}
		}
	}
}

func (c *Controller) executeWarm(parent context.Context, r Record) {
	c.mu.Lock()
	w, ok := c.warm[r.WarmSlot]
	current := c.records[r.Key]
	c.mu.Unlock()
	if !ok {
		c.uncertain(r, "WARM_SLOT_UNAVAILABLE")
		return
	}
	if current.CancelRequested {
		c.finishRemoved(parent, r, Cancelled, "CANCELLED")
		return
	}
	base := time.Now().UTC()
	if r.StartedAt != nil {
		base = *r.StartedAt
	}
	ctx, cancel := context.WithDeadline(parent, base.Add(time.Duration(r.Limits.Timeout)))
	defer cancel()
	if ctx.Err() != nil {
		if parent.Err() == nil {
			c.finishRemoved(parent, r, Failed, "EXECUTION_TIMEOUT")
		}
		return
	}
	v, err := c.engine.Inspect(ctx, w.Container)
	if err != nil {
		if ctx.Err() != nil && parent.Err() == nil {
			c.finishRemoved(parent, r, Failed, "EXECUTION_TIMEOUT")
			return
		}
		c.uncertain(r, "WARM_EXECUTION_UNCONFIRMED")
		return
	}
	if !v.Exists || v.Status != "running" {
		c.finishRemoved(parent, r, Failed, "WARM_EXECUTOR_LOST")
		return
	}
	if !warmOwned(v, w) {
		c.uncertain(r, "WARM_OWNERSHIP_MISMATCH")
		return
	}
	if r.StartedAt == nil {
		c.mu.Lock()
		current = c.records[r.Key]
		current.StartedAt = &base
		current.State = Running
		err = c.saveLocked(current)
		c.mu.Unlock()
		if err != nil {
			return
		}
		r = current
	}
	input, err := os.Open(c.blobPath(r.Request.InstanceID, r.Request.InputDigest))
	if err != nil {
		c.finishRemoved(parent, r, Failed, "INPUT_BLOB_UNAVAILABLE")
		return
	}
	defer input.Close()
	receiver, err := newReceiver(c.outputPath(r.Key), int64(r.Limits.MaxOutputBytes))
	if err != nil {
		c.uncertain(r, "OUTPUT_STORAGE_UNAVAILABLE")
		return
	}
	defer receiver.abort()
	engine := c.engine.(WarmEngine)
	// execute is idempotent at the trusted warm service: a repeated key/digest
	// returns its frozen output; a persisted running/unknown job is never replayed.
	err = engine.WarmAction(ctx, w, "execute", r.Key, r.Request.InputDigest, input, receiver)
	if parent.Err() != nil {
		return
	}
	if ctx.Err() != nil {
		c.finishRemoved(parent, r, Failed, "EXECUTION_TIMEOUT")
		return
	}
	if err != nil {
		var executionError *Error
		if errors.As(err, &executionError) {
			switch executionError.Code {
			case "WARM_RENDER_FAILED", "WARM_INPUT_INVALID", "WARM_INPUT_CONFLICT", "WARM_OUTPUT_LIMIT":
				c.finishRemoved(parent, r, Failed, executionError.Code)
				return
			}
		}
		c.uncertain(r, "WARM_EXECUTION_UNCONFIRMED")
		return
	}
	h, err := receiver.commit()
	if err != nil {
		c.finishRemoved(parent, r, Failed, "INVALID_EXECUTOR_OUTPUT")
		return
	}
	c.finishSuccess(parent, r, h)
}
func (c *Controller) cleanupWarmJob(ctx context.Context, r Record) {
	c.mu.Lock()
	w, ok := c.warm[r.WarmSlot]
	c.mu.Unlock()
	if !ok {
		c.mu.Lock()
		current := c.records[r.Key]
		current.ContainerRemoved = true
		if err := c.saveLocked(current); err != nil {
			slog.Error("runner: failed to persist missing-warm-slot cleanup", "key", r.Key, "error", err)
		}
		c.mu.Unlock()
		return
	}
	v, err := c.engine.Inspect(ctx, w.Container)
	if err == nil && v.Exists && !warmOwned(v, w) {
		err = fail(409, "WARM_OWNERSHIP_MISMATCH")
	}
	if err == nil && v.Exists {
		engine, ok := c.engine.(WarmEngine)
		if !ok {
			err = fail(409, "WARM_ENGINE_REQUIRED")
		} else {
			actionCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			err = engine.WarmAction(actionCtx, w, "acknowledge", r.Key, r.Request.InputDigest, nil, io.Discard)
			cancel()
		}
	}
	if err == nil && !v.Exists {
		c.markWarmRemoved(w)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	current := c.records[r.Key]
	if err != nil {
		current.NextCheckAt = time.Now().UTC().Add(5 * time.Second)
		if saveErr := c.saveLocked(current); saveErr != nil {
			slog.Error("runner: failed to persist warm cleanup retry", "key", r.Key, "error", saveErr)
		}
		return
	}
	current.ContainerRemoved = true
	if saveErr := c.saveLocked(current); saveErr != nil {
		slog.Error("runner: failed to persist warm job removal", "key", r.Key, "error", saveErr)
		return
	}
	w = c.warm[r.WarmSlot]
	if w.State != "removed" {
		w.JobKey = ""
		w.State = "idle"
		w.LastUsed = time.Now().UTC()
		w.CompletedJobs++
		if saveErr := c.saveWarmLocked(w); saveErr != nil {
			slog.Error("runner: failed to persist idle warm slot, marking stopping for recycle", "slot", w.ID, "error", saveErr)
			w.State = "stopping"
			c.warm[w.ID] = w
		}
	}
}
