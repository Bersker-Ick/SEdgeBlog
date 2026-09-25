// Package updatefeed retrieves publisher-authenticated updates through bounded,
// explicitly registered transports. Source addresses never confer trust.
package updatefeed

import (
	"context"
	"crypto/x509"
	"net"
	"sync"
	"time"
)

type Endpoint struct {
	ID            string   `json:"id"`
	Kind          string   `json:"kind"`
	BaseURL       string   `json:"baseUrl"`
	Origins       []string `json:"redirectOrigins,omitempty"`
	CredentialRef string   `json:"credentialRef,omitempty"`
}
type ImageEndpoint struct {
	ID                 string              `json:"id"`
	RegistryOrigin     string              `json:"registryOrigin"`
	RepositoryMappings []RepositoryMapping `json:"repositoryMappings"`
	TokenOrigins       []string            `json:"tokenOrigins,omitempty"`
	CredentialRef      string              `json:"credentialRef,omitempty"`
}
type SourceProfile struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Revision    int64           `json:"revision"`
	Mode        string          `json:"mode"`
	PublisherID string          `json:"publisherId"`
	Enabled     bool            `json:"enabled"`
	Metadata    []Endpoint      `json:"metadata"`
	Artifacts   []Endpoint      `json:"artifacts"`
	Images      []ImageEndpoint `json:"images"`
	Policy      SourcePolicy    `json:"policy"`
}
type Artifact struct {
	Name             string `json:"name"`
	SHA256           string `json:"sha256"`
	Length           int64  `json:"length"`
	AssetID          string `json:"assetId"`
	SignatureSHA256  string `json:"signatureSha256"`
	SignatureLength  int64  `json:"signatureLength"`
	SignatureAssetID string `json:"signatureAssetId"`
	KeyID            string `json:"keyId"`
}
type Image struct {
	Role        string                   `json:"role"`
	Repository  string                   `json:"repository"`
	IndexDigest string                   `json:"indexDigest"`
	Platforms   map[string]ImagePlatform `json:"platforms"`
	Signature   Artifact                 `json:"signature"`
}
type ImagePlatform struct {
	ManifestDigest string `json:"manifestDigest"`
	ConfigDigest   string `json:"configDigest"`
	RuntimeDigest  string `json:"runtimeDigest"`
	ExecutorDigest string `json:"executorDigest"`
	DownloadBytes  int64  `json:"downloadBytes"`
	ExpandedBytes  int64  `json:"expandedBytes"`
}
type Release struct {
	Descriptor             Descriptor                `json:"-"`
	ID                     string                    `json:"releaseId"`
	Kind                   string                    `json:"kind"`
	Version                string                    `json:"version"`
	Channel                string                    `json:"channel"`
	PublisherID            string                    `json:"publisherId"`
	RepositoryID           string                    `json:"repositoryId"`
	ManifestDigest         string                    `json:"-"`
	Changes                []string                  `json:"changes"`
	Platforms              []string                  `json:"platforms"`
	FromVersions           []string                  `json:"fromVersions"`
	SchemaMin              int                       `json:"schemaMin"`
	SchemaMax              int                       `json:"schemaMax"`
	TargetSchema           int                       `json:"targetSchema"`
	Revoked                bool                      `json:"revoked"`
	Migration              bool                      `json:"migration"`
	RollbackCompatible     bool                      `json:"-"`
	MinUpdaterVersion      string                    `json:"minUpdaterVersion"`
	Artifacts              []Artifact                `json:"artifacts"`
	Images                 []Image                   `json:"images"`
	RuntimeDigest          string                    `json:"runtimeDigest"`
	ExecutorDigest         string                    `json:"executorDigest"`
	ThemeID                string                    `json:"themeId,omitempty"`
	PackageDigest          string                    `json:"packageDigest,omitempty"`
	SchemaVersion          int                       `json:"schemaVersion"`
	DatabaseMigration      MigrationSpec             `json:"databaseMigration"`
	ConfigurationMigration MigrationSpec             `json:"configurationMigration"`
	RollbackVersions       []string                  `json:"rollbackVersions"`
	RuntimeBindings        map[string]RuntimeBinding `json:"runtimeBindings"`
	Requirements           Requirements              `json:"requirements"`
}
type Catalog struct {
	PublisherID string    `json:"publisherId"`
	ObservedAt  time.Time `json:"observedAt"`
	Releases    []Release `json:"releases"`
}
type Bundle struct {
	DownloadedBytes int64
	Release         Release
	Directory       string
	Artifacts       map[string]string
	Images          map[string]string
}
type ProbePart struct {
	Available bool   `json:"available"`
	Bytes     int64  `json:"bytes"`
	Error     string `json:"error,omitempty"`
}
type ProbeResult struct {
	ProbeID         string    `json:"probeId"`
	ProfileRevision int64     `json:"profileRevision"`
	PublisherID     string    `json:"publisherId"`
	ObservedAt      time.Time `json:"observedAt"`
	ExpiresAt       time.Time `json:"expiresAt"`
	Metadata        ProbePart `json:"metadata"`
	Artifacts       ProbePart `json:"artifacts"`
	Images          ProbePart `json:"images"`
}

// Network rules are installed on the host, never accepted from source responses.
type NetworkRule struct {
	Origin string
	CIDRs  []string
}
type NetworkPolicy struct {
	Rules    []NetworkRule
	RootCAs  *x509.CertPool                                      `json:"-"`
	LookupIP func(context.Context, string) ([]net.IPAddr, error) `json:"-"`
}
type Credential struct {
	Origin        string
	Authorization string
}
type Config struct {
	cache        *responseCache
	TrustDir     string
	Root         []byte `json:"-"`
	PublisherID  string
	RepositoryID string
	Repository   string
	Profile      SourceProfile
	Network      NetworkPolicy
	Credentials  map[string]Credential
	Platform     string
	DockerBinary string
}
type KeyPolicy struct {
	PublisherID string                `json:"publisherId"`
	Keys        map[string]SigningKey `json:"keys"`
}
type SigningKey struct {
	PEM   string   `json:"pem"`
	Kinds []string `json:"kinds"`
}
type quarantineRecord struct {
	ProfileDigest string    `json:"profileDigest"`
	Category      string    `json:"category"`
	EndpointID    string    `json:"endpointId"`
	Reason        string    `json:"reason"`
	ObservedAt    time.Time `json:"observedAt"`
}

type quarantineDisk struct {
	Records []quarantineRecord `json:"records"`
}

type Service struct {
	mu                sync.Mutex
	cfg               Config
	catalog           Catalog
	keys              KeyPolicy
	quarantined       map[string]bool
	quarantineRecords map[string]quarantineRecord
	quarantineErr     error
}

type RepositoryMapping struct {
	Logical  string `json:"logical"`
	Physical string `json:"physical"`
}
type SourcePolicy struct {
	AllowGithubFallback bool  `json:"allowGithubFallback"`
	TimeoutSeconds      int   `json:"timeoutSeconds"`
	MaxDownloadBytes    int64 `json:"maxDownloadBytes"`
	MaxProbeBytes       int64 `json:"maxProbeBytes"`
}

type MigrationSpec struct {
	From            int    `json:"from"`
	To              int    `json:"to"`
	FromFingerprint string `json:"fromFingerprint"`
	ToFingerprint   string `json:"toFingerprint"`
}
type RuntimeBinding struct {
	HistoricalBuild bool   `json:"historicalBuild,omitempty"`
	ProtocolVersion string `json:"protocolVersion"`
	RuntimeDigest   string `json:"runtimeDigest"`
	ExecutorDigest  string `json:"executorDigest"`
	ThemeSDKVersion string `json:"themeSdkVersion"`
}
type Requirements struct {
	MinDockerVersion  string `json:"minDockerVersion"`
	MinComposeVersion string `json:"minComposeVersion"`
	MemoryBytes       int64  `json:"memoryBytes"`
	DiskBytes         int64  `json:"diskBytes"`
	Inodes            int64  `json:"inodes"`
}

type DescriptorCompatibility struct {
	FromVersions []string `json:"fromVersions"`
	MinUpdater   string   `json:"minUpdater"`
	MinInstaller string   `json:"minInstaller"`
	Platforms    []string `json:"platforms"`
	Maintenance  string   `json:"maintenance"`
}
type DescriptorSupport struct {
	EndsAt      string `json:"endsAt,omitempty"`
	Replacement string `json:"replacement,omitempty"`
}
