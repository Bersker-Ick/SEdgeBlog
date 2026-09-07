package uploads

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/uploadtask"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (s *Service) ProviderTransfer(key string, guard func(context.Context) error) providers.Transfer {
	return func(ctx context.Context, p providers.TransferPlan, secret providers.TransferSecrets) (providers.TransferReceipt, error) {
		if e := guard(ctx); e != nil {
			return providers.TransferReceipt{}, e
		}
		if e := os.MkdirAll(s.Root, 0700); e != nil {
			return providers.TransferReceipt{}, e
		}
		archive, e := os.CreateTemp(s.Root, "provider-*.zip")
		if e != nil {
			return providers.TransferReceipt{}, e
		}
		path := archive.Name()
		defer os.Remove(path)
		writer := zip.NewWriter(archive)
		success := false
		defer func() {
			if !success {
				writer.Close()
				archive.Close()
			}
		}()
		var total int64
		for _, f := range p.Files {
			if e = guard(ctx); e != nil {
				return providers.TransferReceipt{}, e
			}
			if f.Path == "" || strings.Contains(f.Path, "\\") || !filepath.IsLocal(f.Path) {
				return providers.TransferReceipt{}, errors.New("upload artifact path invalid")
			}
			source, e := os.OpenRoot(p.Directory)
			if e != nil {
				return providers.TransferReceipt{}, e
			}
			file, e := source.Open(f.Path)
			source.Close()
			if e != nil {
				return providers.TransferReceipt{}, e
			}
			info, e := file.Stat()
			if e != nil || !info.Mode().IsRegular() || info.Size() != f.Bytes {
				file.Close()
				return providers.TransferReceipt{}, errors.New("upload artifact changed")
			}
			total += f.Bytes
			if total > 500<<20 {
				file.Close()
				return providers.TransferReceipt{}, errors.New("upload artifact exceeds transfer limit")
			}
			header := &zip.FileHeader{Name: f.Path, Method: zip.Store}
			header.SetMode(0600)
			destination, e := writer.CreateHeader(header)
			if e != nil {
				file.Close()
				return providers.TransferReceipt{}, e
			}
			hash := sha256.New()
			n, e := io.Copy(io.MultiWriter(destination, hash), io.LimitReader(file, f.Bytes+1))
			file.Close()
			if e != nil || n != f.Bytes || hex.EncodeToString(hash.Sum(nil)) != f.SHA256 {
				return providers.TransferReceipt{}, errors.New("upload artifact checksum mismatch")
			}
		}
		if e = writer.Close(); e != nil {
			return providers.TransferReceipt{}, e
		}
		if e = archive.Sync(); e != nil {
			return providers.TransferReceipt{}, e
		}
		if e = archive.Close(); e != nil {
			return providers.TransferReceipt{}, e
		}
		success = true
		result, e := s.Execute(ctx, Request{Key: "provider:" + key + ":" + p.Operation, Plan: uploadtask.Plan{SchemaVersion: 1, Operation: p.Operation, Provider: &p}, Source: path, Secrets: uploadtask.Secrets{Provider: secret}, Expires: time.Now().Add(10 * time.Minute), Guard: guard})
		return providers.TransferReceipt{Manifest: result.Manifest, Verified: result.Verified}, e
	}
}
