package updatefeed

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func fileDigest(path string) (string, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", e
	}
	defer f.Close()
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		return "", e
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}
func (s *Service) blobToFile(t *transport, e ImageEndpoint, repo string, d ociDescriptor, dest string) error {
	if !ociDigest.MatchString(d.Digest) || d.Size < 1 {
		return errors.New("invalid OCI blob descriptor")
	}
	headers := http.Header{}
	credential := e.CredentialRef
	if token := t.tokens[e.RegistryOrigin+"/"+repo]; token != "" {
		headers.Set("Authorization", token)
		credential = ""
	}
	raw := strings.TrimRight(e.RegistryOrigin, "/") + "/v2/" + repo + "/blobs/" + d.Digest
	if err := t.toFile(raw, credential, d.Size, headers, dest); err != nil {
		return err
	}
	got, err := fileDigest(dest)
	if err != nil || got != d.Digest {
		return errors.New("OCI blob digest mismatch")
	}
	return nil
}
func (s *Service) importArchive(t *transport, e ImageEndpoint, repo string, i Image, p ImagePlatform, m ociManifest, config []byte, diffIDs []string, dest string) (imageID string, resultErr error) {
	defer func() { resultErr = localStorageError(resultErr) }()
	if p.ExpandedBytes < 1 || p.DownloadBytes < 1 {
		return "", errors.New("OCI image budgets missing")
	}
	var compressed int64
	for _, l := range m.Layers {
		if l.Size < 1 || l.Size > p.DownloadBytes-compressed {
			return "", errors.New("OCI image exceeds signed download budget")
		}
		compressed += l.Size
	}
	dir, err := os.MkdirTemp(dest, ".oci-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	file, err := os.OpenFile(filepath.Join(dir, "image.tar"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	defer file.Close()
	tw := tar.NewWriter(file)
	write := func(name string, b []byte) error {
		if e := tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(b))}); e != nil {
			return e
		}
		_, e := tw.Write(b)
		return e
	}
	configName := strings.TrimPrefix(p.ConfigDigest, "sha256:") + ".json"
	if err = write(configName, config); err != nil {
		return "", err
	}
	names := []string{}
	remaining := p.ExpandedBytes
	for idx, l := range m.Layers {
		blobPath := filepath.Join(dir, "compressed")
		if err = s.blobToFile(t, e, repo, l, blobPath); err != nil {
			return "", err
		}
		blob, err := os.Open(blobPath)
		if err != nil {
			return "", err
		}
		var reader io.Reader = blob
		var gz *gzip.Reader
		if strings.Contains(l.MediaType, "gzip") {
			gz, err = gzip.NewReader(blob)
			if err != nil {
				blob.Close()
				return "", errors.New("OCI layer compression invalid")
			}
			reader = gz
		} else if l.MediaType != "application/vnd.oci.image.layer.v1.tar" {
			blob.Close()
			return "", errors.New("unsupported OCI layer compression")
		}
		expandedPath := filepath.Join(dir, "expanded")
		expanded, err := os.OpenFile(expandedPath, os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0600)
		if err != nil {
			blob.Close()
			return "", err
		}
		hash := sha256.New()
		n, err := io.Copy(io.MultiWriter(expanded, hash), io.LimitReader(reader, remaining+1))
		if gz != nil {
			gz.Close()
		}
		blob.Close()
		if err != nil || n > remaining {
			expanded.Close()
			return "", errors.New("OCI expanded layer budget exceeded")
		}
		remaining -= n
		if "sha256:"+hex.EncodeToString(hash.Sum(nil)) != diffIDs[idx] {
			expanded.Close()
			return "", errors.New("OCI layer diff digest mismatch")
		}
		name := fmt.Sprintf("layers/%03d.tar", idx)
		if err = tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: n}); err != nil {
			expanded.Close()
			return "", err
		}
		if _, err = expanded.Seek(0, 0); err == nil {
			_, err = io.Copy(tw, expanded)
		}
		expanded.Close()
		if err != nil {
			return "", err
		}
		names = append(names, name)
	}
	tag := "sedge-update-import:" + strings.TrimPrefix(p.ConfigDigest, "sha256:")
	manifest, _ := json.Marshal([]struct {
		Config   string
		RepoTags []string
		Layers   []string
	}{{configName, []string{tag}, names}})
	if err = write("manifest.json", manifest); err != nil {
		return "", err
	}
	if err = tw.Close(); err == nil {
		err = file.Sync()
	}
	if err != nil {
		return "", err
	}
	file.Close()
	archive := filepath.Join(dest, i.Role+".docker.tar")
	if err = os.Rename(file.Name(), archive); err != nil {
		return "", err
	}
	var diagnostic localDiagnostic
	load := exec.CommandContext(t.ctx, s.cfg.DockerBinary, "image", "load", "--input", archive)
	load.Stderr = &diagnostic
	if err = load.Run(); err != nil {
		return "", localDockerError(err, diagnostic.data)
	}
	out, err := exec.CommandContext(t.ctx, s.cfg.DockerBinary, "image", "inspect", "--format", "{{.Id}}", tag).Output()
	id := strings.TrimSpace(string(out))
	if err != nil || !ociDigest.MatchString(id) {
		return "", ErrLocalImageImport
	}
	saved := filepath.Join(dir, "saved.tar")
	diagnostic.data = nil
	save := exec.CommandContext(t.ctx, s.cfg.DockerBinary, "image", "save", "--output", saved, tag)
	save.Stderr = &diagnostic
	if err = save.Run(); err != nil {
		return "", localDockerError(err, diagnostic.data)
	}
	manifestBytes, err := readArchiveEntry(saved, "manifest.json", 4<<20)
	if err != nil {
		return "", err
	}
	var entries []struct{ Config string }
	if json.Unmarshal(manifestBytes, &entries) != nil || len(entries) != 1 {
		return "", errors.New("local Docker image manifest invalid")
	}
	storedConfig, err := readArchiveEntry(saved, entries[0].Config, 4<<20)
	if err != nil || "sha256:"+SHA256(storedConfig) != p.ConfigDigest {
		return "", errors.New("local Docker config digest mismatch")
	}
	return id, nil
}
func readArchiveEntry(archive, name string, limit int64) ([]byte, error) {
	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	for {
		h, e := tr.Next()
		if e != nil {
			return nil, errors.New("local Docker archive entry unavailable")
		}
		if h.Name == name {
			if h.Typeflag != tar.TypeReg || h.Size > limit {
				return nil, errors.New("local Docker archive entry invalid")
			}
			return io.ReadAll(io.LimitReader(tr, limit))
		}
	}
}
