package updatefeed

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/theupdateframework/go-tuf/v2/metadata"
	"golang.org/x/sys/unix"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// CopyOCIToStaticMirror preserves every index, platform, config and layer byte.
// A static HTTPS server can expose the resulting /v2 paths read-only; no registry
// write credential or upstream service is needed by download clients.
func CopyOCIToStaticMirror(image Image, layout, dest string) error {
	if !ociDigest.MatchString(image.IndexDigest) {
		return errors.New("invalid mirror OCI index")
	}
	parts := strings.SplitN(image.Repository, "/", 2)
	if len(parts) != 2 || strings.Contains(parts[1], "..") || strings.ContainsAny(parts[1], "\\?#@") {
		return errors.New("invalid logical OCI repository")
	}
	repository := parts[1]
	visited := map[string]bool{}
	read := func(digest string, max int64) ([]byte, error) {
		if !ociDigest.MatchString(digest) {
			return nil, errors.New("invalid mirror OCI digest")
		}
		p := filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(digest, "sha256:"))
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() || info.Size() > max {
			return nil, errors.New("mirror OCI object missing")
		}
		b, err := os.ReadFile(p)
		if err != nil || "sha256:"+SHA256(b) != digest {
			return nil, errors.New("mirror OCI digest mismatch")
		}
		return b, nil
	}
	indexBytes, err := read(image.IndexDigest, 4<<20)
	if err != nil {
		return err
	}
	index, err := parseManifest(indexBytes)
	if err != nil {
		return err
	}
	for platform, mapping := range image.Platforms {
		found := false
		for _, d := range index.Manifests {
			if d.Platform.OS+"/"+d.Platform.Architecture == platform && d.Digest == mapping.ManifestDigest {
				found = true
			}
		}
		if !found {
			return errors.New("mirror lacks signed platform mapping")
		}
		b, err := read(mapping.ManifestDigest, 4<<20)
		if err != nil {
			return err
		}
		m, err := parseManifest(b)
		if err != nil || m.Config.Digest != mapping.ConfigDigest {
			return errors.New("mirror config mapping mismatch")
		}
		configBytes, err := read(m.Config.Digest, 4<<20)
		if err != nil {
			return err
		}
		var config struct {
			OS           string `json:"os"`
			Architecture string `json:"architecture"`
		}
		if json.Unmarshal(configBytes, &config) != nil || config.OS+"/"+config.Architecture != platform {
			return errors.New("mirror config platform mismatch")
		}
	}
	var walk func(string, int) error
	walk = func(digest string, depth int) error {
		if visited[digest] {
			return nil
		}
		if depth > 4 || len(visited) > 2000 {
			return errors.New("mirror OCI graph limit exceeded")
		}
		visited[digest] = true
		b, err := read(digest, 4<<20)
		if err != nil {
			return err
		}
		m, err := parseManifest(b)
		if err != nil {
			return err
		}
		path := filepath.Join(dest, "v2", repository, "manifests", digest)
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		if err = atomicWrite(path, b); err != nil {
			return err
		}
		for _, child := range m.Manifests {
			if err = walk(child.Digest, depth+1); err != nil {
				return err
			}
		}
		blobs := append([]ociDescriptor{}, m.Layers...)
		if m.Config.Digest != "" {
			blobs = append(blobs, m.Config)
		}
		for _, blob := range blobs {
			if !ociDigest.MatchString(blob.Digest) || blob.Size < 1 {
				return errors.New("invalid mirror blob")
			}
			source := filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(blob.Digest, "sha256:"))
			info, err := os.Lstat(source)
			if err != nil || !info.Mode().IsRegular() || info.Size() != blob.Size {
				return errors.New("mirror OCI blob missing")
			}
			got, err := fileDigest(source)
			if err != nil || got != blob.Digest {
				return errors.New("mirror OCI blob digest mismatch")
			}
			target := filepath.Join(dest, "v2", repository, "blobs", blob.Digest)
			if err = streamCopyRegular(source, target); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(image.IndexDigest, 0)
}
func streamCopyRegular(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(dst), ".mirror-")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	defer out.Close()
	if err = out.Chmod(0600); err != nil {
		return err
	}
	if _, err = io.Copy(out, in); err == nil {
		err = out.Sync()
	}
	if err != nil {
		return err
	}
	out.Close()
	return os.Rename(out.Name(), dst)
}

// SyncPreparedMirror only promotes the untrusted locator after verifying every
// byte against the source inventory produced by preparation. Existing snapshots
// are retained; interrupted copies leave the prior index active.
func SyncPreparedMirror(source, destination, rootFile string) error {
	if err := os.MkdirAll(destination, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(destination, ".mirror.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	defer unix.Flock(int(lock.Fd()), unix.LOCK_UN)

	if err := VerifyPreparedMirror(source, rootFile); err != nil {
		return err
	}
	index, err := os.ReadFile(filepath.Join(source, "index.json"))
	if err != nil {
		return err
	}
	var pointer struct {
		SchemaVersion int    `json:"schemaVersion"`
		SnapshotID    string `json:"snapshotId"`
	}
	if json.Unmarshal(index, &pointer) != nil || pointer.SchemaVersion != 1 || !snapshotID.MatchString(pointer.SnapshotID) {
		return errors.New("invalid mirror snapshot pointer")
	}
	if _, e := os.Stat(filepath.Join(destination, "index.json")); e == nil {
		if e = VerifyPreparedMirror(destination, rootFile); e != nil {
			return e
		}
		if e = compareMirrorWatermarks(source, destination); e != nil {
			return e
		}
	}
	inventoryBytes, err := os.ReadFile(filepath.Join(source, "inventory.json"))
	if err != nil {
		return err
	}
	var inventory map[string]string
	if json.Unmarshal(inventoryBytes, &inventory) != nil || len(inventory) > 100000 {
		return errors.New("invalid prepared mirror inventory")
	}
	actualFiles := map[string]bool{}
	err = filepath.WalkDir(source, func(p string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() {
			return nil
		}
		name, e := filepath.Rel(source, p)
		if e != nil {
			return e
		}
		if name == "index.json" || name == "inventory.json" || name == ".mirror.lock" {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return errors.New("mirror source contains symlink")
		}
		actualFiles[filepath.ToSlash(name)] = true
		return nil
	})
	if err != nil {
		return err
	}
	if len(actualFiles) != len(inventory) {
		return errors.New("prepared inventory is incomplete")
	}
	for name := range actualFiles {
		if _, ok := inventory[name]; !ok {
			return errors.New("prepared inventory omitted required file")
		}
	}
	for name, expected := range inventory {
		if name == "index.json" || filepath.IsAbs(name) || strings.Contains(name, "..") || strings.Contains(name, "\\") || !hashID.MatchString(expected) {
			return errors.New("invalid mirror inventory path")
		}
		src := filepath.Join(source, filepath.FromSlash(name))
		info, err := os.Lstat(src)
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("unsafe mirror source file")
		}
		actual, err := fileDigest(src)
		if err != nil || actual != "sha256:"+expected {
			return fmt.Errorf("prepared mirror file integrity failed: %s", name)
		}
		dst := filepath.Join(destination, filepath.FromSlash(name))
		if err = streamCopyRegular(src, dst); err != nil {
			return err
		}
		actual, err = fileDigest(dst)
		if err != nil || actual != "sha256:"+expected {
			return errors.New("destination mirror verification failed")
		}
	}
	if err = os.MkdirAll(destination, 0700); err != nil {
		return err
	}
	if err = atomicWrite(filepath.Join(destination, "inventory.json"), inventoryBytes); err != nil {
		return err
	}
	return atomicWrite(filepath.Join(destination, "index.json"), index)
}
func writeInventory(dir string) error {
	entries := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		name, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if name == "index.json" || name == "inventory.json" {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return errors.New("mirror contains symlink")
		}
		hash, err := fileDigest(p)
		if err != nil {
			return err
		}
		entries[filepath.ToSlash(name)] = strings.TrimPrefix(hash, "sha256:")
		return nil
	})
	if err != nil {
		return err
	}
	b, _ := json.Marshal(entries)
	return atomicWrite(filepath.Join(dir, "inventory.json"), b)
}

func compareMirrorWatermarks(source, destination string) error {
	read := func(dir string) (map[string]int64, error) {
		indexBytes, e := os.ReadFile(filepath.Join(dir, "index.json"))
		if e != nil {
			return nil, e
		}
		var index struct {
			SnapshotID string `json:"snapshotId"`
		}
		if json.Unmarshal(indexBytes, &index) != nil || !snapshotID.MatchString(index.SnapshotID) {
			return nil, errors.New("invalid mirror index")
		}
		base := filepath.Join(dir, "snapshots", index.SnapshotID, "metadata")
		tsBytes, e := os.ReadFile(filepath.Join(base, "timestamp.json"))
		if e != nil {
			return nil, e
		}
		ts, e := metadata.Timestamp().FromBytes(tsBytes)
		if e != nil {
			return nil, e
		}
		snapshotVersion := ts.Signed.Meta["snapshot.json"].Version
		sb, e := os.ReadFile(filepath.Join(base, fmt.Sprintf("%d.snapshot.json", snapshotVersion)))
		if e != nil {
			return nil, e
		}
		snapshot, e := metadata.Snapshot().FromBytes(sb)
		if e != nil {
			return nil, e
		}
		out := map[string]int64{"timestamp": ts.Signed.Version, "snapshot": snapshotVersion}
		for role, info := range snapshot.Signed.Meta {
			out[role] = info.Version
		}
		return out, nil
	}
	next, e := read(source)
	if e != nil {
		return e
	}
	current, e := read(destination)
	if e != nil {
		return e
	}
	for role, version := range current {
		incoming, ok := next[role]
		if !ok || incoming < version {
			return errors.New("mirror synchronization would roll back signed metadata")
		}
	}
	return nil
}
