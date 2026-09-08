package updatefeed

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/theupdateframework/go-tuf/v2/metadata"
	tufconfig "github.com/theupdateframework/go-tuf/v2/metadata/config"
	"github.com/theupdateframework/go-tuf/v2/metadata/updater"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type localMirrorFetcher struct{ directory string }

func (f localMirrorFetcher) DownloadFile(raw string, max int64, _ time.Duration) ([]byte, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host != "prepared.invalid" || strings.Contains(u.Path, "..") || strings.Contains(u.Path, "\\") {
		return nil, errors.New("invalid prepared mirror path")
	}
	p := filepath.Join(f.directory, filepath.FromSlash(strings.TrimPrefix(u.Path, "/")))
	resolved, err := filepath.EvalSymlinks(p)
	if os.IsNotExist(err) {
		return nil, &metadata.ErrDownloadHTTP{StatusCode: 404, URL: "prepared mirror"}
	}
	abs, _ := filepath.Abs(p)
	if err != nil || resolved != abs {
		return nil, errors.New("unsafe prepared mirror path")
	}
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() || info.Size() > max {
		return nil, errors.New("prepared mirror object unavailable")
	}
	return os.ReadFile(p)
}

// VerifyPreparedMirror replays the official TUF update protocol using a trusted
// root supplied independently of the copied directory, then checks signatures.
func VerifyPreparedMirror(directory, rootFile string) error {
	canonical, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return err
	}
	directory = canonical
	root, err := os.ReadFile(rootFile)
	if err != nil {
		return err
	}
	index, err := os.ReadFile(filepath.Join(directory, "index.json"))
	if err != nil {
		return err
	}
	var pointer struct {
		SchemaVersion int    `json:"schemaVersion"`
		SnapshotID    string `json:"snapshotId"`
	}
	if json.Unmarshal(index, &pointer) != nil || pointer.SchemaVersion != 1 || !snapshotID.MatchString(pointer.SnapshotID) {
		return errors.New("invalid prepared snapshot locator")
	}
	base := "https://prepared.invalid/snapshots/" + pointer.SnapshotID
	cfg, err := tufconfig.New(base+"/metadata/", root)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "sedge-release-verify-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	cfg.Fetcher = localMirrorFetcher{directory}
	cfg.LocalMetadataDir = filepath.Join(dir, "metadata")
	cfg.LocalTargetsDir = filepath.Join(dir, "targets")
	cfg.RemoteTargetsURL = base + "/targets/"
	up, err := updater.New(cfg)
	if err != nil {
		return err
	}
	if err = up.Refresh(); err != nil {
		return fmt.Errorf("prepared mirror TUF verification failed: %w", err)
	}
	target := func(name string) ([]byte, error) {
		tf, err := up.GetTargetInfo(name)
		if err != nil {
			return nil, err
		}
		if tf.Length > 4<<20 {
			return nil, errors.New("prepared target too large")
		}
		_, b, err := up.DownloadTarget(tf, "", cfg.RemoteTargetsURL)
		return b, err
	}
	if _, ok := up.GetTopLevelTargets()["trust/artifact-keys.json"]; !ok {
		return errors.New("prepared signing policy is not top-level")
	}
	policyBytes, err := target("trust/artifact-keys.json")
	if err != nil {
		return err
	}
	var policy KeyPolicy
	if json.Unmarshal(policyBytes, &policy) != nil {
		return errors.New("prepared signing policy invalid")
	}
	s := Service{keys: policy}
	for _, kind := range []string{"system", "theme", "updater"} {
		raw, err := target(kind + "/catalog.json")
		if err != nil {
			return err
		}
		var names []string
		if json.Unmarshal(raw, &names) != nil || len(names) > 200 {
			return errors.New("prepared catalog invalid")
		}
		for _, name := range names {
			if !strings.HasPrefix(name, kind+"/") || strings.Contains(name, "..") {
				return errors.New("prepared catalog scope invalid")
			}
			raw, err = target(name)
			if err != nil {
				return err
			}
			var d Descriptor
			if json.Unmarshal(raw, &d) != nil || d.Kind != kind {
				return errors.New("prepared descriptor invalid")
			}
			objects := filepath.Join(directory, "objects", "sha256")
			manifest, err := readVerifiedLocalObject(objects, d.Manifest.Object)
			if err != nil {
				return err
			}
			sig, err := readVerifiedLocalObject(objects, d.Manifest.Signature)
			if err != nil {
				return err
			}
			verified := false
			for keyID := range policy.Keys {
				if s.verifySignature(kind, keyID, manifest, sig) == nil {
					verified = true
				}
			}
			if !verified {
				return errors.New("prepared manifest signature failed")
			}
			var r Release
			if json.Unmarshal(manifest, &r) != nil || r.ID != d.ReleaseID || r.Version != d.Version || r.PublisherID != policy.PublisherID || r.RepositoryID != d.RepositoryID {
				return errors.New("prepared release identity mismatch")
			}
			if err = validateRelease(r); err != nil {
				return err
			}
			artifacts := append([]Artifact{}, r.Artifacts...)
			for _, image := range r.Images {
				artifacts = append(artifacts, image.Signature)
				if err = verifyStaticOCI(directory, image); err != nil {
					return err
				}
			}
			for _, a := range artifacts {
				b, err := readVerifiedLocalObject(objects, Object{a.AssetID, a.Length, a.SHA256})
				if err != nil {
					return err
				}
				sig, err := readVerifiedLocalObject(objects, Object{a.SignatureAssetID, a.SignatureLength, a.SignatureSHA256})
				if err != nil {
					return err
				}
				if err = s.verifySignature(kind, a.KeyID, b, sig); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
func verifyStaticOCI(directory string, image Image) error {
	parts := strings.SplitN(image.Repository, "/", 2)
	if len(parts) != 2 || strings.Contains(parts[1], "..") {
		return errors.New("invalid mirror OCI identity")
	}
	root := filepath.Join(directory, "v2", parts[1])
	seen := map[string]bool{}
	var walk func(string, int) error
	walk = func(digest string, depth int) error {
		if !ociDigest.MatchString(digest) || depth > 4 || len(seen) > 2000 {
			return errors.New("invalid static OCI graph")
		}
		if seen[digest] {
			return nil
		}
		seen[digest] = true
		b, err := os.ReadFile(filepath.Join(root, "manifests", digest))
		if err != nil || "sha256:"+SHA256(b) != digest {
			return errors.New("static OCI manifest digest mismatch")
		}
		m, err := parseManifest(b)
		if err != nil {
			return err
		}
		for _, d := range m.Manifests {
			if err = walk(d.Digest, depth+1); err != nil {
				return err
			}
		}
		blobs := append([]ociDescriptor{}, m.Layers...)
		if m.Config.Digest != "" {
			blobs = append(blobs, m.Config)
		}
		for _, blob := range blobs {
			if !ociDigest.MatchString(blob.Digest) {
				return errors.New("invalid static blob identity")
			}
			p := filepath.Join(root, "blobs", blob.Digest)
			info, err := os.Lstat(p)
			if err != nil || !info.Mode().IsRegular() || info.Size() != blob.Size {
				return errors.New("static OCI blob missing")
			}
			got, err := fileDigest(p)
			if err != nil || got != blob.Digest {
				return errors.New("static OCI blob digest mismatch")
			}
		}
		return nil
	}
	return walk(image.IndexDigest, 0)
}
