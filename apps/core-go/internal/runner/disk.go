package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
)

// DiskSlot is an operator-provisioned, independently bounded Linux filesystem.
// HostPath is visible to the Docker daemon; Path is the same mount as seen by the
// controller. Callers cannot provide either path in execution requests.
type DiskSlot struct {
	Name      string `json:"name"`
	Pool      string `json:"pool"`
	Path      string `json:"path"`
	HostPath  string `json:"hostPath"`
	MaxBytes  int64  `json:"maxBytes"`
	MaxInodes int64  `json:"maxInodes"`
}
type diskState struct {
	slot   DiskSlot
	lock   *os.File
	lease  string
	bytes  int64
	inodes int64
}

func (c *Controller) openDiskSlots() error {
	c.disks = map[string]*diskState{}
	var total int64
	records := make(map[string]Record, len(c.records)+len(c.warm))
	for key, r := range c.records {
		if r.WarmSlot == "" {
			records[key] = r
		}
	}
	for key, w := range c.warm {
		r := warmDiskRecord(w)
		r.ContainerRemoved = w.State == "removed"
		records[key] = r
	}
	for _, slot := range c.cfg.DiskSlots {
		if !identifier.MatchString(slot.Name) || !identifier.MatchString(slot.Pool) || c.disks[slot.Name] != nil || !filepath.IsAbs(slot.Path) || !filepath.IsAbs(slot.HostPath) || strings.ContainsAny(slot.HostPath, ",\n\r") || slot.MaxBytes <= 0 || slot.MaxInodes < 100 {
			return fail(400, "INVALID_DISK_SLOT")
		}
		bytes, inodes, err := verifyBoundedFilesystem(slot, c.cfg.Root)
		if err != nil {
			return err
		}
		if bytes > int64(c.cfg.Resources.Resources.TaskDiskPool)-total {
			return fail(400, "DISK_POOL_OVERSUBSCRIBED")
		}
		total += bytes
		f, err := os.OpenFile(filepath.Join(slot.Path, ".sedge-slot.lock"), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return err
		}
		if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			return fail(409, "DISK_SLOT_ALREADY_OWNED")
		}
		state := &diskState{slot: slot, lock: f, bytes: bytes, inodes: inodes}
		c.disks[slot.Name] = state
		var lease struct {
			Key string `json:"key"`
		}
		err = readJSON(filepath.Join(slot.Path, ".sedge-lease.json"), &lease)
		if err == nil {
			r, ok := records[lease.Key]
			if !ok || r.DiskSlot != slot.Name {
				return fail(409, "DISK_SLOT_UNRECONCILED")
			}
			state.lease = lease.Key
		} else if !os.IsNotExist(err) {
			return fail(500, "INVALID_DISK_LEASE")
		}
	}
	for _, r := range records {
		if r.DiskSlot == "" || r.ContainerRemoved {
			continue
		}
		d, ok := c.disks[r.DiskSlot]
		if !ok || d.slot.HostPath != filepath.Dir(r.HostWorkPath) || filepath.Base(r.HostWorkPath) != r.Key {
			return fail(409, "FROZEN_DISK_SLOT_UNAVAILABLE")
		}
		if d.lease != "" && d.lease != r.Key {
			return fail(409, "DISK_SLOT_LEASE_CONFLICT")
		}
		d.lease = r.Key
	}
	for kind, e := range c.cfg.Resources.Executors {
		if _, ok := c.cfg.Templates[kind]; !ok {
			continue
		}
		if e.Placement != "local" || e.WorkStorage != "disk" || kind == "scan" && !c.cfg.ScanEnabled {
			continue
		}
		available := false
		for _, d := range c.disks {
			if diskFits(d, e) {
				available = true
				break
			}
		}
		if !available {
			return fmt.Errorf("executor %s: no verified disk slot fits its byte and inode ceilings", kind)
		}
	}
	return nil
}

func verifyBoundedFilesystem(slot DiskSlot, stateRoot string) (int64, int64, error) {
	if runtime.GOOS != "linux" {
		return 0, 0, fail(400, "DISK_QUOTA_REQUIRES_LINUX")
	}
	real, err := filepath.EvalSymlinks(slot.Path)
	if err != nil || real != filepath.Clean(slot.Path) || real == "/" {
		return 0, 0, fail(400, "UNSAFE_DISK_SLOT_PATH")
	}
	var here, parent, state syscall.Stat_t
	if syscall.Stat(real, &here) != nil || syscall.Stat(filepath.Dir(real), &parent) != nil || syscall.Stat(stateRoot, &state) != nil {
		return 0, 0, fail(400, "DISK_SLOT_STAT_FAILED")
	}
	if here.Dev == parent.Dev || here.Dev == state.Dev {
		return 0, 0, fail(400, "DISK_SLOT_NOT_INDEPENDENT_FILESYSTEM")
	}
	var fs syscall.Statfs_t
	if err = syscall.Statfs(real, &fs); err != nil {
		return 0, 0, err
	}
	// Linux ST_NOSUID|ST_NODEV|ST_NOEXEC. A bind path or ordinary Docker volume
	// on the host filesystem does not establish a hard budget.
	if uint64(fs.Flags)&14 != 14 {
		return 0, 0, fail(400, "DISK_SLOT_UNSAFE_MOUNT_FLAGS")
	}
	const tmpfsMagic = 0x01021994
	if uint64(fs.Type) == tmpfsMagic {
		return 0, 0, fail(400, "DISK_SLOT_IS_MEMORY_FILESYSTEM")
	}
	bytes := uint64(fs.Blocks) * uint64(fs.Bsize)
	inodes := uint64(fs.Files)
	if bytes == 0 || bytes > uint64(slot.MaxBytes) || inodes == 0 || inodes > uint64(slot.MaxInodes) {
		return 0, 0, fail(400, "DISK_SLOT_NOT_HARD_BOUNDED")
	}
	return int64(bytes), int64(inodes), nil
}
func diskFits(d *diskState, e resources.Executor) bool {
	return d.slot.Pool == e.DiskPool && d.bytes <= int64(e.WorkBytes) && d.inodes <= e.WorkInodes
}
func (c *Controller) assignDiskLocked(r *Record) bool {
	if r.Limits.WorkStorage != "disk" {
		return true
	}
	for name, d := range c.disks {
		if d.lease == "" && diskFits(d, r.Limits) {
			d.lease = r.Key
			r.DiskSlot = name
			r.HostWorkPath = filepath.Join(d.slot.HostPath, r.Key)
			return true
		}
	}
	return false
}
func (c *Controller) prepareDisk(r Record) error {
	if r.DiskSlot == "" {
		return nil
	}
	c.mu.Lock()
	d := c.disks[r.DiskSlot]
	if d == nil || d.lease != r.Key {
		c.mu.Unlock()
		return fail(409, "DISK_SLOT_NOT_RESERVED")
	}
	slot := d.slot
	c.mu.Unlock()
	if _, _, err := verifyBoundedFilesystem(slot, c.cfg.Root); err != nil {
		return err
	}
	if err := atomicJSON(filepath.Join(slot.Path, ".sedge-lease.json"), struct {
		Key string `json:"key"`
	}{r.Key}); err != nil {
		return err
	}
	dir := filepath.Join(slot.Path, r.Key)
	if info, err := os.Lstat(dir); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fail(500, "UNSAFE_DISK_WORK_DIRECTORY")
		}
	} else if os.IsNotExist(err) {
		if err = os.Mkdir(dir, 0700); err != nil {
			return err
		}
	} else {
		return err
	}
	if err := os.Chown(dir, 1000, 1000); err != nil {
		return fail(500, "DISK_WORK_OWNERSHIP_FAILED")
	}
	return nil
}
func (c *Controller) releaseDiskLocked(r Record) error {
	if r.DiskSlot == "" {
		return nil
	}
	d := c.disks[r.DiskSlot]
	if d == nil || d.lease != r.Key {
		return nil
	}
	if err := os.RemoveAll(filepath.Join(d.slot.Path, r.Key)); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(d.slot.Path, ".sedge-lease.json")); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := syncDir(d.slot.Path); err != nil {
		return err
	}
	d.lease = ""
	return nil
}
