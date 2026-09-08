package updatefeed

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/theupdateframework/go-tuf/v2/metadata"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// TestFixtureBuild never obtains production credentials or creates remote objects.
// Runtime/schema compatibility comes from the caller's measured manifest input.
type FixtureRelease struct {
	ArtifactFile    string `json:"artifactFile,omitempty"`
	ManifestFile    string `json:"manifestFile"`
	ImagesDirectory string `json:"imagesDirectory"`
}
type TestFixtureBuild struct {
	PreviousFixtureDirectory string           `json:"previousFixtureDirectory,omitempty"`
	OmitReleaseIDs           []string         `json:"omitReleaseIds,omitempty"`
	Manifests                []FixtureRelease `json:"manifests"`
	ManifestFile             string           `json:"manifestFile"`
	ImagesDirectory          string           `json:"imagesDirectory"`
	OutputDirectory          string           `json:"outputDirectory"`
}

func BuildTestFixture(in TestFixtureBuild) error {
	var err error
	entries := in.Manifests
	if len(entries) == 0 {
		entries = []FixtureRelease{{ManifestFile: in.ManifestFile, ImagesDirectory: in.ImagesDirectory}}
	}
	if len(entries) > 20 {
		return errors.New("too many test releases")
	}
	if _, err = os.Stat(in.OutputDirectory); err == nil {
		return errors.New("fixture output already exists")
	}
	if err = os.MkdirAll(in.OutputDirectory, 0700); err != nil {
		return err
	}
	keysDir := filepath.Join(in.OutputDirectory, "private-test-keys")
	os.MkdirAll(keysDir, 0700)
	root := metadata.Root(time.Now().UTC().Add(7 * 24 * time.Hour))
	root.Signed.ConsistentSnapshot = true
	keyFiles := map[string]string{}
	var artifactKey *ecdsa.PrivateKey
	for _, role := range []string{"root-1", "root-2", "root-3", "targets", "snapshot", "timestamp", "system", "theme", "updater", "artifact"} {
		key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		der, _ := x509.MarshalPKCS8PrivateKey(key)
		file := filepath.Join(keysDir, role+".pem")
		os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0600)
		keyFiles[role] = file
		pub, _ := metadata.KeyFromPublicKey(&key.PublicKey)
		switch role {
		case "root-1", "root-2", "root-3":
			root.Signed.AddKey(pub, "root")
		case "targets", "snapshot", "timestamp":
			root.Signed.AddKey(pub, role)
		case "artifact":
			artifactKey = key
		}
	}
	root.Signed.Roles["root"].Threshold = 2
	for _, role := range []string{"root-1", "root-2"} {
		signer, _, e := privateSigner(keyFiles[role])
		if e != nil {
			return e
		}
		if _, e = root.Sign(signer); e != nil {
			return e
		}
	}
	rootBytes, _ := root.ToBytes(false)
	rootFile := filepath.Join(in.OutputDirectory, "test-trusted-root.json")
	os.WriteFile(rootFile, rootBytes, 0600)
	pubDER, _ := x509.MarshalPKIXPublicKey(&artifactKey.PublicKey)
	policy := KeyPolicy{PublisherID: "sedge-local-test", Keys: map[string]SigningKey{"test-artifact": {PEM: string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER})), Kinds: []string{"system", "theme", "updater"}}}}
	policyBytes, _ := json.Marshal(policy)
	policyFile := filepath.Join(in.OutputDirectory, "test-artifact-keys.json")
	os.WriteFile(policyFile, policyBytes, 0600)
	objects := filepath.Join(in.OutputDirectory, "object-inputs")
	os.MkdirAll(objects, 0700)
	putSigned := func(payload []byte) (Artifact, error) {
		p := filepath.Join(objects, SHA256(payload))
		if err := atomicWrite(p, payload); err != nil {
			return Artifact{}, err
		}
		sigPath := p + ".sig"
		if err := SignArtifact(p, keyFiles["artifact"], sigPath); err != nil {
			return Artifact{}, err
		}
		sig, err := os.ReadFile(sigPath)
		if err != nil {
			return Artifact{}, err
		}
		sigDigest := SHA256(sig)
		if err = os.Rename(sigPath, filepath.Join(objects, sigDigest)); err != nil {
			return Artifact{}, err
		}
		return Artifact{Name: "signature-payload", SHA256: SHA256(payload), Length: int64(len(payload)), AssetID: "1", SignatureSHA256: sigDigest, SignatureLength: int64(len(sig)), SignatureAssetID: "2", KeyID: "test-artifact"}, nil
	}
	descriptorFiles := []string{}
	imageDirectories := map[string]string{}
	catalogVersion := int64(1)
	previousMetadata := ""
	existingIDs := map[string]bool{}
	existingVersions := map[string]bool{}
	omitted := map[string]bool{}
	for _, id := range in.OmitReleaseIDs {
		if !validID(id) {
			return errors.New("invalid omitted test release ID")
		}
		omitted[id] = true
	}
	if in.PreviousFixtureDirectory != "" {
		previous := in.PreviousFixtureDirectory
		var priorOmitted []string
		if b, err := os.ReadFile(filepath.Join(previous, "test-omitted-release-ids.json")); err == nil {
			if json.Unmarshal(b, &priorOmitted) != nil {
				return errors.New("invalid prior fixture omissions")
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		for _, id := range priorOmitted {
			omitted[id] = true
		}
		if _, err = os.Stat(filepath.Join(previous, "TEST-FIXTURE-ONLY.txt")); err != nil {
			return errors.New("previous fixture is not marked as test-only")
		}
		previousRoot := filepath.Join(previous, "test-trusted-root.json")
		if err = VerifyPreparedMirror(filepath.Join(previous, "feed"), previousRoot); err != nil {
			return err
		}
		if err = copyRegular(previousRoot, rootFile); err != nil {
			return err
		}
		if err = copyRegular(filepath.Join(previous, "test-artifact-keys.json"), policyFile); err != nil {
			return err
		}
		for role, file := range keyFiles {
			if err = copyRegular(filepath.Join(previous, "private-test-keys", role+".pem"), file); err != nil {
				return err
			}
		}
		if err = cloneFixtureTree(filepath.Join(previous, "object-inputs"), objects); err != nil {
			return err
		}
		if err = cloneFixtureTree(filepath.Join(previous, "feed"), filepath.Join(in.OutputDirectory, "feed")); err != nil {
			return err
		}
		var pointer struct {
			SnapshotID string `json:"snapshotId"`
		}
		pointerBytes, e := os.ReadFile(filepath.Join(previous, "feed", "index.json"))
		if e != nil || json.Unmarshal(pointerBytes, &pointer) != nil || !snapshotID.MatchString(pointer.SnapshotID) {
			return errors.New("invalid previous test snapshot")
		}
		previousMetadata = filepath.Join(previous, "feed", "snapshots", pointer.SnapshotID, "metadata")
		timestampBytes, e := os.ReadFile(filepath.Join(previousMetadata, "timestamp.json"))
		if e != nil {
			return e
		}
		timestamp, e := metadata.Timestamp().FromBytes(timestampBytes)
		if e != nil {
			return e
		}
		catalogVersion = timestamp.Signed.Version + 1
		files, e := filepath.Glob(filepath.Join(previous, "test-descriptor-*.json"))
		if e != nil {
			return e
		}
		for _, file := range files {
			b, e := os.ReadFile(file)
			if e != nil {
				return e
			}
			var descriptor Descriptor
			if json.Unmarshal(b, &descriptor) != nil || !validID(descriptor.ReleaseID) {
				return errors.New("invalid previous test descriptor")
			}
			existingIDs[descriptor.ReleaseID] = true
			manifest, err := os.ReadFile(filepath.Join(objects, descriptor.Manifest.SHA256))
			var release Release
			if err != nil || json.Unmarshal(manifest, &release) != nil || release.ID != descriptor.ReleaseID {
				return errors.New("previous test release manifest unavailable")
			}
			existingVersions[fixtureReleaseKey(release)] = true
			dest := filepath.Join(in.OutputDirectory, filepath.Base(file))
			if e = copyRegular(file, dest); e != nil {
				return e
			}
			if !omitted[descriptor.ReleaseID] {
				descriptorFiles = append(descriptorFiles, dest)
			}
		}
	}

	for id := range omitted {
		if !existingIDs[id] {
			return errors.New("omitted release does not exist in previous fixture")
		}
	}
	omissionIDs := []string{}
	for id := range omitted {
		omissionIDs = append(omissionIDs, id)
	}
	sort.Strings(omissionIDs)
	omissionBytes, _ := json.Marshal(omissionIDs)
	if err = os.WriteFile(filepath.Join(in.OutputDirectory, "test-omitted-release-ids.json"), omissionBytes, 0600); err != nil {
		return err
	}

	for _, entry := range entries {
		raw, err := os.ReadFile(entry.ManifestFile)
		if err != nil {
			return err
		}
		var r Release
		if json.Unmarshal(raw, &r) != nil {
			return errors.New("test manifest JSON invalid")
		}
		if (r.Kind != "system" && r.Kind != "theme") || !validID(r.ID) || r.Version == "" {
			return errors.New("test fixture requires explicit system or theme release identity")
		}
		if len(r.Images) != 0 {
			return errors.New("fixture manifest images must come from measured image export")
		}
		if len(r.Artifacts) != 0 {
			return errors.New("fixture manifest must not reference unprovided artifacts")
		}

		if existingIDs[r.ID] {
			return errors.New("test release ID already exists; issue a new immutable release")
		}
		if existingVersions[fixtureReleaseKey(r)] {
			return errors.New("test release kind/theme/version already exists; issue a new immutable version")
		}
		existingIDs[r.ID] = true
		existingVersions[fixtureReleaseKey(r)] = true
		r.PublisherID = "sedge-local-test"
		r.RepositoryID = "1"
		if r.Kind == "system" {
			imageBytes, err := os.ReadFile(filepath.Join(entry.ImagesDirectory, "images.json"))
			if err != nil {
				return err
			}
			var imageValues map[string]Image
			if json.Unmarshal(imageBytes, &imageValues) != nil || len(imageValues) != 5 {
				return errors.New("fixture requires five measured exported images")
			}
			for _, role := range []string{"core", "runner", "executor", "media", "upload"} {
				image, ok := imageValues[role]
				if !ok {
					return errors.New("fixture image role missing")
				}
				image.Role = role
				imageDirectories[image.IndexDigest] = filepath.Join(entry.ImagesDirectory, role)
				if err = bindFixturePlatforms(&image, r.RuntimeBindings); err != nil {
					return err
				}
				payload, _ := json.Marshal(map[string]any{"critical": map[string]any{"type": "cosign container image signature", "identity": map[string]string{"docker-reference": image.Repository}, "image": map[string]string{"docker-manifest-digest": image.IndexDigest}}})
				a, err := putSigned(payload)
				if err != nil {
					return err
				}
				a.Name = role + "-image-signature-payload"
				image.Signature = a
				r.Images = append(r.Images, image)
			}

		} else {
			if entry.ArtifactFile == "" || !hashID.MatchString(r.PackageDigest) {
				return errors.New("theme fixture requires measured packageDigest and archive")
			}
			archive, err := os.ReadFile(entry.ArtifactFile)
			if err != nil {
				return err
			}
			a, err := putSigned(archive)
			if err != nil {
				return err
			}
			a.Name = r.ThemeID + "-" + r.Version + ".zip"
			r.Artifacts = []Artifact{a}
		}
		manifest, _ := json.Marshal(r)
		var parsed any
		json.Unmarshal(manifest, &parsed)
		if _, err = contracts.ParseObject("UpdateReleaseManifestSchema", parsed); err != nil {
			return fmt.Errorf("measured fixture manifest schema rejected: %w", err)
		}
		if err = validateRelease(r); err != nil {
			return err
		}
		a, err := putSigned(manifest)
		if err != nil {
			return err
		}
		tag := r.Kind + "/v" + r.Version
		if r.Kind == "theme" {
			tag = "theme/" + r.ThemeID + "/v" + r.Version
		}
		d := Descriptor{SchemaVersion: 1, Kind: r.Kind, ReleaseID: r.ID, Version: r.Version, Channel: r.Channel, RepositoryID: r.RepositoryID, Repository: "sedge-test/fixture", Commit: strings.Repeat("0", 40), Tag: tag, PublishedAt: time.Now().UTC().Format(time.RFC3339), Status: "available", Manifest: SignedObject{Object: Object{a.AssetID, a.Length, a.SHA256}, Signature: Object{a.SignatureAssetID, a.SignatureLength, a.SignatureSHA256}}, Changes: strings.Join(r.Changes, "\n"), Risk: "仅本地隔离测试", Replaces: []string{}, Compatibility: DescriptorCompatibility{FromVersions: r.FromVersions, MinUpdater: r.MinUpdaterVersion, MinInstaller: "0.0.0", Platforms: r.Platforms, Maintenance: "本地隔离更新测试"}}
		descriptorBytes, _ := json.Marshal(d)
		descriptorFile := filepath.Join(in.OutputDirectory, "test-descriptor-"+r.ID+".json")
		os.WriteFile(descriptorFile, descriptorBytes, 0600)
		descriptorFiles = append(descriptorFiles, descriptorFile)
	}
	prepared := filepath.Join(in.OutputDirectory, "feed")
	if err = BuildCatalog(CatalogBuild{RootFile: rootFile, PolicyFile: policyFile, DescriptorFiles: descriptorFiles, ObjectDirectory: objects, ImageDirectories: imageDirectories, OutputDirectory: prepared, SnapshotID: newID(), Version: catalogVersion, PreviousMetadata: previousMetadata, KeyFiles: keyFiles}); err != nil {
		return err
	}
	if err = VerifyPreparedMirror(prepared, rootFile); err != nil {
		return err
	}
	return atomicWrite(filepath.Join(in.OutputDirectory, "TEST-FIXTURE-ONLY.txt"), []byte("仅限隔离测试。此目录含临时测试私钥，不得用于生产信任根、公开源、生产导入或发布。\n"))
}

func bindFixturePlatforms(image *Image, bindings map[string]RuntimeBinding) error {
	for platform, p := range image.Platforms {
		binding, ok := bindings[platform]
		if !ok {
			return fmt.Errorf("measured runtime binding missing for %s", platform)
		}
		if !ociDigest.MatchString(p.ConfigDigest) {
			return errors.New("measured image config digest invalid")
		}
		p.RuntimeDigest = binding.RuntimeDigest
		p.ExecutorDigest = strings.TrimPrefix(p.ConfigDigest, "sha256:")
		if image.Role == "executor" && binding.ExecutorDigest != p.ExecutorDigest {
			return errors.New("measured executor binding differs from image config digest")
		}
		image.Platforms[platform] = p
	}
	return nil
}

func cloneFixtureTree(source, destination string) error {
	return filepath.WalkDir(source, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, p)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, rel)
		if d.Type()&os.ModeSymlink != 0 {
			return errors.New("previous fixture contains symlink")
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		if _, err = os.Stat(target); err == nil {
			return errors.New("fixture destination already contains retained object")
		}
		if err = os.Link(p, target); err == nil {
			return nil
		}
		return streamCopyRegular(p, target)
	})
}

func fixtureReleaseKey(r Release) string {
	return r.Kind + "\x00" + r.ThemeID + "\x00" + r.Version
}
