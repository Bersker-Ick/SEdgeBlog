package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Controller struct {
	secrets          map[string]*uploadSecret
	bridges          map[string]*uploadBridge
	mu               sync.Mutex
	cfg              Config
	engine           Engine
	records          map[string]Record
	epochs           map[string]string
	active           map[string]bool
	blobPending      int64
	disks            map[string]*diskState
	warm             map[string]WarmRecord
	warmActive       map[string]bool
	uploadLock       *os.File
	lock             *os.File
	closed           bool
	wg               sync.WaitGroup
	resourcePolicies map[string]softPolicy
}

func Open(cfg Config, engine Engine) (*Controller, error) {
	if err := cfg.Resources.Validate(cfg.ScanEnabled); err != nil {
		return nil, err
	}
	if engine == nil || !filepath.IsAbs(cfg.Root) {
		return nil, fail(400, "INVALID_RUNNER_CONFIG")
	}
	if cfg.MaxRetainedBytes == 0 {
		cfg.MaxRetainedBytes = 2 << 30
	}
	if cfg.MaxRecords == 0 {
		cfg.MaxRecords = 10000
	}
	if cfg.MinFreeBytes == 0 {
		cfg.MinFreeBytes = 256 << 20
	}
	if cfg.MaxRetainedBytes < 1 || cfg.MaxRecords < 1 || cfg.MinFreeBytes < 0 {
		return nil, fail(400, "INVALID_RUNNER_CONFIG")
	}
	for k, t := range cfg.Templates {
		if _, ok := cfg.Resources.Executors[k]; !ok || !imagePattern.MatchString(t.Image) || !digestPattern.MatchString(t.ExecutorDigest) {
			return nil, fail(400, "INVALID_EXECUTOR_TEMPLATE")
		}
		if t.Network != "" && t.Network != "none" {
			return nil, fail(400, "INVALID_EXECUTOR_NETWORK")
		}
		if len(t.HistoricalExecutors) > 16 || (k != "media" && k != "build" && len(t.HistoricalExecutors) != 0) {
			return nil, fail(400, "INVALID_HISTORICAL_EXECUTOR")
		}
		seen := map[string]bool{t.ExecutorDigest: true}
		for _, historical := range t.HistoricalExecutors {
			if !digestPattern.MatchString(historical.ExecutorDigest) || !imagePattern.MatchString(historical.Image) || seen[historical.ExecutorDigest] {
				return nil, fail(400, "INVALID_HISTORICAL_EXECUTOR")
			}
			seen[historical.ExecutorDigest] = true
		}
	}
	for id, token := range cfg.Tokens {
		if !identifier.MatchString(id) || len(token) < 32 {
			return nil, fail(400, "INVALID_INSTANCE_TOKEN")
		}
		if cfg.RequireClientCertificate && !digestPattern.MatchString(cfg.ClientCertificateSPKI[id]) {
			return nil, fail(400, "INSTANCE_CERTIFICATE_BINDING_REQUIRED")
		}
	}
	if err := validateUploadConfig(cfg); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.Root, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(cfg.Root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fail(400, "UNSAFE_RUNNER_DIRECTORY")
	}
	lock, err := os.OpenFile(filepath.Join(cfg.Root, "controller.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fail(409, "RUNNER_ALREADY_OPEN")
	}
	c := &Controller{secrets: map[string]*uploadSecret{}, bridges: map[string]*uploadBridge{}, cfg: cfg, engine: engine, records: map[string]Record{}, epochs: map[string]string{}, active: map[string]bool{}, lock: lock}
	if err = c.openUploadRoot(); err != nil {
		c.Close()
		return nil, err
	}
	for _, dir := range []string{"receipts", "instances", "blobs", "outputs", "warm"} {
		if err = os.MkdirAll(filepath.Join(cfg.Root, dir), 0700); err != nil {
			c.Close()
			return nil, err
		}
	}
	if err = c.openResourceHistory(); err != nil {
		c.Close()
		return nil, err
	}
	// The exclusive state lock proves prior writer processes have exited. These
	// private temporary files were never atomically published as a blob/receipt.
	for _, dir := range []string{"receipts", "instances", "blobs", "outputs", "warm"} {
		err = filepath.WalkDir(filepath.Join(cfg.Root, dir), func(path string, d os.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if d.Type()&os.ModeSymlink != 0 {
				return fail(500, "UNSAFE_RUNNER_STORAGE")
			}
			if !d.IsDir() && (strings.HasPrefix(d.Name(), ".commit-") || strings.HasPrefix(d.Name(), ".incoming-") || strings.HasPrefix(d.Name(), ".output-")) {
				return os.Remove(path)
			}
			return nil
		})
		if err != nil {
			c.Close()
			return nil, err
		}
	}
	entries, err := os.ReadDir(filepath.Join(cfg.Root, "receipts"))
	if err != nil {
		c.Close()
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			c.Close()
			return nil, fail(500, "INVALID_RECEIPT")
		}
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		var r Record
		if err = readJSON(filepath.Join(cfg.Root, "receipts", entry.Name()), &r); err != nil || r.Request.Validate() != nil || r.Key != r.Request.Key() || entry.Name() != r.Key+".json" || (r.WarmSlot == "" && r.Container != "sedge-v2-"+r.Key) || (r.WarmSlot != "" && (!digestPattern.MatchString(r.WarmSlot) || r.Container != "sedge-warm-"+r.WarmSlot)) {
			c.Close()
			return nil, fail(500, "INVALID_RECEIPT")
		}
		if err = validateFrozenUpload(r, cfg); err != nil {
			c.Close()
			return nil, err
		}
		c.records[r.Key] = r
	}
	entries, err = os.ReadDir(filepath.Join(cfg.Root, "instances"))
	if err != nil {
		c.Close()
		return nil, err
	}
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		var v epochRecord
		if err = readJSON(filepath.Join(cfg.Root, "instances", entry.Name()), &v); err != nil || !identifier.MatchString(v.InstanceID) || !identifier.MatchString(v.Epoch) || entry.Name() != v.InstanceID+".json" {
			c.Close()
			return nil, fail(500, "INVALID_EPOCH_REGISTRY")
		}
		c.epochs[v.InstanceID] = v.Epoch
	}
	for _, r := range c.records {
		if r.ArtifactsReleased {
			if err = c.purgeReleasedLocked(r); err != nil {
				c.Close()
				return nil, err
			}
		}
	}
	if err = c.openWarm(); err != nil {
		c.Close()
		return nil, err
	}
	if err = c.openDiskSlots(); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}
func (c *Controller) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	if len(c.active) > 0 || len(c.warmActive) > 0 {
		return fail(409, "RUNNER_TASKS_ACTIVE")
	}
	c.clearAllUploadsLocked()
	if c.uploadLock != nil {
		syscall.Flock(int(c.uploadLock.Fd()), syscall.LOCK_UN)
		c.uploadLock.Close()
	}
	c.closed = true
	for _, d := range c.disks {
		syscall.Flock(int(d.lock.Fd()), syscall.LOCK_UN)
		d.lock.Close()
	}
	syscall.Flock(int(c.lock.Fd()), syscall.LOCK_UN)
	return c.lock.Close()
}

type epochRecord struct {
	InstanceID string `json:"instanceId"`
	Epoch      string `json:"executionEpoch"`
}

func (c *Controller) RegisterEpoch(instance, epoch, previous string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !identifier.MatchString(instance) || !identifier.MatchString(epoch) {
		return fail(400, "INVALID_EPOCH")
	}
	if c.closed {
		return fail(503, "RUNNER_CLOSED")
	}
	if c.epochs[instance] == epoch {
		return nil
	}
	if c.epochs[instance] != previous {
		return fail(409, "EXECUTION_EPOCH_CONFLICT")
	}
	for _, r := range c.records {
		if r.Request.InstanceID == instance && !r.State.terminal() {
			return fail(409, "EPOCH_HAS_UNRESOLVED_TASKS")
		}
		if r.Request.InstanceID == instance && r.State == Succeeded && !r.ArtifactsReleased {
			return fail(409, "EPOCH_HAS_UNACKNOWLEDGED_OUTPUTS")
		}
	}
	if err := atomicJSON(filepath.Join(c.cfg.Root, "instances", instance+".json"), epochRecord{instance, epoch}); err != nil {
		return err
	}
	c.epochs[instance] = epoch
	return nil
}
func (c *Controller) PutBlob(instance, digest string, size int64, input io.Reader) error {
	if !identifier.MatchString(instance) || !digestPattern.MatchString(digest) || size < 0 {
		return fail(400, "INVALID_BLOB")
	}
	c.mu.Lock()
	if c.closed || c.epochs[instance] == "" {
		c.mu.Unlock()
		return fail(409, "INSTANCE_NOT_REGISTERED")
	}
	max := int64(0)
	for k, e := range c.cfg.Resources.Executors {
		if k == "scan" && !c.cfg.ScanEnabled {
			continue
		}
		if int64(e.MaxInputBytes) > max {
			max = int64(e.MaxInputBytes)
		}
	}
	if size > max {
		c.mu.Unlock()
		return fail(413, "BLOB_TOO_LARGE")
	}
	used, err := c.retainedLocked()
	if err != nil {
		c.mu.Unlock()
		return err
	}
	if size > c.cfg.MaxRetainedBytes-used-c.blobPending {
		c.mu.Unlock()
		return fail(507, "RUNNER_STORAGE_BUDGET")
	}
	if err = c.spaceLocked(size); err != nil {
		c.mu.Unlock()
		return err
	}
	c.blobPending += size
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.blobPending -= size; c.mu.Unlock() }()
	dir := filepath.Join(c.cfg.Root, "blobs", instance)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".incoming-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(input, size+1))
	if err != nil {
		return err
	}
	if n != size || hex.EncodeToString(h.Sum(nil)) != digest {
		return fail(400, "BLOB_DIGEST_MISMATCH")
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return fail(503, "RUNNER_CLOSED")
	}
	// Competing uploads with the same digest contain identical verified bytes.
	if err = os.Rename(f.Name(), filepath.Join(dir, digest)); err != nil {
		return err
	}
	return syncDir(dir)
}
func (c *Controller) Submit(req Request) (Record, error) {
	if err := req.Validate(); err != nil {
		return Record{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return Record{}, fail(503, "RUNNER_CLOSED")
	}
	if c.epochs[req.InstanceID] != req.ExecutionEpoch {
		return Record{}, fail(409, "EXECUTION_EPOCH_MISMATCH")
	}
	key := req.Key()
	if old, ok := c.records[key]; ok {
		if !old.Request.same(req) {
			return Record{}, fail(409, "EXECUTION_CONFLICT")
		}
		if req.Fence < old.Request.Fence {
			return Record{}, fail(409, "STALE_FENCE")
		}
		if req.Fence > old.Request.Fence {
			old.Request.Fence = req.Fence
			if err := c.saveLocked(old); err != nil {
				return Record{}, err
			}
		}
		return old, nil
	}
	if req.Kind == "scan" && !c.cfg.ScanEnabled {
		return Record{}, fail(409, "SCAN_EXECUTOR_DISABLED")
	}
	t, ok := c.cfg.Templates[req.Kind]
	selectedImage := t.Image
	matched := ok && t.ExecutorDigest == req.ExecutorDigest
	if ok && !matched && (req.Kind == "media" || req.Kind == "build") {
		for _, historical := range t.HistoricalExecutors {
			if historical.ExecutorDigest == req.ExecutorDigest {
				selectedImage, matched = historical.Image, true
				break
			}
		}
	}
	if !matched {
		return Record{}, fail(409, "EXECUTOR_UNAVAILABLE")
	}
	policy, knownRevision := c.resourcePolicies[req.ResourceRevision]
	if !knownRevision {
		return Record{}, fail(409, "RESOURCE_REVISION_MISMATCH")
	}
	limits, ok := c.cfg.Resources.Executors[req.Kind]
	if !ok {
		return Record{}, fail(400, "INVALID_TASK_KIND")
	}
	if original, ok := policy.Executors[req.Kind]; ok {
		limits.MaxConcurrent, limits.IdleTTL = original.MaxConcurrent, resources.Duration(original.IdleTTL)
	}
	if limits.Placement == "remote" {
		return Record{}, fail(409, "REMOTE_PLACEMENT_REQUIRED")
	}
	path := c.blobPath(req.InstanceID, req.InputDigest)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > int64(limits.MaxInputBytes) {
		return Record{}, fail(409, "INPUT_BLOB_UNAVAILABLE")
	}
	if len(c.records) >= c.cfg.MaxRecords {
		return Record{}, fail(507, "RECEIPT_CAPACITY")
	}
	used, err := c.retainedLocked()
	if err != nil {
		return Record{}, err
	}
	if int64(limits.MaxOutputBytes) > c.cfg.MaxRetainedBytes-used-c.blobPending {
		return Record{}, fail(507, "RUNNER_STORAGE_BUDGET")
	}
	if err = c.spaceLocked(int64(limits.MaxOutputBytes)); err != nil {
		return Record{}, err
	}
	r := Record{SchemaVersion: 2, Key: key, Request: req, State: Queued, Image: selectedImage, Network: "none", Limits: limits, Container: "sedge-v2-" + key, CreatedAt: time.Now().UTC()}
	if req.Kind == "upload" {
		policy, e := freezeUploadPolicy(c.cfg, req)
		if e != nil {
			return Record{}, e
		}
		r.UploadPolicy = policy
		r.UploadBridgeHostPath = filepath.Join(c.cfg.UploadBridgeHostRoot, key)
	}
	if err = c.saveLocked(r); err != nil {
		return Record{}, err
	}
	return r, nil
}
func (c *Controller) Get(instance, key string) (Record, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.getLocked(instance, key)
}
func (c *Controller) getLocked(instance, key string) (Record, error) {
	r, ok := c.records[key]
	if !ok || r.Request.InstanceID != instance {
		return Record{}, fail(404, "TASK_NOT_FOUND")
	}
	return r, nil
}
func (c *Controller) saveLocked(r Record) error {
	if err := atomicJSON(filepath.Join(c.cfg.Root, "receipts", r.Key+".json"), r); err != nil {
		return err
	}
	c.records[r.Key] = r
	if r.State.terminal() || r.CancelRequested {
		c.clearUploadLocked(r.Key)
	}
	return nil
}
func (c *Controller) blobPath(instance, digest string) string {
	return filepath.Join(c.cfg.Root, "blobs", instance, digest)
}
func (c *Controller) outputPath(key string) string { return filepath.Join(c.cfg.Root, "outputs", key) }
func (c *Controller) retainedLocked() (int64, error) {
	var size int64
	err := filepath.WalkDir(filepath.Join(c.cfg.Root, "blobs"), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fail(500, "UNSAFE_BLOB_STORAGE")
		}
		if !d.IsDir() {
			i, e := d.Info()
			if e != nil {
				return e
			}
			size += i.Size()
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	for _, r := range c.records {
		if !r.State.terminal() {
			size += int64(r.Limits.MaxOutputBytes)
		} else if r.State == Succeeded && !r.ArtifactsReleased {
			size += r.OutputSize
		}
	}
	return size, nil
}
func (c *Controller) spaceLocked(additional int64) error {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(c.cfg.Root, &fs); err != nil {
		return err
	}
	available := uint64(fs.Bavail) * uint64(fs.Bsize)
	reserved := c.blobPending + additional + c.cfg.MinFreeBytes
	for _, r := range c.records {
		if !r.State.terminal() {
			reserved += int64(r.Limits.MaxOutputBytes)
		}
	}
	if reserved < 0 || uint64(reserved) > available {
		return fail(507, "RUNNER_DISK_RESERVE")
	}
	return nil
}
func (c *Controller) Records(instance string) []Record {
	c.mu.Lock()
	defer c.mu.Unlock()
	list := []Record{}
	for _, r := range c.records {
		if r.Request.InstanceID == instance {
			list = append(list, r)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt.Before(list[j].CreatedAt) })
	return list
}

// Acknowledge releases only bytes already durably accepted by the core. The
// receipt remains a tombstone, so replaying an acknowledged attempt never runs it.
func (c *Controller) Acknowledge(instance, key, epoch string, fence uint64, outputDigest string) (Record, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, err := c.getLocked(instance, key)
	if err != nil {
		return Record{}, err
	}
	if c.epochs[instance] != epoch || r.Request.ExecutionEpoch != epoch {
		return Record{}, fail(409, "EXECUTION_EPOCH_MISMATCH")
	}
	if r.Request.Fence != fence {
		return Record{}, fail(409, "STALE_FENCE")
	}
	if !r.State.terminal() {
		return Record{}, fail(409, "EXECUTION_NOT_TERMINAL")
	}
	if r.State == Succeeded && outputDigest != r.OutputDigest {
		return Record{}, fail(409, "OUTPUT_ACK_MISMATCH")
	}
	r.ArtifactsReleased = true
	if err = c.saveLocked(r); err != nil {
		return Record{}, err
	}
	if err = c.purgeReleasedLocked(r); err != nil {
		return Record{}, err
	}
	return r, nil
}
func (c *Controller) purgeReleasedLocked(r Record) error {
	if !r.ArtifactsReleased {
		return nil
	}
	if err := os.Remove(c.outputPath(r.Key)); err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, other := range c.records {
		if other.Request.InstanceID == r.Request.InstanceID && other.Request.InputDigest == r.Request.InputDigest && !other.ArtifactsReleased {
			return nil
		}
	}
	if c.blobPending != 0 {
		return nil
	}
	if err := os.Remove(c.blobPath(r.Request.InstanceID, r.Request.InputDigest)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
func atomicJSON(path string, value any) error {
	b, e := json.Marshal(value)
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".commit-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, e = f.Write(b); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	if e = os.Rename(f.Name(), path); e != nil {
		return e
	}
	return syncDir(filepath.Dir(path))
}
func syncDir(path string) error {
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	return f.Sync()
}
func readJSON(path string, out any) error {
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	d := json.NewDecoder(io.LimitReader(f, 262145))
	d.DisallowUnknownFields()
	if e = d.Decode(out); e != nil {
		return e
	}
	if e = d.Decode(new(any)); !errors.Is(e, io.EOF) {
		return fail(500, "INVALID_STATE_FILE")
	}
	return nil
}
