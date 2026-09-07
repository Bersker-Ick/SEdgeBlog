package uploadtask

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/archiveio"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type Options struct {
	WorkRoot string
	Bridge   Bridge
}

var digestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

func receive(input io.Reader, root string) (executor.InputManifest, string, error) {
	h := sha256.New()
	reader := bufio.NewReaderSize(io.TeeReader(input, h), 65537)
	line, e := reader.ReadSlice('\n')
	if e != nil || len(line) > 65536 {
		return executor.InputManifest{}, "", errors.New("upload input manifest invalid")
	}
	var manifest executor.InputManifest
	if e = json.Unmarshal(line, &manifest); e != nil || manifest.SchemaVersion != 2 || manifest.Kind != "upload" || len(manifest.Files) != 2 {
		return manifest, "", errors.New("upload input manifest invalid")
	}
	roles := map[string]int64{"upload.json": 2 << 20, "source.bin": 200 << 20, "artifact.zip": 600 << 20}
	seen := map[string]bool{}
	for _, f := range manifest.Files {
		limit, ok := roles[f.Name]
		if !ok || seen[f.Name] || f.Size < 0 || f.Size > limit || !digestPattern.MatchString(f.SHA256) {
			return manifest, "", errors.New("upload input file invalid")
		}
		seen[f.Name] = true
	}
	if !seen["upload.json"] || seen["source.bin"] == seen["artifact.zip"] {
		return manifest, "", errors.New("upload roles invalid")
	}
	for _, f := range manifest.Files {
		out, e := os.OpenFile(filepath.Join(root, f.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return manifest, "", e
		}
		hash := sha256.New()
		n, e := io.CopyN(io.MultiWriter(out, hash), reader, f.Size)
		out.Close()
		if e != nil || n != f.Size || hex.EncodeToString(hash.Sum(nil)) != f.SHA256 {
			return manifest, "", errors.New("upload input digest invalid")
		}
	}
	if _, e = reader.ReadByte(); e != io.EOF {
		return manifest, "", errors.New("upload input trailing bytes")
	}
	return manifest, hex.EncodeToString(h.Sum(nil)), nil
}
func Run(ctx context.Context, input io.Reader, output io.Writer, options Options) error {
	root, e := os.MkdirTemp(options.WorkRoot, "sedge-upload-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(root)
	manifest, inputDigest, e := receive(input, root)
	if e != nil {
		return e
	}
	raw, e := os.ReadFile(filepath.Join(root, "upload.json"))
	if e != nil {
		return e
	}
	var plan Plan
	if e = json.Unmarshal(raw, &plan); e != nil || plan.SchemaVersion != 1 {
		return errors.New("upload plan invalid")
	}
	secrets, e := options.Bridge.Credentials(ctx)
	if e != nil {
		return e
	}
	result, e := execute(ctx, plan, secrets, root, inputDigest, manifest, options.Bridge)
	if e != nil {
		result = Result{SchemaVersion: 1, ErrorCode: "UPLOAD_FAILED"}
		var mismatch *storage.ObjectMismatch
		if errors.As(e, &mismatch) {
			result.ErrorCode = "OBJECT_MISMATCH"
		}
		if ctx.Err() != nil {
			result.ErrorCode = "UPLOAD_CANCELLED"
		}
	}
	b, e := json.Marshal(result)
	if e != nil {
		return e
	}
	hash := sha256.Sum256(b)
	if e = json.NewEncoder(output).Encode(map[string]any{"schemaVersion": 2, "size": len(b), "sha256": hex.EncodeToString(hash[:])}); e != nil {
		return e
	}
	_, e = output.Write(b)
	return e
}
func execute(ctx context.Context, plan Plan, secrets Secrets, root, inputDigest string, manifest executor.InputManifest, bridge Bridge) (Result, error) {
	result := Result{SchemaVersion: 1}
	clientHTTP := bridge.HTTPClient()
	defer clientHTTP.CloseIdleConnections()
	if plan.Operation == "cloudflare-assets" || plan.Operation == "edgeone-assets" {
		if plan.Provider == nil || plan.Storage != nil || plan.Provider.Operation != plan.Operation {
			return result, errors.New("upload plan invalid")
		}
		found := false
		for _, f := range manifest.Files {
			if f.Name == "artifact.zip" {
				found = true
			}
		}
		if !found {
			return result, errors.New("upload artifact missing")
		}
		directory := filepath.Join(root, "artifact")
		if _, e := archiveio.ExtractZip(filepath.Join(root, "artifact.zip"), directory, archiveio.ArtifactLimits, true); e != nil {
			return result, e
		}
		files, e := build.Inventory(directory)
		if e != nil {
			return result, e
		}
		if len(files) != len(plan.Provider.Files) {
			return result, errors.New("upload artifact inventory mismatch")
		}
		known := map[string]build.File{}
		for _, f := range files {
			known[f.Path] = f
		}
		seen := map[string]bool{}
		for _, f := range plan.Provider.Files {
			if seen[f.Path] || known[f.Path] != f {
				return result, errors.New("upload artifact inventory mismatch")
			}
			seen[f.Path] = true
		}
		plan.Provider.Directory = directory
		client := providers.Client{HTTP: clientHTTP}
		receipt, e := client.DirectTransfer(ctx, *plan.Provider, secrets.Provider)
		result.Manifest = receipt.Manifest
		result.Verified = receipt.Verified
		return result, e
	}
	if plan.Operation != "storage-object" || plan.Storage == nil || plan.Provider != nil {
		return result, errors.New("upload operation invalid")
	}
	p := plan.Storage
	if p.Driver != "oss" && p.Driver != "cos" && p.Driver != "s3" {
		return result, errors.New("upload driver invalid")
	}
	if p.Identity != storage.Identity(p.Driver, p.Config) || p.Expected.Owner == "" || !digestPattern.MatchString(p.Expected.SHA256) || p.Expected.Size < 0 || p.Expected.Size > 200<<20 {
		return result, errors.New("upload storage identity invalid")
	}
	if !strings.HasPrefix(p.Config.Endpoint, "https://") {
		return result, errors.New("upload endpoint must be HTTPS")
	}
	if p.VerifyDelivery && !strings.HasPrefix(p.URL, "https://") {
		return result, errors.New("upload delivery must be HTTPS")
	}
	driver, e := storage.CloudDriver(p.Driver, p.Config, secrets.Storage, clientHTTP)
	if e != nil {
		return result, e
	}
	adapter := &storage.ManagedStorage{Identity: p.Identity, Prefix: p.Config.Prefix, PublicURL: p.Config.PublicBaseURL, Driver: driver, DeliveryClient: clientHTTP}
	present, e := adapter.Inspect(ctx, p.Key, p.Expected)
	if e != nil {
		return result, e
	}
	if !present {
		if p.ReconcileOnly {
			return result, &storage.ObjectMismatch{Message: "尚未找到完整的远端版本，可以重试补齐"}
		}
		var old json.RawMessage
		if p.Checkpoint != nil {
			old, _ = json.Marshal(p.Checkpoint)
		}
		e = adapter.Write(ctx, p.Key, filepath.Join(root, "source.bin"), p.Expected, old, func(cp storage.Checkpoint) error {
			checkpoint := BridgeCheckpoint{SchemaVersion: 1, InputDigest: inputDigest, Identity: cp.Identity, Digest: cp.SHA256, ObjectKey: cp.Key, UploadID: cp.UploadID, Parts: []BridgePart{}}
			for _, part := range cp.Parts {
				checkpoint.Parts = append(checkpoint.Parts, BridgePart{part.Number, part.ETag})
			}
			if e := bridge.Checkpoint(ctx, checkpoint); e != nil {
				return e
			}
			result.Checkpoint = &cp
			return nil
		})
		if e != nil {
			return result, e
		}
		present, e = adapter.Inspect(ctx, p.Key, p.Expected)
		if e != nil {
			return result, e
		}
		if !present {
			return result, errors.New("uploaded object verification pending")
		}
	}
	if p.VerifyDelivery {
		if e = adapter.VerifyDelivery(ctx, p.URL, p.Expected, p.Download); e != nil {
			return result, e
		}
	}
	result.Verified = true
	return result, nil
}
