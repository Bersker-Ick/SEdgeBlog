package aiclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
)

// Upload reads local bytes; only the basename and file metadata enter the API.
// Reuse operationID and sessionID after interruption to resume the same upload.
func (c *Client) Upload(ctx context.Context, path, operationID, policyID, sessionID, mimeType string) (json.RawMessage, error) {
	if operationID == "" {
		return nil, errors.New("--operation-id is required and must be retained for retries")
	}
	if _, err := c.Context(ctx); err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open upload file")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return nil, errors.New("upload requires a nonempty regular file")
	}
	digest := sha256.New()
	if _, err = io.Copy(digest, f); err != nil {
		return nil, errors.New("cannot hash upload file")
	}
	fileHash := hex.EncodeToString(digest.Sum(nil))
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if mimeType == "" {
		mimeType = mime.TypeByExtension(filepath.Ext(path))
		if mimeType == "" {
			sample := make([]byte, 512)
			n, _ := f.Read(sample)
			mimeType = http.DetectContentType(sample[:n])
			_, _ = f.Seek(0, io.SeekStart)
		}
	}
	metadata := map[string]any{"operationId": operationID, "name": filepath.Base(path), "mime": mimeType, "size": info.Size(), "sha256": fileHash}
	if policyID != "" {
		metadata["storagePolicyId"] = policyID
	}
	var raw json.RawMessage
	if sessionID == "" {
		data, _ := json.Marshal(metadata)
		raw, err = c.request(ctx, "POST", "/uploads", bytes.NewReader(data))
	} else {
		if sessionID == "." || sessionID == ".." || url.PathEscape(sessionID) != sessionID {
			return nil, errors.New("invalid upload session ID")
		}
		raw, err = c.request(ctx, "GET", "/uploads/"+sessionID, nil)
	}
	if err != nil {
		return nil, err
	}
	var receipt struct {
		ID        string `json:"id"`
		State     string `json:"state"`
		SHA256    string `json:"sha256"`
		Size      int64  `json:"size"`
		PartBytes int    `json:"partBytes"`
		Received  []struct {
			Part   int    `json:"part"`
			SHA256 string `json:"sha256"`
		} `json:"receivedParts"`
	}
	if json.Unmarshal(raw, &receipt) != nil || receipt.ID == "" || url.PathEscape(receipt.ID) != receipt.ID || receipt.SHA256 != fileHash || receipt.Size != info.Size() || receipt.PartBytes != 5<<20 {
		return nil, errors.New("upload receipt does not match the selected file")
	}
	if receipt.State != "receiving" {
		// The server owns processing state; never create another session for it.
		return raw, nil
	}
	existing := map[int]string{}
	for _, p := range receipt.Received {
		existing[p.Part] = p.SHA256
	}
	buffer := make([]byte, receipt.PartBytes)
	for part := 0; ; part++ {
		n, e := io.ReadFull(f, buffer)
		if e == io.EOF {
			break
		}
		if e != nil && e != io.ErrUnexpectedEOF {
			return nil, errors.New("cannot read upload part")
		}
		hash := sha256.Sum256(buffer[:n])
		partHash := hex.EncodeToString(hash[:])
		if old, ok := existing[part]; ok {
			if old != partHash {
				return nil, errors.New("stored upload part differs from local file")
			}
			continue
		}
		if _, err = c.Context(ctx); err != nil {
			return nil, err
		}
		_, err = c.requestContent(ctx, "PUT", fmt.Sprintf("/uploads/%s/parts/%d", receipt.ID, part), bytes.NewReader(buffer[:n]), "application/octet-stream", map[string]string{"X-Part-SHA256": partHash})
		if err != nil {
			return nil, fmt.Errorf("upload interrupted; resume session %s with the original operation ID: %w", receipt.ID, err)
		}
		if e == io.ErrUnexpectedEOF {
			break
		}
	}
	if _, err = c.Context(ctx); err != nil {
		return nil, err
	}
	return c.request(ctx, "POST", "/uploads/"+receipt.ID+"/complete", bytes.NewReader([]byte("{}")))
}
