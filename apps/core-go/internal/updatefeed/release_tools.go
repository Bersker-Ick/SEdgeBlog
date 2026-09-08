package updatefeed

import (
	"crypto"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/sigstore/sigstore/pkg/signature"
	"github.com/theupdateframework/go-tuf/v2/metadata"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// CatalogBuild is an operator-supplied, local-only release preparation job.
// Keys reference private files; no private material is serialized to output.
type CatalogBuild struct {
	ImageDirectories map[string]string `json:"imageDirectories"`
	ImageDirectory   string            `json:"imageDirectory"`
	RootFile         string            `json:"rootFile"`
	PreviousMetadata string            `json:"previousMetadata"`
	PolicyFile       string            `json:"policyFile"`
	DescriptorFiles  []string          `json:"descriptorFiles"`
	ObjectDirectory  string            `json:"objectDirectory"`
	OutputDirectory  string            `json:"outputDirectory"`
	SnapshotID       string            `json:"snapshotId"`
	Version          int64             `json:"version"`
	KeyFiles         map[string]string `json:"keyFiles"`
}

func privateSigner(file string) (signature.Signer, crypto.PublicKey, error) {
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, nil, errors.New("release signing key must be a private regular file")
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, nil, err
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, nil, errors.New("release signing key PEM invalid")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, nil, errors.New("release signing key must use unencrypted PKCS8 PEM")
	}
	signer, err := signature.LoadSigner(key, crypto.SHA256)
	if err != nil {
		return nil, nil, errors.New("release signing algorithm unavailable")
	}
	pub, err := signer.PublicKey()
	return signer, pub, err
}
func copyRegular(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("release input must be a regular file")
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	return atomicWrite(dst, b)
}
func BuildCatalog(in CatalogBuild) error {
	if !snapshotID.MatchString(in.SnapshotID) || in.Version < 1 || len(in.DescriptorFiles) > 200 {
		return errors.New("invalid catalog build identity")
	}
	rootBytes, err := os.ReadFile(in.RootFile)
	if err != nil {
		return err
	}
	root, err := metadata.Root().FromBytes(rootBytes)
	if err != nil || !root.Signed.ConsistentSnapshot || root.Signed.Roles["root"].Threshold < 2 {
		return errors.New("release root must use consistent snapshots and offline threshold >= 2")
	}
	if err = root.VerifyDelegate("root", root); err != nil {
		return errors.New("release root threshold verification failed")
	}
	if !root.Signed.Expires.After(time.Now()) {
		return errors.New("release root expired")
	}
	if in.PreviousMetadata != "" {
		b, err := os.ReadFile(filepath.Join(in.PreviousMetadata, "timestamp.json"))
		if err != nil {
			return err
		}
		previous, err := metadata.Timestamp().FromBytes(b)
		if err != nil || in.Version <= previous.Signed.Version {
			return errors.New("catalog version must advance previous metadata")
		}
	}
	signers := map[string]signature.Signer{}
	keys := map[string]*metadata.Key{}
	for _, role := range []string{"targets", "system", "theme", "updater", "snapshot", "timestamp"} {
		signer, pub, err := privateSigner(in.KeyFiles[role])
		if err != nil {
			return err
		}
		key, err := metadata.KeyFromPublicKey(pub)
		if err != nil {
			return err
		}
		signers[role] = signer
		keys[role] = key
	}
	policyBytes, err := os.ReadFile(in.PolicyFile)
	if err != nil {
		return err
	}
	var policy KeyPolicy
	if json.Unmarshal(policyBytes, &policy) != nil || !validID(policy.PublisherID) || len(policy.Keys) == 0 {
		return errors.New("invalid artifact signing policy")
	}
	top := metadata.Targets(time.Now().UTC().Add(90 * 24 * time.Hour))
	top.Signed.Version = in.Version
	top.Signed.Delegations = &metadata.Delegations{Keys: map[string]*metadata.Key{}, Roles: []metadata.DelegatedRole{}}
	roles := map[string]*metadata.Metadata[metadata.TargetsType]{"targets": top}
	targetBytes := map[string][]byte{"trust/artifact-keys.json": policyBytes}
	for _, kind := range []string{"system", "theme", "updater"} {
		keyID, _ := keys[kind].ID()
		top.Signed.Delegations.Keys[keyID] = keys[kind]
		top.Signed.Delegations.Roles = append(top.Signed.Delegations.Roles, metadata.DelegatedRole{Name: kind, KeyIDs: []string{keyID}, Threshold: 1, Terminating: true, Paths: []string{kind + "/*"}})
		roles[kind] = metadata.Targets(time.Now().UTC().Add(90 * 24 * time.Hour))
		roles[kind].Signed.Version = in.Version
	}
	catalogs := map[string][]string{"system": {}, "theme": {}, "updater": {}}
	objects := map[string]bool{}
	allImages := []Image{}
	for _, filename := range in.DescriptorFiles {
		raw, err := os.ReadFile(filename)
		if err != nil {
			return err
		}
		var decoded any
		if json.Unmarshal(raw, &decoded) != nil {
			return errors.New("invalid descriptor JSON")
		}
		if _, err = contracts.ParseObject("UpdateReleaseDescriptorSchema", decoded); err != nil {
			return errors.New("descriptor schema rejected")
		}
		var d Descriptor
		json.Unmarshal(raw, &d)
		manifest, err := readVerifiedLocalObject(in.ObjectDirectory, d.Manifest.Object)
		if err != nil {
			return err
		}
		sig, err := readVerifiedLocalObject(in.ObjectDirectory, d.Manifest.Signature)
		if err != nil {
			return err
		}
		var value any
		json.Unmarshal(manifest, &value)
		if _, err = contracts.ParseObject("UpdateReleaseManifestSchema", value); err != nil {
			return errors.New("release manifest schema rejected")
		}
		var r Release
		json.Unmarshal(manifest, &r)
		if r.ID != d.ReleaseID || r.Version != d.Version || r.Kind != d.Kind || r.RepositoryID != d.RepositoryID || r.PublisherID != policy.PublisherID {
			return errors.New("manifest and descriptor identity mismatch")
		}
		verified := false
		s := Service{keys: policy}
		for keyID := range policy.Keys {
			if s.verifySignature(d.Kind, keyID, manifest, sig) == nil {
				verified = true
			}
		}
		if !verified {
			return errors.New("manifest signature rejected")
		}
		if err = validateRelease(r); err != nil {
			return err
		}
		objects[d.Manifest.SHA256] = true
		objects[d.Manifest.Signature.SHA256] = true
		allImages = append(allImages, r.Images...)
		artifacts := append([]Artifact{}, r.Artifacts...)
		for _, image := range r.Images {
			artifacts = append(artifacts, image.Signature)
		}
		for _, a := range artifacts {
			b, e := readVerifiedLocalObject(in.ObjectDirectory, Object{a.AssetID, a.Length, a.SHA256})
			if e != nil {
				return e
			}
			signatureBytes, e := readVerifiedLocalObject(in.ObjectDirectory, Object{a.SignatureAssetID, a.SignatureLength, a.SignatureSHA256})
			if e != nil {
				return e
			}
			if e = s.verifySignature(r.Kind, a.KeyID, b, signatureBytes); e != nil {
				return e
			}
			objects[a.SHA256] = true
			objects[a.SignatureSHA256] = true
		}
		name := d.Kind + "/" + d.ReleaseID + ".json"
		if _, ok := targetBytes[name]; ok {
			return errors.New("duplicate release ID")
		}
		targetBytes[name] = raw
		catalogs[d.Kind] = append(catalogs[d.Kind], name)
	}
	for kind, names := range catalogs {
		b, _ := json.Marshal(names)
		targetBytes[kind+"/catalog.json"] = b
	}
	for name, b := range targetBytes {
		role := "targets"
		if !strings.HasPrefix(name, "trust/") {
			role = strings.SplitN(name, "/", 2)[0]
		}
		tf, err := metadata.TargetFile().FromBytes(name, b, "sha256")
		if err != nil {
			return err
		}
		roles[role].Signed.Targets[name] = tf
	}
	snapshot := metadata.Snapshot(time.Now().UTC().Add(7 * 24 * time.Hour))
	snapshot.Signed.Version = in.Version
	metadataBytes := map[string][]byte{}
	for name, role := range roles {
		if _, err = role.Sign(signers[name]); err != nil {
			return err
		}
		if name == "targets" {
			err = root.VerifyDelegate(name, role)
		} else {
			err = top.VerifyDelegate(name, role)
		}
		if err != nil {
			return errors.New("release role signing key does not match trust policy")
		}
		b, _ := role.ToBytes(false)
		mf := metadata.MetaFile(in.Version)
		mf.Length = int64(len(b))
		mf.Hashes = metadata.Hashes{"sha256": mustHex(SHA256(b))}
		snapshot.Signed.Meta[name+".json"] = mf
		metadataBytes[fmt.Sprintf("%d.%s.json", in.Version, name)] = b
	}
	snapshot.Sign(signers["snapshot"])
	if err = root.VerifyDelegate("snapshot", snapshot); err != nil {
		return errors.New("snapshot key is not root-authorized")
	}
	sb, _ := snapshot.ToBytes(false)
	metadataBytes[fmt.Sprintf("%d.snapshot.json", in.Version)] = sb
	timestamp := metadata.Timestamp(time.Now().UTC().Add(48 * time.Hour))
	timestamp.Signed.Version = in.Version
	timestamp.Signed.Meta["snapshot.json"] = &metadata.MetaFiles{Version: in.Version, Length: int64(len(sb)), Hashes: metadata.Hashes{"sha256": mustHex(SHA256(sb))}}
	timestamp.Sign(signers["timestamp"])
	if err = root.VerifyDelegate("timestamp", timestamp); err != nil {
		return errors.New("timestamp key is not root-authorized")
	}
	ts, _ := timestamp.ToBytes(false)
	metadataBytes["timestamp.json"] = ts
	metadataBytes[fmt.Sprintf("%d.root.json", root.Signed.Version)] = rootBytes
	base := filepath.Join(in.OutputDirectory, "snapshots", in.SnapshotID)
	if _, err = os.Stat(base); err == nil {
		return errors.New("snapshot directory already exists")
	}
	if err = os.MkdirAll(filepath.Join(base, "metadata"), 0700); err != nil {
		return err
	}
	for name, b := range metadataBytes {
		if err = atomicWrite(filepath.Join(base, "metadata", name), b); err != nil {
			return err
		}
	}
	if in.PreviousMetadata != "" {
		entries, err := os.ReadDir(in.PreviousMetadata)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
				return errors.New("unsafe previous metadata entry")
			}
			if !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			dst := filepath.Join(base, "metadata", entry.Name())
			if _, err = os.Stat(dst); os.IsNotExist(err) {
				if err = copyRegular(filepath.Join(in.PreviousMetadata, entry.Name()), dst); err != nil {
					return err
				}
			}
		}
	}
	for name, b := range targetBytes {
		dst := filepath.Join(base, "targets", filepath.Dir(name), SHA256(b)+"."+filepath.Base(name))
		if err = os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			return err
		}
		if err = atomicWrite(dst, b); err != nil {
			return err
		}
	}
	for digest := range objects {
		if err = copyRegular(filepath.Join(in.ObjectDirectory, digest), filepath.Join(in.OutputDirectory, "objects", "sha256", digest)); err != nil {
			return err
		}
	}
	for _, image := range allImages {
		layout := in.ImageDirectories[image.IndexDigest]
		if layout == "" && verifyStaticOCI(in.OutputDirectory, image) == nil {
			continue
		}
		if layout == "" {
			layout = filepath.Join(in.ImageDirectory, image.Role)
		}
		if err = CopyOCIToStaticMirror(image, layout, in.OutputDirectory); err != nil {
			return err
		}
	}
	if err = writeInventory(in.OutputDirectory); err != nil {
		return err
	}
	index, _ := json.Marshal(map[string]any{"schemaVersion": 1, "snapshotId": in.SnapshotID})
	return atomicWrite(filepath.Join(in.OutputDirectory, "index.json"), index)
}
func readVerifiedLocalObject(dir string, o Object) ([]byte, error) {
	if !hashID.MatchString(o.SHA256) || o.Length < 1 {
		return nil, errors.New("invalid local object identity")
	}
	p := filepath.Join(dir, o.SHA256)
	info, err := os.Lstat(p)
	if err != nil || !info.Mode().IsRegular() || info.Size() != o.Length {
		return nil, errors.New("release object missing or wrong length")
	}
	b, err := os.ReadFile(p)
	if err != nil || SHA256(b) != o.SHA256 {
		return nil, errors.New("release object digest mismatch")
	}
	return b, nil
}

func mustHex(s string) []byte { b, _ := hex.DecodeString(s); return b }

func SignArtifact(payloadFile, keyFile, signatureFile string) error {
	info, err := os.Lstat(payloadFile)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("signature payload must be a regular file")
	}
	file, err := os.Open(payloadFile)
	if err != nil {
		return err
	}
	defer file.Close()
	signer, _, err := privateSigner(keyFile)
	if err != nil {
		return err
	}
	sig, err := signer.SignMessage(file)
	if err != nil {
		return errors.New("release artifact signing failed")
	}
	return atomicWrite(signatureFile, []byte(base64.StdEncoding.EncodeToString(sig)))
}
