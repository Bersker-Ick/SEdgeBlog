package updater

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"github.com/google/uuid"
)

var errCacheBudget = &updateprotocol.Error{Code: "CACHE_BUDGET_EXCEEDED", Message: "更新缓存空间不足，请清理已结束的下载或提高缓存预算后重试"}

type cacheFile struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}
type cacheEntry struct {
	ManifestDigest string               `json:"manifestDigest"`
	SourceDigest   string               `json:"sourceDigest"`
	Platform       string               `json:"platform"`
	Bundle         updatefeed.Bundle    `json:"bundle"`
	Files          map[string]cacheFile `json:"files"`
}
type cacheLease struct {
	Directory string    `json:"directory"`
	ExpiresAt time.Time `json:"expiresAt"`
}
type cacheAttempt struct {
	Directory      string             `json:"directory"`
	OperationID    string             `json:"operationId"`
	Release        updatefeed.Release `json:"release"`
	ManifestDigest string             `json:"manifestDigest"`
}
type cacheVerifier interface {
	RevalidateBundle(context.Context, updatefeed.Bundle) (updatefeed.Bundle, error)
}

// Downloads and eviction share one mutex. No Engine.mu acquisition is permitted
// here: synchronous repair/theme callers already hold it. Persistent operation,
// plan and reservation records protect files while an async caller saves its result.
func (e *Engine) boundedDownload(ctx context.Context, r updatefeed.Release, dest string, a updateprotocol.Actor) (updatefeed.Bundle, error) {
	e.cacheMu.Lock()
	defer e.cacheMu.Unlock()
	if err := e.budget(a, r, 0, false); err != nil {
		return updatefeed.Bundle{}, err
	}
	if !e.stagingDirectory(dest) {
		return updatefeed.Bundle{}, fault("PLAN_STALE")
	}
	var g Generation
	if err := e.Store.Read("active.json", &g); err != nil {
		return updatefeed.Bundle{}, err
	}
	profile, _ := json.Marshal(e.Profile)
	sourceDigest := digest(profile)
	key := digest([]byte(r.ManifestDigest + "\n" + sourceDigest + "\n" + g.Platform))
	budget := e.Policy().MaxCacheBytes
	var entry cacheEntry
	if e.Store.Read("cache/"+key+".json", &entry) == nil && entry.ManifestDigest == r.ManifestDigest && entry.SourceDigest == sourceDigest && entry.Platform == g.Platform {
		entry.Bundle.Release.ManifestDigest = entry.ManifestDigest
		if err := e.revalidateCachedRelease(ctx, a, r); err != nil {
			return updatefeed.Bundle{}, err
		}
		if bundle, err := e.reuseBundle(ctx, r, entry.Bundle, entry.Files); err == nil {
			if err = e.ensureCacheSpace(budget, 0, map[string]bool{bundle.Directory: true}); err != nil {
				return bundle, err
			}
			return bundle, e.leaseBundle(dest, bundle.Directory)
		} else if fatalCacheError(err) {
			return bundle, err
		}
	}
	// Adopt previously prepared bundles only through current signed identities and
	// the feed's complete local verifier. A source revision change forbids adoption.
	if bundle, found, err := e.legacyCachedBundle(ctx, a, r, g.Platform); err != nil {
		return bundle, err
	} else if found {
		if err = e.ensureCacheSpace(budget, 0, map[string]bool{bundle.Directory: true}); err != nil {
			return bundle, err
		}
		if err = e.indexBundle(key, sourceDigest, g.Platform, bundle); err != nil {
			return bundle, err
		}
		return bundle, e.leaseBundle(dest, bundle.Directory)
	}
	peak, err := cacheDownloadPeak(r, g.Platform)
	if err != nil {
		return updatefeed.Bundle{}, err
	}
	working := dest
	var attempt cacheAttempt
	if e.Store.Read("cache-attempts/"+key+".json", &attempt) == nil {
		attempt.Release.ManifestDigest = attempt.ManifestDigest
		if previous, readErr := e.load(attempt.OperationID); readErr == nil && contains([]string{"failed", "cancelled"}, previous.Phase) && sameCachedRelease(r, attempt.Release) && e.stagingDirectory(attempt.Directory) {
			protected, protectErr := e.protectedCacheDirectories()
			if protectErr != nil {
				return updatefeed.Bundle{}, protectErr
			}
			if !protected[attempt.Directory] {
				working = attempt.Directory
			}
		}
	}
	if err = e.ensureCacheSpace(budget, peak, map[string]bool{working: true}); err != nil {
		return updatefeed.Bundle{}, err
	}
	if err = e.Store.Put("cache-attempts/"+key+".json", cacheAttempt{working, filepath.Base(dest), r, r.ManifestDigest}); err != nil {
		return updatefeed.Bundle{}, err
	}
	if err = e.leaseBundle(dest, working); err != nil {
		return updatefeed.Bundle{}, err
	}
	bundle, err := e.networkDownload(ctx, r, working, a)
	if err != nil {
		_ = os.Remove(filepath.Join(e.Store.root, "cache-leases", filepath.Base(dest)+".json"))
		return bundle, err
	}
	if bundle.Directory != working || !sameCachedRelease(r, bundle.Release) {
		return bundle, fault("PLAN_STALE")
	}
	if err = e.verifyBundleFiles(bundle); err != nil {
		return bundle, err
	}
	if err = e.ensureCacheSpace(budget, 0, map[string]bool{working: true}); err != nil {
		return bundle, err
	}
	if err = e.indexBundle(key, sourceDigest, g.Platform, bundle); err != nil {
		return bundle, err
	}
	return bundle, e.leaseBundle(dest, bundle.Directory)
}

func (e *Engine) revalidateCachedRelease(ctx context.Context, a updateprotocol.Actor, r updatefeed.Release) error {
	// The source is held stable by the caller's Engine.mu or registered download.
	cat, err := e.checkedCatalog(ctx, a)
	if err != nil {
		return err
	}
	for _, current := range cat.Releases {
		if sameCachedRelease(r, current) {
			return nil
		}
	}
	return fault("PLAN_STALE")
}
func (e *Engine) cleanupStaging(path string) error {
	e.cacheMu.Lock()
	defer e.cacheMu.Unlock()
	if !e.stagingDirectory(path) {
		return fault("PLAN_STALE")
	}
	protected, err := e.protectedCacheDirectories()
	if err != nil {
		return err
	}
	if protected[path] || !e.cacheOwnerTerminal(filepath.Base(path)) {
		return fault("UPDATE_BUSY")
	}
	if _, _, err = scanCacheDirectory(path, false); err != nil {
		return err
	}
	return os.RemoveAll(path)
}

func sameCachedRelease(a, b updatefeed.Release) bool {
	if a.ManifestDigest == "" || a.ManifestDigest != b.ManifestDigest || a.Revoked || b.Revoked {
		return false
	}
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}
func (e *Engine) stagingDirectory(path string) bool {
	if filepath.Dir(path) != filepath.Join(e.Store.root, "staging") {
		return false
	}
	parent := filepath.Dir(path)
	if info, err := os.Lstat(parent); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
	} else if !os.IsNotExist(err) {
		return false
	}
	name := filepath.Base(path)
	if name != "enable" {
		if id, err := uuid.Parse(name); err != nil || id.String() != name {
			return false
		}
	}
	resolved, err := filepath.EvalSymlinks(path)
	return os.IsNotExist(err) || err == nil && resolved == path
}
func (e *Engine) leaseBundle(dest, source string) error {
	return e.Store.Put("cache-leases/"+filepath.Base(dest)+".json", cacheLease{source, time.Now().Add(time.Hour)})
}
func (e *Engine) indexBundle(key, source, platform string, b updatefeed.Bundle) error {
	files, _, err := scanCacheDirectory(b.Directory, true)
	if err != nil {
		return err
	}
	return e.Store.Put("cache/"+key+".json", cacheEntry{b.Release.ManifestDigest, source, platform, b, files})
}
func (e *Engine) reuseBundle(ctx context.Context, r updatefeed.Release, b updatefeed.Bundle, expected map[string]cacheFile) (updatefeed.Bundle, error) {
	if !sameCachedRelease(r, b.Release) || !e.stagingDirectory(b.Directory) {
		return b, fault("PLAN_STALE")
	}
	if expected != nil {
		actual, _, err := scanCacheDirectory(b.Directory, true)
		if err != nil || !reflect.DeepEqual(actual, expected) {
			return b, fault("PLAN_STALE")
		}
	}
	if err := e.verifyBundleFiles(b); err != nil {
		return b, err
	}
	if verifier, ok := e.Feed.(cacheVerifier); ok {
		var err error
		b, err = verifier.RevalidateBundle(ctx, b)
		if err != nil {
			return b, err
		}
	} else if len(r.Images) > 0 {
		return b, errors.New("local image revalidation unavailable")
	}
	b.DownloadedBytes = 0
	return b, nil
}
func fatalCacheError(err error) bool {
	return errors.Is(err, updatefeed.ErrLocalStorage) || errors.Is(err, updatefeed.ErrLocalImageImport) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
func (e *Engine) legacyCachedBundle(ctx context.Context, a updateprotocol.Actor, r updatefeed.Release, platform string) (updatefeed.Bundle, bool, error) {
	profile, _ := json.Marshal(e.Profile)
	sourceDigest := digest(profile)
	entries, err := os.ReadDir(filepath.Join(e.Store.root, "plans"))
	if os.IsNotExist(err) {
		return updatefeed.Bundle{}, false, nil
	}
	if err != nil {
		return updatefeed.Bundle{}, false, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		var p Plan
		var saved savedBundle
		if e.Store.Read("plans/"+entry.Name()+"/plan.json", &p) != nil || p.Baseline.Platform != platform || p.SourceProfileRevision != e.Profile.Revision || p.ManifestDigest != r.ManifestDigest || e.Store.Read("plans/"+entry.Name()+"/bundle.json", &saved) != nil {
			continue
		}
		if saved.SourceDigest != "" && saved.SourceDigest != sourceDigest {
			continue
		}
		saved.Bundle.Release.ManifestDigest = saved.ManifestDigest
		if !sameCachedRelease(r, saved.Bundle.Release) {
			continue
		}
		if err := e.revalidateCachedRelease(ctx, a, r); err != nil {
			return updatefeed.Bundle{}, false, err
		}
		if b, err := e.reuseBundle(ctx, r, saved.Bundle, nil); err == nil {
			return b, true, nil
		} else if fatalCacheError(err) {
			return b, false, err
		}
	}
	return updatefeed.Bundle{}, false, nil
}

// Apply may have a newer approval plan than the download. Bind only an already
// verified local bundle; this function has no artifact download path.
func (e *Engine) bindCachedPlan(ctx context.Context, operationID string, p Plan) (updatefeed.Bundle, error) {
	e.cacheMu.Lock()
	defer e.cacheMu.Unlock()
	if p.SourceProfileRevision != e.Profile.Revision || p.ManifestDigest != p.Release.ManifestDigest {
		return updatefeed.Bundle{}, fault("PLAN_STALE")
	}
	if err := e.budget(p.Actor, p.Release, 0, false); err != nil {
		return updatefeed.Bundle{}, err
	}
	profile, _ := json.Marshal(e.Profile)
	source := digest(profile)
	key := digest([]byte(p.ManifestDigest + "\n" + source + "\n" + p.Baseline.Platform))
	var bundle updatefeed.Bundle
	found := false
	var entry cacheEntry
	if e.Store.Read("cache/"+key+".json", &entry) == nil && entry.ManifestDigest == p.ManifestDigest && entry.SourceDigest == source && entry.Platform == p.Baseline.Platform {
		if err := e.revalidateCachedRelease(ctx, p.Actor, p.Release); err != nil {
			return bundle, err
		}
		entry.Bundle.Release.ManifestDigest = entry.ManifestDigest
		var err error
		bundle, err = e.reuseBundle(ctx, p.Release, entry.Bundle, entry.Files)
		if err == nil {
			found = true
		} else if fatalCacheError(err) {
			return bundle, err
		}
	}
	if !found {
		var err error
		bundle, found, err = e.legacyCachedBundle(ctx, p.Actor, p.Release, p.Baseline.Platform)
		if err != nil {
			return bundle, err
		}
	}
	if !found {
		return updatefeed.Bundle{}, &updateprotocol.Error{Code: "DOWNLOAD_REQUIRED", Message: "请先下载此版本，再执行安装"}
	}
	if err := e.ensureCacheSpace(e.Policy().MaxCacheBytes, 0, map[string]bool{bundle.Directory: true}); err != nil {
		return bundle, err
	}
	if err := e.leaseBundle(filepath.Join(e.Store.root, "staging", operationID), bundle.Directory); err != nil {
		return bundle, err
	}
	if err := e.saveBundle(p.PlanID, bundle); err != nil {
		return bundle, err
	}
	return bundle, nil
}

// Bound retained archives plus the largest in-flight OCI expansion/save. Signed
// image budgets cover payloads; fixed allowances cover bounded tar/config headers.
func cacheDownloadPeak(r updatefeed.Release, platform string) (int64, error) {
	var retained, extra int64
	add := func(n int64) error {
		if n < 0 || retained > math.MaxInt64-n {
			return errCacheBudget
		}
		retained += n
		return nil
	}
	for _, a := range r.Artifacts {
		if err := add(a.Length); err != nil {
			return 0, err
		}
	}
	for _, image := range r.Images {
		p, ok := image.Platforms[platform]
		if !ok || p.ExpandedBytes <= 0 || p.DownloadBytes <= 0 || p.ExpandedBytes > (math.MaxInt64-(32<<20))/3 || p.DownloadBytes > math.MaxInt64-2*p.ExpandedBytes-(32<<20) {
			return 0, errCacheBudget
		}
		if err := add(p.ExpandedBytes + (16 << 20)); err != nil {
			return 0, err
		}
		peak := p.DownloadBytes + 2*p.ExpandedBytes + (32 << 20)
		if peak > extra {
			extra = peak
		}
	}
	if err := add(extra); err != nil {
		return 0, err
	}
	return retained, nil
}

// WalkDir never follows symlinks. Unknown special files make quota admission
// fail closed; cleanup is restricted further to registered operation directories.
func scanCacheDirectory(root string, hash bool) (map[string]cacheFile, int64, error) {
	files := map[string]cacheFile{}
	if _, err := os.Lstat(root); os.IsNotExist(err) {
		return files, 0, nil
	} else if err != nil {
		return nil, 0, err
	}
	var total int64
	count := 0
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		count++
		if count > 100000 {
			return errCacheBudget
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("unsafe cache symlink")
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() < 0 || total > math.MaxInt64-info.Size() {
			return errCacheBudget
		}
		total += info.Size()
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		item := cacheFile{Size: info.Size()}
		if hash {
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			h := sha256.New()
			n, err := io.Copy(h, io.LimitReader(f, info.Size()+1))
			f.Close()
			if err != nil {
				return err
			}
			if n != info.Size() {
				return errors.New("cache changed during validation")
			}
			item.SHA256 = hex.EncodeToString(h.Sum(nil))
		}
		files[rel] = item
		return nil
	})
	return files, total, err
}

func (e *Engine) ensureCacheSpace(limit, reserve int64, keep map[string]bool) error {
	if limit < 0 || reserve < 0 || reserve > limit {
		return errCacheBudget
	}
	_, used, err := scanCacheDirectory(filepath.Join(e.Store.root, "staging"), false)
	if err != nil {
		return err
	}
	_, self, err := scanCacheDirectory(filepath.Join(e.Store.root, "self-staging"), false)
	if err != nil {
		return err
	}
	if self > math.MaxInt64-used {
		return errCacheBudget
	}
	used += self
	if used <= limit-reserve {
		return nil
	}
	protected, err := e.protectedCacheDirectories()
	if err != nil {
		return err
	}
	for path := range keep {
		protected[path] = true
	}
	entries, err := os.ReadDir(filepath.Join(e.Store.root, "staging"))
	if os.IsNotExist(err) {
		return errCacheBudget
	}
	if err != nil {
		return err
	}
	type candidate struct {
		path string
		at   time.Time
		size int64
	}
	var candidates []candidate
	for _, entry := range entries {
		path := filepath.Join(e.Store.root, "staging", entry.Name())
		if !entry.IsDir() || protected[path] || !e.stagingDirectory(path) || !e.cacheOwnerTerminal(entry.Name()) {
			continue
		}
		_, size, err := scanCacheDirectory(path, false)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		candidates = append(candidates, candidate{path, info.ModTime(), size})
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].at.Before(candidates[j].at) })
	for _, candidate := range candidates {
		if err := os.RemoveAll(candidate.path); err != nil {
			return err
		}
		used -= candidate.size
		if used <= limit-reserve {
			return nil
		}
	}
	return errCacheBudget
}
func (e *Engine) cacheOwnerTerminal(name string) bool {
	if name == "enable" {
		var state enableRecoveryState
		return e.Store.Read("enable-state.json", &state) == nil && contains([]string{"succeeded", "rolled_back"}, state.Phase)
	}
	o, err := e.load(name)
	return err == nil && contains([]string{"prepared", "succeeded", "failed", "cancelled", "rolled_back", "blocked"}, o.Phase)
}

func (e *Engine) protectedCacheDirectories() (map[string]bool, error) {
	protected := map[string]bool{}
	plans := map[string]bool{}
	pin := func(path string) {
		if e.stagingDirectory(path) {
			protected[path] = true
		}
	}
	entries, err := os.ReadDir(filepath.Join(e.Store.root, "plans"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		var p Plan
		if e.Store.Read("plans/"+entry.Name()+"/plan.json", &p) != nil {
			continue
		}
		expires, err := time.Parse(time.RFC3339, p.ExpiresAt)
		if err == nil && time.Now().Before(expires) {
			plans[entry.Name()] = true
		}
	}
	entries, err = os.ReadDir(filepath.Join(e.Store.root, "reservations"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, entry := range entries {
		var r reservation
		if e.Store.Read("reservations/"+entry.Name(), &r) != nil {
			return nil, fault("RECOVERY_REQUIRED")
		}
		if time.Now().Before(r.ExpiresAt) {
			plans[r.PlanID] = true
		}
	}
	entries, err = os.ReadDir(filepath.Join(e.Store.root, "operations"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		o, err := e.load(entry.Name())
		if err != nil {
			return nil, err
		}
		if !e.cacheOwnerTerminal(entry.Name()) {
			plans[o.PlanID] = true
			pin(filepath.Join(e.Store.root, "staging", entry.Name()))
		}
	}
	for id := range plans {
		var b savedBundle
		if e.Store.Read("plans/"+id+"/bundle.json", &b) == nil {
			pin(b.Bundle.Directory)
		}
	}
	entries, err = os.ReadDir(filepath.Join(e.Store.root, "cache-leases"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, entry := range entries {
		var l cacheLease
		if e.Store.Read("cache-leases/"+entry.Name(), &l) != nil {
			return nil, fault("RECOVERY_REQUIRED")
		}
		o, operationErr := e.load(strings.TrimSuffix(entry.Name(), ".json"))
		if operationErr == nil && contains([]string{"failed", "cancelled"}, o.Phase) {
			continue
		}
		if time.Now().Before(l.ExpiresAt) || operationErr == nil && !e.cacheOwnerTerminal(o.OperationID) {
			pin(l.Directory)
		}
	}
	// Generations/checkpoints normally contain no staging paths. Keep any explicit
	// path reference if a retained configuration or future format introduces one.
	var visit func(any)
	visit = func(v any) {
		switch value := v.(type) {
		case string:
			prefix := filepath.Join(e.Store.root, "staging") + string(os.PathSeparator)
			if strings.HasPrefix(value, prefix) {
				part := strings.Split(strings.TrimPrefix(value, prefix), string(os.PathSeparator))[0]
				pin(filepath.Join(e.Store.root, "staging", part))
			}
		case []any:
			for _, item := range value {
				visit(item)
			}
		case map[string]any:
			for _, item := range value {
				visit(item)
			}
		}
	}
	for _, name := range []string{"active.json", "generations", "checkpoints"} {
		err = filepath.WalkDir(filepath.Join(e.Store.root, name), func(path string, entry os.DirEntry, err error) error {
			if os.IsNotExist(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return fault("RECOVERY_REQUIRED")
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".json") {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Size() > 8<<20 {
				return errCacheBudget
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			var value any
			if json.Unmarshal(raw, &value) != nil {
				return fault("RECOVERY_REQUIRED")
			}
			visit(value)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return protected, nil
}
