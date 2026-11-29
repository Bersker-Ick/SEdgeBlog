package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Run starts durable queued work and adopts prior attempts. Cancellation stops
// scheduling, waits for local goroutines, but never invents execution failure:
// retained containers are reconciled by the next controller process.
func (c *Controller) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer func() { cancel(); c.wg.Wait(); c.mu.Lock(); c.clearAllUploadsLocked(); c.mu.Unlock() }()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := c.tick(ctx); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			c.wg.Wait()
			return nil
		case <-ticker.C:
		}
	}
}
func (c *Controller) tick(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return fail(503, "RUNNER_CLOSED")
	}
	if ctx.Err() != nil {
		return nil
	}
	c.expireSecretsLocked()
	if err := c.manageWarmLocked(ctx); err != nil {
		return err
	}
	memory, cpu := c.warmReservationsLocked()
	counts := map[string]int{}
	var queue []Record
	for _, r := range c.records {
		if r.State.terminal() && !r.ContainerRemoved && !c.active[r.Key] && !time.Now().Before(r.NextCheckAt) {
			c.launchCleanupLocked(ctx, r)
		}
		if r.State == Queued {
			queue = append(queue, r)
			continue
		}
		if !r.State.terminal() || !r.ContainerRemoved {
			if r.WarmSlot == "" {
				memory += int64(r.Limits.Memory)
				cpu += r.Limits.CPU
			}
			counts[r.Request.Kind]++
		}
		if (r.State == Creating || r.State == Running || r.State == Unknown) && !c.active[r.Key] && !time.Now().Before(r.NextCheckAt) {
			c.launchLocked(ctx, r, false)
		}
	}
	sort.Slice(queue, func(i, j int) bool { return queueBefore(queue[i], queue[j]) })
	for _, r := range queue {
		if time.Since(r.CreatedAt) > time.Duration(r.Limits.QueueTimeout) {
			r.State = Failed
			r.ContainerRemoved = true
			r.ErrorCode = "QUEUE_TIMEOUT"
			now := time.Now().UTC()
			r.FinishedAt = &now
			if e := c.saveLocked(r); e != nil {
				return e
			}
			continue
		}
		if r.Limits.Memory > c.cfg.Resources.Resources.TaskMemoryPool || r.Limits.CPU > c.cfg.Resources.Resources.TaskCPUPool {
			r.State = Failed
			r.ContainerRemoved = true
			r.ErrorCode = "RESOURCE_REQUIREMENTS_EXCEED_POOL"
			if e := c.saveLocked(r); e != nil {
				return e
			}
			continue
		}
		if r.Request.Kind == "upload" && !c.secretReadyLocked(r.Key) {
			continue
		}
		// Priority plus aging reserves capacity for the next eligible task instead
		// of admitting an endless stream of smaller newcomers around it.
		if counts[r.Request.Kind] >= c.cfg.Resources.Executors[r.Request.Kind].MaxConcurrent {
			continue
		}
		if warmEnabled(c.cfg.Resources.Executors[r.Request.Kind]) {
			if !c.assignWarmLocked(&r) {
				made, err := c.newWarmLocked(ctx, r.Request.InstanceID, r.Request.Kind)
				if err != nil {
					return err
				}
				if made {
					memory += int64(r.Limits.Memory)
					cpu += r.Limits.CPU
				}
				continue
			}
			r.State = Creating
			if err := c.saveLocked(r); err != nil {
				return err
			}
			if err := c.bindWarmLocked(r); err != nil {
				return err
			}
			counts[r.Request.Kind]++
			c.launchLocked(ctx, r, true)
			continue
		}
		if memory+int64(r.Limits.Memory) > int64(c.cfg.Resources.Resources.TaskMemoryPool) || cpu+r.Limits.CPU > c.cfg.Resources.Resources.TaskCPUPool+0.00001 {
			c.reapWarmPressureLocked(ctx)
			break
		}
		r.State = Creating
		if !c.assignDiskLocked(&r) {
			continue
		}
		if e := c.saveLocked(r); e != nil {
			if r.DiskSlot != "" {
				c.disks[r.DiskSlot].lease = ""
			}
			return e
		}
		memory += int64(r.Limits.Memory)
		cpu += r.Limits.CPU
		counts[r.Request.Kind]++
		c.launchLocked(ctx, r, true)
	}
	return nil
}
func (c *Controller) launchLocked(ctx context.Context, r Record, fresh bool) {
	c.active[r.Key] = true
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer func() { c.mu.Lock(); delete(c.active, r.Key); c.mu.Unlock() }()
		if r.WarmSlot != "" {
			c.executeWarm(ctx, r)
		} else {
			c.execute(ctx, r, fresh)
		}
	}()
}
func (c *Controller) execute(parent context.Context, r Record, fresh bool) {
	// A single deadline covers create/start/run/output collection for this attempt.
	base := r.CreatedAt
	if r.StartedAt != nil {
		base = *r.StartedAt
	} else if fresh {
		base = time.Now().UTC()
	}
	ctx, cancel := context.WithDeadline(parent, base.Add(time.Duration(r.Limits.Timeout)))
	defer cancel()
	inspect := func() (Container, error) {
		p, x := context.WithTimeout(parent, 15*time.Second)
		defer x()
		return c.engine.Inspect(p, r.Container)
	}
	container, err := inspect()
	if err != nil {
		c.uncertain(r, "DOCKER_UNAVAILABLE")
		return
	}
	if r.Request.Kind == "upload" && (!container.Exists || container.Status != "exited") {
		if err = c.prepareUploadBridge(ctx, r); err != nil {
			c.uncertain(r, "UPLOAD_BRIDGE_UNAVAILABLE")
			return
		}
	}
	if !container.Exists {
		if !fresh {
			c.uncertain(r, "CONTAINER_MISSING")
			return
		}
		if err = c.prepareDisk(r); err != nil {
			c.finishRemoved(parent, r, Failed, "DISK_WORK_UNAVAILABLE")
			return
		}
		if err = c.engine.Create(ctx, r); err != nil {
			c.uncertain(r, "CONTAINER_CREATE_UNCONFIRMED")
			return
		}
		container, err = inspect()
		if err != nil || !container.Exists {
			c.uncertain(r, "CONTAINER_CREATE_UNCONFIRMED")
			return
		}
	}
	if !owned(container, r) {
		c.uncertain(r, "CONTAINER_OWNERSHIP_MISMATCH")
		return
	}
	if ctx.Err() != nil && container.Status != "exited" {
		if parent.Err() != nil {
			return
		}
		c.finishRemoved(parent, r, Failed, "EXECUTION_TIMEOUT")
		return
	}
	c.mu.Lock()
	current := c.records[r.Key]
	cancelled := current.CancelRequested
	c.mu.Unlock()
	if cancelled {
		c.finishRemoved(parent, r, Cancelled, "CANCELLED")
		return
	}
	if container.Status == "created" {
		if r.StartedAt != nil {
			c.uncertain(r, "CONTAINER_START_UNCONFIRMED")
			return
		}
		// Persist started intent before calling Docker. A recovered intent is never
		// replayed against an exited container, even if the response was lost.
		now := time.Now().UTC()
		c.mu.Lock()
		current = c.records[r.Key]
		current.StartedAt = &now
		current.State = Running
		err = c.saveLocked(current)
		c.mu.Unlock()
		if err != nil {
			return
		}
		r = current
		cancel()
		ctx, cancel = context.WithTimeout(parent, time.Duration(r.Limits.Timeout))
		defer cancel()
		input, e := os.Open(c.blobPath(r.Request.InstanceID, r.Request.InputDigest))
		if e != nil {
			c.finishRemoved(parent, r, Failed, "INPUT_BLOB_UNAVAILABLE")
			return
		}
		receiver, e := newReceiver(c.outputPath(r.Key), int64(r.Limits.MaxOutputBytes))
		if e != nil {
			input.Close()
			c.uncertain(r, "OUTPUT_STORAGE_UNAVAILABLE")
			return
		}
		err = c.engine.Start(ctx, r, input, receiver)
		input.Close()
		if parent.Err() != nil {
			receiver.abort()
			return
		}
		if ctx.Err() != nil {
			receiver.abort()
			c.finishRemoved(parent, r, Failed, "EXECUTION_TIMEOUT")
			return
		}
		container, e = inspect()
		if e != nil || !container.Exists || !owned(container, r) {
			receiver.abort()
			c.uncertain(r, "EXECUTION_UNCONFIRMED")
			return
		}
		if container.Status == "exited" && container.ExitCode == 0 && !container.OOMKilled && err == nil {
			h, e := receiver.commit()
			if e == nil {
				c.finishSuccess(parent, r, h)
				return
			}
			receiver.abort()
			c.finishRemoved(parent, r, Failed, "INVALID_EXECUTOR_OUTPUT")
			return
		}
		receiver.abort()
		var pe *Error
		if errors.As(err, &pe) && pe.Code == "EXECUTOR_OUTPUT_LIMIT" {
			c.finishRemoved(parent, r, Failed, pe.Code)
			return
		}
	}
	if container.Status == "running" || container.Status == "restarting" || container.Status == "paused" {
		if err = c.engine.Wait(ctx, r.Container); err != nil {
			if parent.Err() != nil {
				return
			}
			if ctx.Err() != nil {
				c.finishRemoved(parent, r, Failed, "EXECUTION_TIMEOUT")
			} else {
				c.uncertain(r, "EXECUTION_UNCONFIRMED")
			}
			return
		}
		container, err = inspect()
		if err != nil || !container.Exists || !owned(container, r) {
			c.uncertain(r, "EXECUTION_UNCONFIRMED")
			return
		}
	}
	if parent.Err() != nil {
		return
	}
	if container.Status != "exited" {
		c.uncertain(r, "EXECUTION_UNCONFIRMED")
		return
	}
	if container.OOMKilled {
		c.finishRemoved(parent, r, Failed, "EXECUTION_OOM")
		return
	}
	if container.ExitCode != 0 {
		c.finishRemoved(parent, r, Failed, "EXECUTOR_FAILED")
		return
	}
	if !container.FinishedAt.IsZero() && r.StartedAt != nil && container.FinishedAt.After(r.StartedAt.Add(time.Duration(r.Limits.Timeout))) {
		c.finishRemoved(parent, r, Failed, "EXECUTION_TIMEOUT")
		return
	}
	// Binary-safe local Docker logs replay the exact output framing. Rotation or
	// truncation cannot become success because both size and checksum are required.
	receiver, err := newReceiver(c.outputPath(r.Key), int64(r.Limits.MaxOutputBytes))
	if err != nil {
		c.uncertain(r, "OUTPUT_STORAGE_UNAVAILABLE")
		return
	}
	defer receiver.abort()
	recoveryCtx, recoveryCancel := context.WithTimeout(parent, 30*time.Second)
	defer recoveryCancel()
	if err = c.engine.Output(recoveryCtx, r.Container, receiver, int64(r.Limits.MaxOutputBytes)+2048); err != nil {
		c.uncertain(r, "OUTPUT_RECOVERY_UNAVAILABLE")
		return
	}
	h, err := receiver.commit()
	if err != nil {
		c.finishRemoved(parent, r, Failed, "INVALID_EXECUTOR_OUTPUT")
		return
	}
	c.finishSuccess(parent, r, h)
}
func (c *Controller) uncertain(r Record, code string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	current := c.records[r.Key]
	if current.State.terminal() {
		return
	}
	current.State = Unknown
	current.ErrorCode = code
	current.NextCheckAt = time.Now().UTC().Add(5 * time.Second)
	if err := c.saveLocked(current); err != nil {
		slog.Error("runner: failed to persist uncertain job state", "key", r.Key, "code", code, "error", err)
	}
}
func (c *Controller) finishSuccess(ctx context.Context, r Record, h OutputHeader) {
	c.mu.Lock()
	current := c.records[r.Key]
	if current.CancelRequested {
		c.mu.Unlock()
		if err := os.Remove(c.outputPath(r.Key)); err != nil && !os.IsNotExist(err) {
			slog.Warn("runner: failed to remove cancelled output", "key", r.Key, "error", err)
		}
		c.finishRemoved(ctx, r, Cancelled, "CANCELLED")
		return
	}
	current.State = Succeeded
	current.OutputDigest = h.SHA256
	current.OutputSize = h.Size
	current.ErrorCode = ""
	now := time.Now().UTC()
	current.FinishedAt = &now
	err := c.saveLocked(current)
	c.mu.Unlock()
	if err == nil {
		c.cleanupTerminal(ctx, r)
	}
}
func (c *Controller) launchCleanupLocked(ctx context.Context, r Record) {
	c.active[r.Key] = true
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer func() { c.mu.Lock(); delete(c.active, r.Key); c.mu.Unlock() }()
		c.cleanupTerminal(ctx, r)
	}()
}
func (c *Controller) cleanupTerminal(ctx context.Context, r Record) {
	if r.WarmSlot != "" {
		c.cleanupWarmJob(ctx, r)
		return
	}
	err := c.removeOwned(ctx, r)
	c.mu.Lock()
	defer c.mu.Unlock()
	current := c.records[r.Key]
	if err == nil {
		current.ContainerRemoved = true
		if e := c.releaseDiskLocked(current); e != nil {
			current.ContainerRemoved = false
			current.NextCheckAt = time.Now().UTC().Add(5 * time.Second)
		}
	} else {
		current.NextCheckAt = time.Now().UTC().Add(5 * time.Second)
	}
	if err := c.saveLocked(current); err != nil {
		slog.Error("runner: failed to persist terminal cleanup state", "key", r.Key, "error", err)
	}
}
func (c *Controller) removeOwned(parent context.Context, r Record) error {
	if r.WarmSlot != "" {
		c.mu.Lock()
		w, ok := c.warm[r.WarmSlot]
		c.mu.Unlock()
		if ok {
			return c.removeWarm(parent, w)
		}
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	container, err := c.engine.Inspect(ctx, r.Container)
	if err != nil {
		return err
	}
	if !container.Exists {
		return nil
	}
	if !owned(container, r) {
		return fail(409, "CONTAINER_OWNERSHIP_MISMATCH")
	}
	return c.engine.Remove(ctx, r.Container)
}
func (c *Controller) finishRemoved(ctx context.Context, r Record, state State, code string) {
	if err := c.removeOwned(ctx, r); err != nil {
		c.uncertain(r, "CONTAINER_CLEANUP_UNCONFIRMED")
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	current := c.records[r.Key]
	if current.State.terminal() {
		return
	}
	if current.CancelRequested {
		state = Cancelled
		code = "CANCELLED"
	}
	current.State = state
	current.ContainerRemoved = true
	if err := c.releaseDiskLocked(current); err != nil {
		current.ContainerRemoved = false
		current.NextCheckAt = time.Now().UTC().Add(5 * time.Second)
	}
	current.ErrorCode = code
	now := time.Now().UTC()
	current.FinishedAt = &now
	if err := c.saveLocked(current); err != nil {
		slog.Error("runner: failed to persist terminal cleanup state", "key", r.Key, "error", err)
	}
}
func (c *Controller) Cancel(ctx context.Context, instance, key, epoch string, fence uint64) (Record, error) {
	c.mu.Lock()
	r, err := c.getLocked(instance, key)
	if err != nil {
		c.mu.Unlock()
		return Record{}, err
	}
	if c.epochs[instance] != epoch || r.Request.ExecutionEpoch != epoch {
		c.mu.Unlock()
		return Record{}, fail(409, "EXECUTION_EPOCH_MISMATCH")
	}
	if r.Request.Fence != fence {
		c.mu.Unlock()
		return Record{}, fail(409, "STALE_FENCE")
	}
	if r.State.terminal() {
		c.mu.Unlock()
		return r, nil
	}
	r.CancelRequested = true
	if r.State == Queued {
		r.State = Cancelled
		r.ContainerRemoved = true
		r.ErrorCode = "CANCELLED"
		now := time.Now().UTC()
		r.FinishedAt = &now
	}
	err = c.saveLocked(r)
	c.mu.Unlock()
	if err != nil {
		return Record{}, err
	}
	if r.State != Cancelled {
		c.finishRemoved(ctx, r, Cancelled, "CANCELLED")
	}
	return c.Get(instance, key)
}
func (c *Controller) Output(instance, key string) (*os.File, Record, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, err := c.getLocked(instance, key)
	if err != nil {
		return nil, r, err
	}
	if r.State != Succeeded {
		return nil, r, fail(409, "OUTPUT_NOT_READY")
	}
	if r.ArtifactsReleased {
		return nil, r, fail(410, "OUTPUT_RELEASED")
	}
	f, err := os.Open(c.outputPath(key))
	if err != nil {
		return nil, r, fail(503, "OUTPUT_UNAVAILABLE")
	}
	return f, r, nil
}

type frameReceiver struct {
	file        *os.File
	destination string
	max         int64
	header      []byte
	parsed      *OutputHeader
	hash        hash.Hash
	size        int64
	committed   bool
}

func newReceiver(path string, max int64) (*frameReceiver, error) {
	f, e := os.CreateTemp(filepath.Dir(path), ".output-")
	if e != nil {
		return nil, e
	}
	return &frameReceiver{file: f, destination: path, max: max, hash: sha256.New()}, nil
}
func (r *frameReceiver) Write(p []byte) (int, error) {
	inputLength := len(p)
	if r.parsed == nil {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			if len(r.header)+len(p) > 1024 {
				return 0, fail(422, "INVALID_OUTPUT_HEADER")
			}
			r.header = append(r.header, p...)
			return inputLength, nil
		}
		if len(r.header)+i > 1024 {
			return 0, fail(422, "INVALID_OUTPUT_HEADER")
		}
		r.header = append(r.header, p[:i]...)
		var h OutputHeader
		d := json.NewDecoder(bytes.NewReader(r.header))
		d.DisallowUnknownFields()
		if d.Decode(&h) != nil || h.SchemaVersion != 2 || h.Size < 0 || h.Size > r.max || !digestPattern.MatchString(h.SHA256) {
			return 0, fail(422, "INVALID_OUTPUT_HEADER")
		}
		if d.Decode(new(any)) != io.EOF {
			return 0, fail(422, "INVALID_OUTPUT_HEADER")
		}
		r.parsed = &h
		p = p[i+1:]
	}
	if int64(len(p)) > r.parsed.Size-r.size {
		return 0, fail(422, "OUTPUT_SIZE_MISMATCH")
	}
	n, e := io.MultiWriter(r.file, r.hash).Write(p)
	r.size += int64(n)
	if e != nil {
		return 0, e
	}
	return inputLength, nil
}
func (r *frameReceiver) commit() (OutputHeader, error) {
	if r.parsed == nil || r.size != r.parsed.Size || hex.EncodeToString(r.hash.Sum(nil)) != r.parsed.SHA256 {
		return OutputHeader{}, fail(422, "OUTPUT_DIGEST_MISMATCH")
	}
	if e := r.file.Sync(); e != nil {
		return OutputHeader{}, e
	}
	if e := r.file.Close(); e != nil {
		return OutputHeader{}, e
	}
	if e := os.Rename(r.file.Name(), r.destination); e != nil {
		return OutputHeader{}, e
	}
	if e := syncDir(filepath.Dir(r.destination)); e != nil {
		return OutputHeader{}, e
	}
	r.committed = true
	return *r.parsed, nil
}
func (r *frameReceiver) abort() {
	if r.file != nil {
		r.file.Close()
		if !r.committed {
			os.Remove(r.file.Name())
		}
	}
}
