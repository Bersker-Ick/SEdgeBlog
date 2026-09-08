package updatefeed

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"strings"
)

func SHA256(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func verifyObject(b []byte, a Artifact) error {
	if int64(len(b)) != a.Length || SHA256(b) != a.SHA256 {
		return errors.New("update object integrity failed")
	}
	return nil
}

// VerifyDetached implements the public-key detached signature format emitted by
// cosign sign-blob --tlog-upload=false. No trust is fetched from signature input.
func VerifyDetached(payload, encoded []byte, keyPEM string) error {
	block, rest := pem.Decode([]byte(keyPEM))
	if block == nil || len(strings.TrimSpace(string(rest))) != 0 {
		return errors.New("invalid signing key")
	}
	k, e := x509.ParsePKIXPublicKey(block.Bytes)
	if e != nil {
		return errors.New("invalid signing key")
	}
	sig, e := base64.StdEncoding.DecodeString(strings.TrimSpace(string(encoded)))
	if e != nil {
		return errors.New("invalid detached signature")
	}
	h := sha256.Sum256(payload)
	valid := false
	switch key := k.(type) {
	case *ecdsa.PublicKey:
		valid = ecdsa.VerifyASN1(key, h[:], sig)
	case *rsa.PublicKey:
		valid = rsa.VerifyPKCS1v15(key, crypto.SHA256, h[:], sig) == nil
	case ed25519.PublicKey:
		valid = ed25519.Verify(key, payload, sig)
	}
	if !valid {
		return errors.New("update signature failed")
	}
	return nil
}
func (s *Service) verifySignature(kind, keyID string, b, sig []byte) error {
	k, ok := s.keys.Keys[keyID]
	if !ok {
		return errors.New("unknown artifact signing key")
	}
	allowed := false
	for _, scope := range k.Kinds {
		if scope == kind {
			allowed = true
		}
	}
	if !allowed {
		return errors.New("artifact signing scope denied")
	}
	return VerifyDetached(b, sig, k.PEM)
}
func VerifyImageIdentity(payload []byte, repository, digest string) error {
	var v struct {
		Critical struct {
			Identity struct {
				Repository string `json:"docker-reference"`
			} `json:"identity"`
			Image struct {
				Digest string `json:"docker-manifest-digest"`
			} `json:"image"`
			Type string `json:"type"`
		} `json:"critical"`
	}
	if json.Unmarshal(payload, &v) != nil || v.Critical.Type != "cosign container image signature" || v.Critical.Identity.Repository != repository || v.Critical.Image.Digest != digest {
		return errors.New("image signature identity mismatch")
	}
	return nil
}
