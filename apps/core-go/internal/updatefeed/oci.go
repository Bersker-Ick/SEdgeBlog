package updatefeed

import (
	"context"
	"encoding/json"
	"errors"

	"net/http"
	"net/url"

	"regexp"
	"strings"
)

type ociDescriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
	Platform  struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
	} `json:"platform"`
}
type ociManifest struct {
	SchemaVersion int             `json:"schemaVersion"`
	MediaType     string          `json:"mediaType"`
	Manifests     []ociDescriptor `json:"manifests"`
	Config        ociDescriptor   `json:"config"`
	Layers        []ociDescriptor `json:"layers"`
}

var ociDigest = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
var bearerChallenge = regexp.MustCompile(`^Bearer realm="([^"]+)",service="([^"]+)"(?:,scope="([^"]+)")?$`)

func contains(a []string, s string) bool {
	for _, v := range a {
		if v == s {
			return true
		}
	}
	return false
}
func (s *Service) ociGet(t *transport, e ImageEndpoint, repo, kind, digest string, max int64) ([]byte, error) {
	if !ociDigest.MatchString(digest) {
		return nil, errors.New("invalid OCI digest")
	}
	raw := strings.TrimRight(e.RegistryOrigin, "/") + "/v2/" + repo + "/" + kind + "/" + digest
	headers := http.Header{"Accept": {"application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json, application/vnd.docker.distribution.manifest.list.v2+json"}}
	credential := e.CredentialRef
	if token := t.tokens[e.RegistryOrigin+"/"+repo]; token != "" {
		headers.Set("Authorization", token)
		credential = ""
	}
	data, h, err := t.get(raw, credential, max, headers)
	if err != nil && h != nil {
		c := bearerChallenge.FindStringSubmatch(h.Get("WWW-Authenticate"))
		if len(c) == 4 {
			realm, pe := url.Parse(c[1])
			if pe != nil || realm.RawQuery != "" || realm.Scheme != "https" || realm.User != nil || !contains(e.TokenOrigins, origin(realm)) {
				return nil, errors.New("OCI token service denied")
			}
			scope := "repository:" + repo + ":pull"
			if c[3] != "" && c[3] != scope {
				return nil, errors.New("OCI token scope denied")
			}
			q := url.Values{"service": {c[2]}, "scope": {scope}}
			tokenCredential := ""
			if credential, ok := t.credentials[e.CredentialRef]; ok && credential.Origin == origin(realm) {
				tokenCredential = e.CredentialRef
			}
			td, _, te := t.get(realm.String()+"?"+q.Encode(), tokenCredential, 64<<10, nil)
			if te != nil {
				return nil, errors.New("OCI authentication unavailable")
			}
			var token struct {
				Token       string `json:"token"`
				AccessToken string `json:"access_token"`
			}
			if json.Unmarshal(td, &token) != nil {
				return nil, errors.New("invalid OCI token response")
			}
			if token.Token == "" {
				token.Token = token.AccessToken
			}
			if token.Token == "" || strings.ContainsAny(token.Token, "\r\n") {
				return nil, errors.New("invalid OCI token")
			}
			headers.Set("Authorization", "Bearer "+token.Token)
			t.tokens[e.RegistryOrigin+"/"+repo] = "Bearer " + token.Token
			data, _, err = t.get(raw, "", max, headers)
		}
	}
	if err != nil {
		return nil, err
	}
	if "sha256:"+SHA256(data) != digest {
		return nil, errors.New("OCI content digest mismatch")
	}
	return data, nil
}
func parseManifest(raw []byte) (ociManifest, error) {
	var m ociManifest
	if json.Unmarshal(raw, &m) != nil || m.SchemaVersion != 2 {
		return m, errors.New("invalid OCI manifest")
	}
	return m, nil
}
func (s *Service) fetchImage(ctx context.Context, i Image, dest string, b *budget, load bool) (string, error) {
	p, ok := i.Platforms[s.cfg.Platform]
	if !ok {
		return "", errors.New("release platform unavailable")
	}
	signed, err := s.artifact(ctx, i.Signature, "system", b)
	if err != nil {
		return "", err
	}
	if VerifyImageIdentity(signed, i.Repository, i.IndexDigest) != nil {
		return "", errors.New("image signature identity mismatch")
	}
	for _, e := range s.cfg.Profile.Images {
		if s.isQuarantined("image", e.ID) {
			continue
		}
		physical := ""
		for _, m := range e.RepositoryMappings {
			if m.Logical == i.Repository {
				physical = m.Physical
			}
		}
		if physical == "" {
			continue
		}
		t, err := newTransport(ctx, s.cfg, append([]string{e.RegistryOrigin}, e.TokenOrigins...), b)
		if err != nil {
			continue
		}
		id, err := s.imageFromEndpoint(t, e, physical, i, p, dest, load)
		if err == nil {
			return id, nil
		}
		if errors.Is(err, ErrLocalStorage) || errors.Is(err, ErrLocalImageImport) {
			return "", err
		}
		if strings.Contains(err.Error(), "digest") {
			if quarantineErr := s.quarantineEndpoint("image", e.ID, "digest_mismatch"); quarantineErr != nil {
				return "", quarantineErr
			}
		}
	}
	return "", errors.New("verified OCI image unavailable from approved candidates")
}
func (s *Service) imageFromEndpoint(t *transport, e ImageEndpoint, repo string, i Image, p ImagePlatform, dest string, load bool) (string, error) {
	raw, err := s.ociGet(t, e, repo, "manifests", i.IndexDigest, 4<<20)
	if err != nil {
		return "", err
	}
	index, err := parseManifest(raw)
	if err != nil {
		return "", err
	}
	found := false
	for _, m := range index.Manifests {
		if m.Platform.OS+"/"+m.Platform.Architecture == s.cfg.Platform && m.Digest == p.ManifestDigest {
			found = true
		}
	}
	if !found {
		return "", errors.New("OCI platform mapping mismatch")
	}
	raw, err = s.ociGet(t, e, repo, "manifests", p.ManifestDigest, 4<<20)
	if err != nil {
		return "", err
	}
	manifest, err := parseManifest(raw)
	if err != nil || manifest.Config.Digest != p.ConfigDigest {
		return "", errors.New("OCI config mapping mismatch")
	}
	configRaw, err := s.ociGet(t, e, repo, "blobs", p.ConfigDigest, manifest.Config.Size)
	if err != nil {
		return "", err
	}
	var config struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
		RootFS       struct {
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
	}
	if json.Unmarshal(configRaw, &config) != nil || config.OS+"/"+config.Architecture != s.cfg.Platform || len(config.RootFS.DiffIDs) != len(manifest.Layers) {
		return "", errors.New("OCI config platform mismatch")
	}
	if !load {
		return p.ConfigDigest, nil
	}
	if len(manifest.Layers) > 200 {
		return "", errors.New("OCI layer count exceeded")
	}
	return s.importArchive(t, e, repo, i, p, manifest, configRaw, config.RootFS.DiffIDs, dest)
}
