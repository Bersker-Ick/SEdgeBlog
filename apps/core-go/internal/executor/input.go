package executor

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
)

type InputFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}
type InputManifest struct {
	SchemaVersion int         `json:"schemaVersion"`
	Kind          string      `json:"kind"`
	Files         []InputFile `json:"files"`
}

// CreateInput never puts binary files into JSON. Open handles are retained for
// the digest and copy; the controller and executor recheck every digest.
func CreateInput(destination, kind string, paths map[string]string) error {
	limits := map[string]int64{}
	names := []string{}
	switch kind {
	case "render":
		limits["render.json"] = 8 << 20
		names = []string{"render.json"}
	case "build":
		limits["bundle.json"] = 16 << 20
		limits["theme.zip"] = 24 << 20
		names = []string{"bundle.json", "theme.zip"}
	case "theme-inspect":
		limits["theme.zip"] = 24 << 20
		names = []string{"theme.zip"}
	case "image":
		limits["image.json"] = 64 << 10
		limits["source.bin"] = 15 << 20
		names = []string{"image.json", "source.bin"}
	case "inspect":
		limits["inspect.json"] = 64 << 10
		limits["source.bin"] = 200 << 20
		names = []string{"inspect.json", "source.bin"}
	case "scan":
		limits["scan.json"] = 64 << 10
		limits["source.bin"] = 200 << 20
		names = []string{"scan.json", "source.bin"}
	case "upload":
		limits["upload.json"] = 2 << 20
		limits["artifact.zip"] = 600 << 20
		limits["source.bin"] = 200 << 20
		if _, exists := paths["artifact.zip"]; exists {
			names = []string{"upload.json", "artifact.zip"}
		} else {
			names = []string{"upload.json", "source.bin"}
		}
	default:
		return errors.New("unsupported executor input kind")
	}
	if len(paths) != len(names) {
		return errors.New("executor input roles mismatch")
	}
	manifest := InputManifest{SchemaVersion: 2, Kind: kind, Files: make([]InputFile, 0, len(names))}
	var files []*os.File
	defer func() {
		for _, f := range files {
			f.Close()
		}
	}()
	for _, name := range names {
		p, ok := paths[name]
		if !ok {
			return errors.New("executor input role missing")
		}
		f, e := os.Open(p)
		if e != nil {
			return e
		}
		files = append(files, f)
		stat, e := f.Stat()
		if e != nil || !stat.Mode().IsRegular() || stat.Size() > limits[name] {
			return errors.New("executor input exceeds role limit")
		}
		hash := sha256.New()
		n, e := io.Copy(hash, io.LimitReader(f, limits[name]+1))
		if e != nil {
			return e
		}
		if n != stat.Size() {
			return errors.New("executor input changed")
		}
		manifest.Files = append(manifest.Files, InputFile{name, n, hex.EncodeToString(hash.Sum(nil))})
		if _, e = f.Seek(0, 0); e != nil {
			return e
		}
	}
	out, e := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	success := false
	defer func() {
		out.Close()
		if !success {
			os.Remove(destination)
		}
	}()
	if e = json.NewEncoder(out).Encode(manifest); e != nil {
		return e
	}
	for i, f := range files {
		hash := sha256.New()
		n, e := io.Copy(io.MultiWriter(out, hash), io.LimitReader(f, manifest.Files[i].Size+1))
		if e != nil {
			return e
		}
		if n != manifest.Files[i].Size || hex.EncodeToString(hash.Sum(nil)) != manifest.Files[i].SHA256 {
			return errors.New("executor input changed")
		}
	}
	if e = out.Sync(); e != nil {
		return e
	}
	if e = out.Close(); e != nil {
		return e
	}
	success = true
	return nil
}
