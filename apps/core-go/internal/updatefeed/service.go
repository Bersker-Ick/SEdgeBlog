package updatefeed

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	tufconfig "github.com/theupdateframework/go-tuf/v2/metadata/config"
	"github.com/theupdateframework/go-tuf/v2/metadata/updater"
)

var safeID = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,160}$`)

func validID(value string) bool { return value != "." && value != ".." && safeID.MatchString(value) }

var hashID = regexp.MustCompile(`^[a-f0-9]{64}$`)
var snapshotID = regexp.MustCompile(`^(?:[a-f0-9]{40,64}|[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12})$`)

type Object struct {
	AssetID string `json:"assetId"`
	Length  int64  `json:"length"`
	SHA256  string `json:"sha256"`
}
type SignedObject struct {
	Object
	Signature Object `json:"signature"`
}
type Descriptor struct {
	SchemaVersion int                     `json:"schemaVersion"`
	Kind          string                  `json:"kind"`
	ReleaseID     string                  `json:"releaseId"`
	Version       string                  `json:"version"`
	Channel       string                  `json:"channel"`
	RepositoryID  string                  `json:"repositoryId"`
	Repository    string                  `json:"repository"`
	Commit        string                  `json:"commit"`
	Tag           string                  `json:"tag"`
	PublishedAt   string                  `json:"publishedAt"`
	Status        string                  `json:"status"`
	Manifest      SignedObject            `json:"manifest"`
	Changes       string                  `json:"changes"`
	Risk          string                  `json:"risk"`
	Replaces      []string                `json:"replaces"`
	Compatibility DescriptorCompatibility `json:"compatibility"`
	Support       DescriptorSupport       `json:"support"`
}

func New(c Config) (*Service, error) {
	if c.cache == nil {
		c.cache = newResponseCache()
	}
	if !validID(c.PublisherID) || !regexp.MustCompile(`^[0-9]+$`).MatchString(c.RepositoryID) || len(c.Root) == 0 || c.TrustDir == "" || c.Profile.PublisherID != c.PublisherID {
		return nil, errors.New("update publisher trust unavailable")
	}
	if e := ValidateProfile(c.Profile); e != nil {
		return nil, e
	}
	if c.Platform == "" {
		return nil, errors.New("update platform required")
	}
	if c.DockerBinary == "" {
		c.DockerBinary = "docker"
	}
	if e := os.MkdirAll(c.TrustDir, 0700); e != nil {
		return nil, e
	}
	service := &Service{cfg: c, quarantined: map[string]bool{}, quarantineRecords: map[string]quarantineRecord{}}
	if err := service.loadQuarantine(); err != nil {
		return nil, err
	}
	return service, nil
}

func (s *Service) quarantinePath() string {
	if s.cfg.TrustDir == "" || s.cfg.PublisherID == "" {
		return ""
	}
	return filepath.Join(s.cfg.TrustDir, s.cfg.PublisherID, "quarantine.json")
}

func (s *Service) profileDigest() string {
	raw, _ := json.Marshal(s.cfg.Profile)
	return SHA256(raw)
}

func (s *Service) quarantineKey(category, endpointID string) string {
	return s.profileDigest() + ":" + category + ":" + endpointID
}

func (s *Service) loadQuarantine() error {
	path := s.quarantinePath()
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var disk quarantineDisk
	if json.Unmarshal(raw, &disk) != nil {
		return errors.New("quarantine state unavailable")
	}
	for _, record := range disk.Records {
		if record.ProfileDigest == "" || record.Category == "" || record.EndpointID == "" || record.Reason == "" {
			return errors.New("quarantine state unavailable")
		}
		key := record.ProfileDigest + ":" + record.Category + ":" + record.EndpointID
		s.quarantineRecords[key] = record
		s.quarantined[key] = true
	}
	return nil
}

func (s *Service) persistQuarantine() error {
	path := s.quarantinePath()
	if path == "" {
		return nil
	}
	disk := quarantineDisk{Records: make([]quarantineRecord, 0, len(s.quarantineRecords))}
	for _, record := range s.quarantineRecords {
		disk.Records = append(disk.Records, record)
	}
	raw, err := json.Marshal(disk)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	temporary := path + ".tmp-" + newID()
	if err = os.WriteFile(temporary, raw, 0600); err != nil {
		return err
	}
	if err = os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

func (s *Service) isQuarantined(category, endpointID string) bool {
	return s.quarantined[s.quarantineKey(category, endpointID)]
}

func (s *Service) quarantineEndpoint(category, endpointID, reason string) error {
	if s.quarantined == nil {
		s.quarantined = map[string]bool{}
	}
	if s.quarantineRecords == nil {
		s.quarantineRecords = map[string]quarantineRecord{}
	}
	profileDigest := s.profileDigest()
	key := profileDigest + ":" + category + ":" + endpointID
	s.quarantined[key] = true
	s.quarantineRecords[key] = quarantineRecord{ProfileDigest: profileDigest, Category: category, EndpointID: endpointID, Reason: reason, ObservedAt: time.Now().UTC()}
	if err := s.persistQuarantine(); err != nil {
		s.quarantineErr = err
		return err
	}
	return nil
}
func ValidateProfile(p SourceProfile) error {
	if p.Images == nil {
		p.Images = []ImageEndpoint{}
	}
	raw, _ := json.Marshal(p)
	var object any
	if json.Unmarshal(raw, &object) != nil {
		return errors.New("invalid source profile")
	}
	if _, err := contracts.ParseObject("UpdateSourceProfileSchema", object); err != nil {
		return errors.New("source profile schema rejected")
	}
	if !validID(p.ID) || p.Revision < 1 || len(p.Metadata) < 1 || len(p.Metadata) > 3 || len(p.Artifacts) < 1 || len(p.Artifacts) > 3 || len(p.Images) > 3 || p.Policy.MaxDownloadBytes <= 0 || p.Policy.TimeoutSeconds < 5 || p.Policy.TimeoutSeconds > 300 {
		return errors.New("invalid update source profile")
	}
	for _, es := range [][]Endpoint{p.Metadata, p.Artifacts} {
		for _, e := range es {
			if _, err := validURL(e.BaseURL); err != nil {
				return err
			}
			if e.Kind != "github-native" && e.Kind != "github-prefix" && e.Kind != "sedge-static-v1" {
				return errors.New("unsupported update source adapter")
			}
			if e.Kind == "github-prefix" && e.CredentialRef != "" {
				return errors.New("public prefix proxy cannot receive credentials")
			}
			if p.Mode != "github-native" && !p.Policy.AllowGithubFallback && e.Kind == "github-native" {
				return errors.New("GitHub fallback is disabled")
			}
		}
	}
	for _, e := range p.Images {
		if _, err := validURL(e.RegistryOrigin); err != nil {
			return err
		}
		for _, m := range e.RepositoryMappings {
			if strings.Contains(m.Physical, "..") || strings.ContainsAny(m.Physical, "?#@\\") || strings.HasPrefix(m.Physical, "/") {
				return errors.New("invalid OCI repository mapping")
			}
		}
	}
	return nil
}
func (s *Service) transport(ctx context.Context, e Endpoint, b *budget) (*transport, error) {
	u, err := validURL(e.BaseURL)
	if err != nil {
		return nil, err
	}
	return newTransport(ctx, s.cfg, append([]string{origin(u)}, e.Origins...), b)
}
func (s *Service) metadataLocation(ctx context.Context, e Endpoint, b *budget) (string, string, tufFetcher, error) {
	t, err := s.transport(ctx, e, b)
	f := tufFetcher{t: t, credential: e.CredentialRef}
	if err != nil {
		return "", "", f, err
	}
	base := strings.TrimRight(e.BaseURL, "/")
	if e.Kind == "sedge-static-v1" {
		raw, _, err := t.get(base+"/index.json", e.CredentialRef, 4096, nil)
		if err != nil {
			return "", "", f, err
		}
		var index struct {
			SchemaVersion int    `json:"schemaVersion"`
			SnapshotID    string `json:"snapshotId"`
		}
		if json.Unmarshal(raw, &index) != nil || index.SchemaVersion != 1 || !snapshotID.MatchString(index.SnapshotID) {
			return "", "", f, errors.New("invalid update snapshot locator")
		}
		return base + "/snapshots/" + index.SnapshotID + "/metadata/", base + "/snapshots/" + index.SnapshotID + "/targets/", f, nil
	}
	if e.Kind == "github-prefix" {
		base += "/https://api.github.com"
	}
	// The native adapter resolves one immutable metadata commit, then uses the
	// Contents API raw representation for every file in that exact commit.
	raw, _, err := t.get(base+"/repos/"+s.cfg.Repository+"/commits/update-metadata", e.CredentialRef, 1<<20, nil)
	if err != nil {
		return "", "", f, err
	}
	var commit struct {
		SHA string `json:"sha"`
	}
	if json.Unmarshal(raw, &commit) != nil || !regexp.MustCompile(`^[a-f0-9]{40}$`).MatchString(commit.SHA) {
		return "", "", f, errors.New("invalid metadata commit")
	}
	prefix := base + "/repos/" + s.cfg.Repository + "/contents/"
	f.rewrite = func(raw string) string { return raw + "?ref=" + commit.SHA }
	return prefix + "metadata/", prefix + "targets/", f, nil
}
func (s *Service) Check(ctx context.Context) (Catalog, error) {
	return s.CheckWithBudget(ctx, s.cfg.Profile.Policy.MaxDownloadBytes)
}

// CheckWithBudget bounds all metadata, descriptor, and signature reads in a
// directory refresh. Callers may reserve this upper bound before network access.
func (s *Service) CheckWithBudget(ctx context.Context, maxBytes int64) (Catalog, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if maxBytes <= 0 {
		return Catalog{}, errors.New("metadata budget exhausted")
	}
	if maxBytes > s.cfg.Profile.Policy.MaxDownloadBytes {
		maxBytes = s.cfg.Profile.Policy.MaxDownloadBytes
	}
	b := &budget{remaining: maxBytes}
	return s.check(ctx, b)
}
func (s *Service) check(ctx context.Context, b *budget) (catalog Catalog, resultErr error) {
	unlock, err := s.lockTrust()
	if err != nil {
		return Catalog{}, err
	}
	defer unlock()
	defer func() {
		if err := s.syncTrustedMetadata(); err != nil && resultErr == nil {
			catalog = Catalog{}
			resultErr = err
		}
	}()
	if err = s.pinIdentity(); err != nil {
		return Catalog{}, err
	}
	if err = s.checkClock(); err != nil {
		return Catalog{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(s.cfg.Profile.Policy.TimeoutSeconds)*time.Second)
	defer cancel()
	var last error
	for _, e := range s.cfg.Profile.Metadata {
		if s.isQuarantined("metadata", e.ID) {
			continue
		}
		meta, target, f, err := s.metadataLocation(ctx, e, b)
		if err != nil {
			last = err
			continue
		}
		trustedRoot := s.cfg.Root
		if persisted, readErr := os.ReadFile(filepath.Join(s.cfg.TrustDir, s.cfg.PublisherID, "metadata", "root.json")); readErr == nil {
			trustedRoot = persisted
		} else if !os.IsNotExist(readErr) {
			return Catalog{}, errors.New("persistent trust root unavailable")
		}
		cfg, err := tufconfig.New(meta, trustedRoot)
		if err != nil {
			return Catalog{}, err
		}
		cfg.LocalMetadataDir = filepath.Join(s.cfg.TrustDir, s.cfg.PublisherID, "metadata")
		cfg.LocalTargetsDir = filepath.Join(s.cfg.TrustDir, s.cfg.PublisherID, "targets")
		cfg.RemoteTargetsURL = target
		cfg.Fetcher = f
		up, err := updater.New(cfg)
		if err == nil {
			err = up.Refresh()
		}
		if err != nil {
			last = errors.New("update trust refresh failed")
			continue
		}
		fetchTarget := func(name string) ([]byte, error) {
			info, err := up.GetTargetInfo(name)
			if err != nil {
				return nil, err
			}
			if info.Length > 4<<20 {
				return nil, errors.New("update target too large")
			}
			_, raw, err := up.DownloadTarget(info, "", target)
			return raw, err
		}
		if _, ok := up.GetTopLevelTargets()["trust/artifact-keys.json"]; !ok {
			return Catalog{}, errors.New("artifact key policy must be a top-level target")
		}
		policy, err := fetchTarget("trust/artifact-keys.json")
		if err != nil {
			last = err
			continue
		}
		var keys KeyPolicy
		if json.Unmarshal(policy, &keys) != nil || keys.PublisherID != s.cfg.PublisherID {
			return Catalog{}, errors.New("artifact policy publisher mismatch")
		}
		s.keys = keys
		last = nil
		cat := Catalog{PublisherID: s.cfg.PublisherID, ObservedAt: time.Now().UTC(), Releases: []Release{}}
		for _, kind := range []string{"system", "theme", "updater"} {
			raw, err := fetchTarget(kind + "/catalog.json")
			if err != nil {
				last = errors.New("signed release catalog unavailable")
				break
			}
			var paths []string
			if json.Unmarshal(raw, &paths) != nil || len(paths) > 200 {
				return Catalog{}, errors.New("invalid release catalog")
			}
			for _, name := range paths {
				if !strings.HasPrefix(name, kind+"/") || strings.Contains(name, "..") || strings.ContainsAny(name, "\\?#") {
					return Catalog{}, errors.New("invalid delegated target path")
				}
				raw, err = fetchTarget(name)
				if err != nil {
					return Catalog{}, errors.New("release descriptor unavailable")
				}
				var descriptorObject any
				if json.Unmarshal(raw, &descriptorObject) != nil {
					return Catalog{}, errors.New("invalid release descriptor")
				}
				if _, err := contracts.ParseObject("UpdateReleaseDescriptorSchema", descriptorObject); err != nil {
					return Catalog{}, errors.New("release descriptor schema rejected")
				}
				var d Descriptor
				if json.Unmarshal(raw, &d) != nil || d.SchemaVersion != 1 || d.Kind != kind || d.RepositoryID != s.cfg.RepositoryID || d.Repository != s.cfg.Repository {
					return Catalog{}, errors.New("release publisher identity mismatch")
				}
				manifest, err := s.object(ctx, d.Manifest.Object, b)
				if err != nil {
					return Catalog{}, err
				}
				sig, err := s.object(ctx, d.Manifest.Signature, b)
				if err != nil {
					return Catalog{}, err
				}
				verified := false
				for keyID := range keys.Keys {
					if s.verifySignature(kind, keyID, manifest, sig) == nil {
						verified = true
						break
					}
				}
				if !verified {
					return Catalog{}, errors.New("release manifest signature failed")
				}
				var manifestObject any
				if json.Unmarshal(manifest, &manifestObject) != nil {
					return Catalog{}, errors.New("invalid release manifest")
				}
				if _, err := contracts.ParseObject("UpdateReleaseManifestSchema", manifestObject); err != nil {
					return Catalog{}, errors.New("release manifest schema rejected")
				}
				var r Release
				if json.Unmarshal(manifest, &r) != nil || r.ID != d.ReleaseID || r.Kind != kind || r.Version != d.Version || r.Channel != d.Channel || !slices.Equal(r.FromVersions, d.Compatibility.FromVersions) || !slices.Equal(r.Platforms, d.Compatibility.Platforms) || r.MinUpdaterVersion != d.Compatibility.MinUpdater || r.PublisherID != s.cfg.PublisherID || r.RepositoryID != s.cfg.RepositoryID {
					return Catalog{}, errors.New("release manifest identity mismatch")
				}
				r.Descriptor = d
				r.ManifestDigest = SHA256(manifest)
				r.Revoked = d.Status == "revoked"
				if d.Status != "available" && !r.Revoked {
					return Catalog{}, errors.New("invalid release status")
				}
				if err := validateRelease(r); err != nil {
					return Catalog{}, err
				}
				cat.Releases = append(cat.Releases, r)
			}
			if err != nil {
				break
			}
		}
		if last != nil {
			continue
		}
		if err := s.pinReleases(cat); err != nil {
			return Catalog{}, err
		}
		s.catalog = cat
		return cat, nil
	}
	if last == nil {
		last = errors.New("no trusted update metadata endpoint available")
	}
	return Catalog{}, last
}
func validateRelease(r Release) error {
	if r.SchemaMin > r.SchemaMax || r.TargetSchema != r.DatabaseMigration.To || r.DatabaseMigration.From < r.SchemaMin || r.DatabaseMigration.From > r.SchemaMax || r.Migration != (r.DatabaseMigration.From != r.DatabaseMigration.To) {
		return errors.New("release schema transition is inconsistent")
	}
	if r.Kind == "theme" && (!validID(r.ThemeID) || !hashID.MatchString(r.PackageDigest)) {
		return errors.New("theme release identity missing")
	}
	if r.Kind == "system" {
		if r.Requirements.MemoryBytes <= 0 || r.Requirements.DiskBytes <= 0 || r.Requirements.Inodes <= 0 {
			return errors.New("system release resource requirements missing")
		}
		for _, platform := range r.Platforms {
			binding, ok := r.RuntimeBindings[platform]
			if !ok || binding.ProtocolVersion == "" || binding.RuntimeDigest == "" || binding.ExecutorDigest == "" {
				return errors.New("system runtime binding missing")
			}
			for _, image := range r.Images {
				p, ok := image.Platforms[platform]
				if !ok || !ociDigest.MatchString(p.ManifestDigest) || !ociDigest.MatchString(p.ConfigDigest) || p.DownloadBytes <= 0 || p.ExpandedBytes <= 0 || p.RuntimeDigest == "" || p.ExecutorDigest == "" {
					return errors.New("system image platform binding missing")
				}
			}
		}
	}

	if !validID(r.ID) || r.Kind != "system" && r.Kind != "theme" && r.Kind != "updater" {
		return errors.New("invalid release")
	}
	names := map[string]bool{}
	for _, a := range r.Artifacts {
		if !validID(a.Name) || names[a.Name] || !hashID.MatchString(a.SHA256) || a.Length <= 0 || !hashID.MatchString(a.SignatureSHA256) || a.SignatureLength <= 0 {
			return errors.New("invalid release artifact")
		}
		names[a.Name] = true
	}
	if r.Kind == "system" {
		roles := map[string]bool{}
		for _, i := range r.Images {
			if roles[i.Role] {
				return errors.New("duplicate image role")
			}
			roles[i.Role] = true
		}
		for _, role := range []string{"core", "runner", "executor", "media", "upload"} {
			if !roles[role] {
				return errors.New("incomplete system images")
			}
		}
	}
	return nil
}
func (s *Service) object(ctx context.Context, a Object, b *budget) ([]byte, error) {
	if !hashID.MatchString(a.SHA256) || a.Length < 1 {
		return nil, errors.New("invalid artifact locator")
	}
	for _, e := range s.cfg.Profile.Artifacts {
		if s.isQuarantined("artifact", e.ID) {
			continue
		}
		t, err := s.transport(ctx, e, b)
		if err != nil {
			continue
		}
		base := strings.TrimRight(e.BaseURL, "/")
		raw := base + "/objects/sha256/" + a.SHA256
		if e.Kind == "github-native" {
			if !regexp.MustCompile(`^[0-9]+$`).MatchString(a.AssetID) {
				return nil, errors.New("invalid GitHub asset identity")
			}
			raw = base + "/repos/" + s.cfg.Repository + "/releases/assets/" + a.AssetID
		}
		if e.Kind == "github-prefix" {
			raw = base + "/https://api.github.com/repos/" + s.cfg.Repository + "/releases/assets/" + a.AssetID
		}
		data, _, err := t.get(raw, e.CredentialRef, a.Length, map[string][]string{"Accept": {"application/octet-stream"}})
		if err != nil {
			continue
		}
		if int64(len(data)) != a.Length || SHA256(data) != a.SHA256 {
			if err = s.quarantineEndpoint("artifact", e.ID, "digest_mismatch"); err != nil {
				return nil, err
			}
			continue
		}
		return data, nil
	}
	return nil, errors.New("verified artifact unavailable from approved candidates")
}
func (s *Service) artifact(ctx context.Context, a Artifact, kind string, b *budget) ([]byte, error) {
	data, err := s.object(ctx, Object{a.AssetID, a.Length, a.SHA256}, b)
	if err != nil {
		return nil, err
	}
	sig, err := s.object(ctx, Object{a.SignatureAssetID, a.SignatureLength, a.SignatureSHA256}, b)
	if err != nil {
		return nil, err
	}
	if err = s.verifySignature(kind, a.KeyID, data, sig); err != nil {
		return nil, err
	}
	return data, nil
}
func (s *Service) Download(ctx context.Context, id, dest string) (Bundle, error) {
	return s.DownloadWithBudget(ctx, id, dest, s.cfg.Profile.Policy.MaxDownloadBytes)
}
func (s *Service) DownloadWithBudget(ctx context.Context, id, dest string, maxBytes int64) (Bundle, error) {
	return s.DownloadExpectedWithBudget(ctx, id, "", dest, maxBytes)
}

// DownloadExpectedWithBudget binds the refreshed candidate to the host plan
// before creating a destination, reusing an archive, or fetching any payload.
func (s *Service) DownloadExpectedWithBudget(ctx context.Context, id, manifestDigest, dest string, maxBytes int64) (resultBundle Bundle, resultErr error) {
	defer func() { resultErr = localStorageError(resultErr) }()
	s.mu.Lock()
	defer s.mu.Unlock()
	if maxBytes <= 0 {
		return Bundle{}, errors.New("download budget exhausted")
	}
	if maxBytes > s.cfg.Profile.Policy.MaxDownloadBytes {
		maxBytes = s.cfg.Profile.Policy.MaxDownloadBytes
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(s.cfg.Profile.Policy.TimeoutSeconds)*time.Second)
	defer cancel()
	b := &budget{remaining: maxBytes}
	cat, err := s.check(ctx, b)
	if err != nil {
		return Bundle{}, err
	}
	var r Release
	for _, candidate := range cat.Releases {
		if candidate.ID == id {
			r = candidate
		}
	}
	if r.ID == "" || r.Revoked {
		return Bundle{}, errors.New("release is unavailable or revoked")
	}
	if manifestDigest != "" && r.ManifestDigest != manifestDigest {
		return Bundle{}, ErrExpectedReleaseChanged
	}
	if err = os.MkdirAll(dest, 0700); err != nil {
		return Bundle{}, err
	}
	bundle := Bundle{Release: r, Directory: dest, Artifacts: map[string]string{}, Images: map[string]string{}}
	for _, a := range r.Artifacts {
		path := filepath.Join(dest, a.Name)
		if verifyCachedArtifact(ctx, path, a) == nil {
			bundle.Artifacts[a.Name] = path
			continue
		}
		if ctx.Err() != nil {
			return Bundle{}, ctx.Err()
		}
		data, err := s.artifact(ctx, a, r.Kind, b)
		if err != nil {
			return Bundle{}, err
		}
		if err = atomicWrite(path, data); err != nil {
			return Bundle{}, err
		}
		bundle.Artifacts[a.Name] = path
	}
	for _, i := range r.Images {
		archivePath, pathErr := cachePath(dest, i.Role+".docker.tar")
		if pathErr != nil {
			return Bundle{}, pathErr
		}
		if _, statErr := os.Lstat(archivePath); statErr == nil {
			imageID, reuseErr := s.reuseImageArchive(ctx, dest, i)
			if reuseErr == nil {
				bundle.Images[i.Role] = imageID
				continue
			}
			if ctx.Err() != nil {
				return Bundle{}, ctx.Err()
			}
			if errors.Is(reuseErr, ErrLocalStorage) || errors.Is(reuseErr, ErrLocalImageImport) {
				return Bundle{}, reuseErr
			}
			if removeErr := os.Remove(archivePath); removeErr != nil {
				return Bundle{}, removeErr
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return Bundle{}, statErr
		}
		id, err := s.fetchImage(ctx, i, dest, b, true)
		if err != nil {
			return Bundle{}, err
		}
		bundle.Images[i.Role] = id
	}
	bundle.DownloadedBytes = b.used
	return bundle, nil
}
func atomicWrite(path string, data []byte) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".update-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if e = f.Chmod(0600); e == nil {
		_, e = f.Write(data)
	}
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e == nil {
		e = os.Rename(f.Name(), path)
		if e == nil {
			dir, err := os.Open(filepath.Dir(path))
			if err != nil {
				return err
			}
			e = dir.Sync()
			dir.Close()
		}
	}
	return e
}
func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
func (s *Service) Probe(ctx context.Context, p SourceProfile, limit int64) (ProbeResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := ProbeResult{ProbeID: newID(), ProfileRevision: p.Revision, PublisherID: p.PublisherID, ObservedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(15 * time.Minute)}
	if p.PublisherID != s.cfg.PublisherID || ValidateProfile(p) != nil || limit <= 0 {
		return out, errors.New("invalid source probe")
	}
	old := s.cfg.Profile
	s.cfg.Profile = p
	defer func() { s.cfg.Profile = old }()
	b := &budget{remaining: limit}
	cat, err := s.check(ctx, b)
	out.Metadata.Bytes = b.used
	if err != nil {
		out.Metadata.Error = "无法验证更新目录"
		return out, nil
	}
	out.Metadata.Available = true
	out.Artifacts.Available = len(cat.Releases) > 0
	if len(cat.Releases) == 0 {
		out.Artifacts.Error = "目录未提供可探测制品"
		return out, nil
	}
	for _, r := range cat.Releases {
		if len(r.Artifacts) > 0 {
			before := b.used
			_, err = s.artifact(ctx, r.Artifacts[0], r.Kind, b)
			out.Artifacts = ProbePart{Available: err == nil, Bytes: b.used - before}
			break
		}
	}
	for _, r := range cat.Releases {
		if r.Kind == "system" && len(r.Images) > 0 {
			before := b.used
			_, err = s.fetchImage(ctx, r.Images[0], "", b, false)
			out.Images = ProbePart{Available: err == nil, Bytes: b.used - before}
			if err != nil {
				out.Images.Error = "无法验证容器镜像"
			}
			break
		}
	}
	return out, nil
}

var _ = url.PathEscape

// WithProfile changes only transport selection. Installed publisher, trust
// history, host network permissions, and credentials retain their identity.
func (s *Service) WithProfile(profile SourceProfile) (*Service, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if profile.PublisherID != s.cfg.PublisherID {
		return nil, errors.New("source cannot change installed publisher")
	}
	c := s.cfg
	c.Profile = profile
	return New(c)
}
