package imageprocess

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets/protocol"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
)

type inputFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}
type inputManifest struct {
	SchemaVersion int         `json:"schemaVersion"`
	Kind          string      `json:"kind"`
	Files         []inputFile `json:"files"`
}
type outputHeader struct {
	SchemaVersion int    `json:"schemaVersion"`
	Size          int64  `json:"size"`
	SHA256        string `json:"sha256"`
}
type RunOptions struct{ WorkRoot, FFprobe, Clamscan, ScanDatabase string }

func Run(ctx context.Context, input io.Reader, output io.Writer, options RunOptions) error {
	if options.WorkRoot == "" {
		options.WorkRoot = "/work"
	}
	root, e := os.MkdirTemp(options.WorkRoot, "sedge-media-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(root)
	manifest, e := readInput(input, root)
	if e != nil {
		return e
	}
	source := filepath.Join(root, "source.bin")
	var payload string
	switch manifest.Kind {
	case "image":
		b, e := os.ReadFile(filepath.Join(root, "image.json"))
		if e != nil {
			return e
		}
		var request struct {
			SchemaVersion int             `json:"schemaVersion"`
			Recipe        json.RawMessage `json:"recipe"`
		}
		if strictJSON(b, &request) != nil || request.SchemaVersion != 1 {
			return errors.New("image input invalid")
		}
		raw, e := contracts.DecodeJSON(request.Recipe)
		if e != nil {
			return e
		}
		recipe, _, e := protocol.ParseRecipe(raw)
		if e != nil {
			return e
		}
		files := filepath.Join(root, "files")
		result, e := Image(source, files, recipe)
		if e != nil {
			return e
		}
		payload = filepath.Join(root, "output.zip")
		if e = imageZIP(payload, files, result); e != nil {
			return e
		}
	case "inspect":
		b, e := os.ReadFile(filepath.Join(root, "inspect.json"))
		if e != nil {
			return e
		}
		var request protocol.InspectRequest
		if strictJSON(b, &request) != nil || request.SchemaVersion != 1 || request.ScanPolicyRevision < 0 || protocol.KindLimit(request.Kind) == 0 {
			return errors.New("inspection input invalid")
		}
		result, e := Inspect(ctx, source, request.Kind, options.FFprobe)
		if e != nil {
			return e
		}
		payload = filepath.Join(root, "result.json")
		if e = writeJSONFile(payload, result); e != nil {
			return e
		}
	case "scan":
		b, e := os.ReadFile(filepath.Join(root, "scan.json"))
		if e != nil {
			return e
		}
		var request protocol.ScanRequest
		if strictJSON(b, &request) != nil || request.SchemaVersion != 1 || request.ScanPolicyRevision < 0 {
			return errors.New("scan input invalid")
		}
		result := Scan(ctx, source, options.Clamscan, options.ScanDatabase)
		payload = filepath.Join(root, "result.json")
		if e = writeJSONFile(payload, result); e != nil {
			return e
		}
	default:
		return errors.New("unsupported media executor")
	}
	return emitOutput(output, payload)
}
func strictJSON(b []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if e := d.Decode(out); e != nil {
		return e
	}
	var more any
	if d.Decode(&more) != io.EOF {
		return errors.New("trailing JSON")
	}
	return nil
}
func readInput(in io.Reader, root string) (inputManifest, error) {
	r := bufio.NewReaderSize(in, 65537)
	line, e := r.ReadSlice('\n')
	if e != nil || len(line) > 65536 {
		return inputManifest{}, errors.New("executor input header invalid")
	}
	var m inputManifest
	if strictJSON(line, &m) != nil || m.SchemaVersion != 2 || len(m.Files) != 2 {
		return m, errors.New("executor input manifest invalid")
	}
	name := ""
	limit := int64(0)
	switch m.Kind {
	case "image":
		name = "image.json"
		limit = protocol.ImageLimit
	case "inspect":
		name = "inspect.json"
		limit = protocol.VideoLimit
	case "scan":
		name = "scan.json"
		limit = protocol.VideoLimit
	default:
		return m, errors.New("executor input kind invalid")
	}
	roles := map[string]int64{name: 65536, "source.bin": limit}
	seen := map[string]bool{}
	digest := regexp.MustCompile(`^[a-f0-9]{64}$`)
	for _, file := range m.Files {
		max, ok := roles[file.Name]
		if !ok || seen[file.Name] || file.Size <= 0 || file.Size > max || !digest.MatchString(file.SHA256) {
			return m, errors.New("executor input roles invalid")
		}
		seen[file.Name] = true
		f, e := os.OpenFile(filepath.Join(root, file.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return m, e
		}
		hash := sha256.New()
		n, e := io.CopyN(io.MultiWriter(f, hash), r, file.Size)
		if e == nil {
			e = f.Sync()
		}
		ce := f.Close()
		if e != nil {
			return m, e
		}
		if ce != nil {
			return m, ce
		}
		if n != file.Size || hex.EncodeToString(hash.Sum(nil)) != file.SHA256 {
			return m, errors.New("executor input digest invalid")
		}
	}
	if _, e = r.ReadByte(); e != io.EOF {
		return m, errors.New("executor input trailing bytes")
	}
	return m, nil
}
func writeJSONFile(path string, v any) error {
	f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	e = json.NewEncoder(f).Encode(v)
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	return ce
}
func imageZIP(path, files string, result protocol.ImageResult) error {
	out, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	success := false
	defer func() {
		out.Close()
		if !success {
			os.Remove(path)
		}
	}()
	z := zip.NewWriter(out)
	entry := func(name string) (io.Writer, error) {
		h := &zip.FileHeader{Name: name, Method: zip.Store}
		h.SetMode(0600)
		h.SetModTime(time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC))
		return z.CreateHeader(h)
	}
	w, e := entry("result.json")
	if e != nil {
		return e
	}
	if e = json.NewEncoder(w).Encode(result); e != nil {
		return e
	}
	for _, file := range result.Files {
		w, e = entry("files/" + file.Name)
		if e != nil {
			return e
		}
		f, e := os.Open(filepath.Join(files, file.Name))
		if e != nil {
			return e
		}
		n, e := io.Copy(w, f)
		f.Close()
		if e != nil {
			return e
		}
		if n != file.Size {
			return errors.New("image output changed")
		}
	}
	if e = z.Close(); e != nil {
		return e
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
func emitOutput(out io.Writer, path string) error {
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	h := sha256.New()
	n, e := io.Copy(h, io.LimitReader(f, protocol.OutputLimit+(1<<20)+1))
	if e != nil {
		return e
	}
	if n > protocol.OutputLimit+(1<<20) {
		return errors.New("executor output size invalid")
	}
	if _, e = f.Seek(0, 0); e != nil {
		return e
	}
	header := outputHeader{2, n, hex.EncodeToString(h.Sum(nil))}
	if e = json.NewEncoder(out).Encode(header); e != nil {
		return e
	}
	_, e = io.Copy(out, f)
	return e
}
