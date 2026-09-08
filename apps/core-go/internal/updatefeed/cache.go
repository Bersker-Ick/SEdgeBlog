package updatefeed

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

var errInvalidCachedArtifact = errors.New("cached update artifact failed verification")

type archiveManifest struct {
	Config   string
	RepoTags []string
	Layers   []string
}
type archiveConfig struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	RootFS       struct {
		Type    string   `json:"type"`
		DiffIDs []string `json:"diff_ids"`
	} `json:"rootfs"`
}

// RevalidateBundle performs no network requests. The caller must match Release
// against current trusted metadata and own the cache directory exclusively.
// Every file is checked again; Images supplied by the caller are not trusted.
func (s *Service) RevalidateBundle(ctx context.Context, bundle Bundle) (result Bundle, resultErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() {
		if errors.Is(resultErr, os.ErrNotExist) {
			resultErr = errInvalidCachedArtifact
			return
		}
		resultErr = localStorageError(resultErr)
	}()
	result = Bundle{Release: bundle.Release, Directory: bundle.Directory, Artifacts: map[string]string{}, Images: map[string]string{}}
	if bundle.Release.Revoked {
		return Bundle{}, errInvalidCachedArtifact
	}
	for _, artifact := range bundle.Release.Artifacts {
		path, err := cachePath(bundle.Directory, artifact.Name)
		if err != nil {
			return Bundle{}, err
		}
		if err = verifyCachedArtifact(ctx, path, artifact); err != nil {
			return Bundle{}, err
		}
		result.Artifacts[artifact.Name] = path
	}
	for _, image := range bundle.Release.Images {
		id, err := s.reuseImageArchive(ctx, bundle.Directory, image)
		if err != nil {
			return Bundle{}, err
		}
		result.Images[image.Role] = id
	}
	return result, nil
}

func cachePath(dir, name string) (string, error) {
	if name == "" || filepath.Base(name) != name || name == "." || name == ".." {
		return "", errInvalidCachedArtifact
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errInvalidCachedArtifact
	}
	return filepath.Join(dir, name), nil
}
func openCachedFile(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errInvalidCachedArtifact
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) {
		file.Close()
		return nil, errInvalidCachedArtifact
	}
	return file, nil
}

type cacheContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r cacheContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
func verifyCachedArtifact(ctx context.Context, path string, a Artifact) error {
	f, err := openCachedFile(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if a.Length < 0 || info.Size() != a.Length {
		return errInvalidCachedArtifact
	}
	h := sha256.New()
	if _, err = io.Copy(h, cacheContextReader{ctx, f}); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != a.SHA256 {
		return errInvalidCachedArtifact
	}
	return nil
}

// Our local import format contains only a config, sequential uncompressed
// layers, and one manifest. Hash all layer bytes without writing a second tar.
func verifyImageArchive(ctx context.Context, path, platform string, p ImagePlatform) (string, error) {
	if !ociDigest.MatchString(p.ConfigDigest) || p.ExpandedBytes < 1 {
		return "", errInvalidCachedArtifact
	}
	f, err := openCachedFile(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	tr := tar.NewReader(cacheContextReader{ctx, f})
	configName := strings.TrimPrefix(p.ConfigDigest, "sha256:") + ".json"
	var config archiveConfig
	var manifest []archiveManifest
	configSeen, manifestSeen := false, false
	layers := []string{}
	digests := []string{}
	remaining := p.ExpandedBytes
	for {
		header, e := tr.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return "", errInvalidCachedArtifact
		}
		if header.Typeflag != tar.TypeReg || header.Size < 0 {
			return "", errInvalidCachedArtifact
		}
		switch {
		case header.Name == configName:
			if configSeen || header.Size > 4<<20 {
				return "", errInvalidCachedArtifact
			}
			configSeen = true
			raw, e := io.ReadAll(tr)
			if e != nil {
				return "", e
			}
			if "sha256:"+SHA256(raw) != p.ConfigDigest || json.Unmarshal(raw, &config) != nil {
				return "", errInvalidCachedArtifact
			}
		case header.Name == "manifest.json":
			if manifestSeen || header.Size > 4<<20 {
				return "", errInvalidCachedArtifact
			}
			manifestSeen = true
			raw, e := io.ReadAll(tr)
			if e != nil || json.Unmarshal(raw, &manifest) != nil {
				return "", errInvalidCachedArtifact
			}
		case header.Name == fmt.Sprintf("layers/%03d.tar", len(layers)):
			if len(layers) >= 200 || header.Size > remaining {
				return "", errInvalidCachedArtifact
			}
			remaining -= header.Size
			h := sha256.New()
			if _, e := io.Copy(h, tr); e != nil {
				return "", e
			}
			layers = append(layers, header.Name)
			digests = append(digests, "sha256:"+hex.EncodeToString(h.Sum(nil)))
		default:
			return "", errInvalidCachedArtifact
		}
	}
	tag := "sedge-update-import:" + strings.TrimPrefix(p.ConfigDigest, "sha256:")
	if !configSeen || !manifestSeen || config.OS+"/"+config.Architecture != platform || config.RootFS.Type != "layers" || len(manifest) != 1 || manifest[0].Config != configName || len(manifest[0].RepoTags) != 1 || manifest[0].RepoTags[0] != tag || len(manifest[0].Layers) != len(layers) || len(config.RootFS.DiffIDs) != len(layers) {
		return "", errInvalidCachedArtifact
	}
	for n := range layers {
		if manifest[0].Layers[n] != layers[n] || config.RootFS.DiffIDs[n] != digests[n] {
			return "", errInvalidCachedArtifact
		}
	}
	return tag, nil
}

func (s *Service) reuseImageArchive(ctx context.Context, dir string, image Image) (string, error) {
	p, ok := image.Platforms[s.cfg.Platform]
	if !ok {
		return "", errInvalidCachedArtifact
	}
	path, err := cachePath(dir, image.Role+".docker.tar")
	if err != nil {
		return "", err
	}
	tag, err := verifyImageArchive(ctx, path, s.cfg.Platform, p)
	if err != nil {
		return "", err
	}
	if id, err := s.inspectCachedImage(ctx, tag, p.ConfigDigest); err == nil {
		return id, nil
	}
	var diagnostic localDiagnostic
	command := exec.CommandContext(ctx, s.cfg.DockerBinary, "image", "load", "--input", path)
	command.Stderr = &diagnostic
	if err = command.Run(); err != nil {
		return "", localDockerError(err, diagnostic.data)
	}
	return s.inspectCachedImage(ctx, tag, p.ConfigDigest)
}
func (s *Service) inspectCachedImage(ctx context.Context, tag, configDigest string) (string, error) {
	raw, err := exec.CommandContext(ctx, s.cfg.DockerBinary, "image", "inspect", "--format", "{{.Id}}", tag).Output()
	id := strings.TrimSpace(string(raw))
	if err != nil || !ociDigest.MatchString(id) {
		return "", ErrLocalImageImport
	}
	if id == configDigest {
		return id, nil
	}
	// Docker's containerd image store can identify an OCI manifest/index rather
	// than its config. Stream the saved image to verify the exact config bytes.
	command := exec.CommandContext(ctx, s.cfg.DockerBinary, "image", "save", id)
	var diagnostic localDiagnostic
	command.Stderr = &diagnostic
	pipe, err := command.StdoutPipe()
	if err != nil {
		return "", ErrLocalImageImport
	}
	if err = command.Start(); err != nil {
		return "", ErrLocalImageImport
	}
	digestHex := strings.TrimPrefix(configDigest, "sha256:")
	configPaths := map[string]bool{digestHex + ".json": true, "blobs/sha256/" + digestHex: true}
	found := map[string]bool{}
	var manifest []archiveManifest
	tr := tar.NewReader(cacheContextReader{ctx, pipe})
	valid := true
	for {
		h, e := tr.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			valid = false
			break
		}
		if h.Typeflag == tar.TypeReg && (configPaths[h.Name] || h.Name == "manifest.json") {
			if h.Size > 4<<20 {
				valid = false
				break
			}
			data, e := io.ReadAll(tr)
			if e != nil {
				valid = false
				break
			}
			if h.Name == "manifest.json" {
				if json.Unmarshal(data, &manifest) != nil {
					valid = false
					break
				}
			} else if "sha256:"+SHA256(data) == configDigest {
				found[h.Name] = true
			}
		}
	}
	// Consume tar padding before waiting, so a full pipe cannot block the child.
	if valid {
		_, err = io.Copy(io.Discard, pipe)
		if err != nil {
			valid = false
		}
	}
	pipe.Close()
	waitErr := command.Wait()
	if waitErr != nil {
		return "", localDockerError(waitErr, diagnostic.data)
	}
	if !valid || len(manifest) != 1 || !found[manifest[0].Config] {
		return "", ErrLocalImageImport
	}
	return id, nil
}
