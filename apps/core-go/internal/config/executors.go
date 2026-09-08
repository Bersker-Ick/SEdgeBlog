package config

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
)

type executorBinding struct {
	ExecutorDigest   string `json:"executorDigest"`
	ResourceRevision string `json:"resourceRevision"`
	MaxInputBytes    int64  `json:"maxInputBytes"`
	MaxOutputBytes   int64  `json:"maxOutputBytes"`
}
type executorConfiguration struct {
	Root        string `json:"root"`
	Connections []struct {
		URL         string                     `json:"url"`
		Socket      string                     `json:"socket"`
		TokenFile   string                     `json:"tokenFile"`
		Kinds       map[string]executorBinding `json:"kinds"`
		LegacyMedia map[string]executorBinding `json:"legacyMedia"`
		LegacyBuild map[string]executorBinding `json:"legacyBuild"`
	} `json:"connections"`
}

func readExecutorConfiguration() (*executorConfiguration, error) {
	path := os.Getenv("SEDGE_EXECUTORS_FILE")
	if path == "" {
		return nil, nil
	}
	file, e := os.Open(path)
	if e != nil {
		return nil, errors.New("executor configuration unavailable")
	}
	defer file.Close()
	var cfg executorConfiguration
	decoder := json.NewDecoder(io.LimitReader(file, 65537))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&cfg) != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid executor configuration")
	}
	return &cfg, nil
}
func validBinding(b executorBinding) bool {
	d, e := hex.DecodeString(b.ExecutorDigest)
	r, re := hex.DecodeString(b.ResourceRevision)
	return e == nil && re == nil && len(d) == 32 && len(r) == 32 && b.MaxInputBytes > 0 && b.MaxOutputBytes > 0
}

// Executor connections are explicit mounted configuration. Secrets are read
// only from files and never stored in task input, receipts, or log messages.
func LoadExecutors(ctx context.Context, db *database.Store) (*executor.Manager, error) {
	cfg, e := readExecutorConfiguration()
	if e != nil || cfg == nil {
		return nil, e
	}
	if cfg.Root == "" {
		cfg.Root = filepath.Join(filepath.Dir(db.Path), "executor-tasks")
	}
	root, e := filepath.Abs(cfg.Root)
	if e != nil {
		return nil, e
	}
	manager := &executor.Manager{DB: db, Root: root, Bindings: map[string]executor.TemplateBinding{}, HistoricalBuildRuntimes: map[string]executor.TemplateBinding{}, CurrentBuildRuntime: os.Getenv("SEDGE_THEME_RUNTIME_DIGEST")}
	instance, e := db.One(ctx, "SELECT instance_id FROM ops_settings WHERE id=1")
	if e != nil {
		return nil, e
	}
	if instance == nil {
		return nil, errors.New("instance identity unavailable")
	}
	for _, connection := range cfg.Connections {
		bytes, e := os.ReadFile(connection.TokenFile)
		if e != nil || len(bytes) > 4096 {
			return nil, errors.New("executor secret unavailable")
		}
		client, e := executor.New(executor.Options{URL: connection.URL, Socket: connection.Socket, InstanceID: instance.String("instance_id"), Token: strings.TrimSpace(string(bytes))})
		if e != nil {
			return nil, e
		}
		for kind, b := range connection.Kinds {
			if _, ok := manager.Bindings[kind]; ok {
				return nil, errors.New("duplicate executor kind binding")
			}
			if !validBinding(b) {
				return nil, errors.New("executor binding needs frozen digests and byte limits")
			}
			manager.Bindings[kind] = executor.TemplateBinding{Client: client, ExecutorDigest: b.ExecutorDigest, ResourceRevision: b.ResourceRevision, MaxInputBytes: b.MaxInputBytes, MaxOutputBytes: b.MaxOutputBytes}
		}
		if len(connection.LegacyBuild) > 16 {
			return nil, errors.New("too many historical build runtimes")
		}
		for runtime, b := range connection.LegacyBuild {
			current, ok := connection.Kinds["build"]
			runtimeBytes, err := hex.DecodeString(runtime)
			if !ok || err != nil || len(runtimeBytes) != 32 || runtime != strings.ToLower(runtime) || runtime == os.Getenv("SEDGE_THEME_RUNTIME_DIGEST") || !validBinding(b) || b.MaxInputBytes > current.MaxInputBytes || b.MaxOutputBytes > current.MaxOutputBytes {
				return nil, errors.New("invalid historical build binding")
			}
			if _, exists := manager.HistoricalBuildRuntimes[runtime]; exists {
				return nil, errors.New("duplicate historical build runtime")
			}
			manager.HistoricalBuildRuntimes[runtime] = executor.TemplateBinding{Client: client, ExecutorDigest: b.ExecutorDigest, ResourceRevision: b.ResourceRevision, MaxInputBytes: b.MaxInputBytes, MaxOutputBytes: b.MaxOutputBytes}
		}
	}
	if len(manager.Bindings) == 0 {
		return nil, errors.New("executor configuration has no kind bindings")
	}
	return manager, nil
}

// Upload policies are advertised by the authenticated controller and remain
// exact host:port allowlists; they never come from browser task input.
func LoadUploadPolicies(ctx context.Context, manager *executor.Manager) (map[string][]string, error) {
	out := map[string][]string{}
	if manager == nil {
		return out, nil
	}
	seen := map[*executor.Client]bool{}
	for _, binding := range manager.Bindings {
		if seen[binding.Client] {
			continue
		}
		seen[binding.Client] = true
		descriptor, e := binding.Client.Runtime(ctx)
		if e != nil {
			return nil, errors.New("executor runtime unavailable")
		}
		for _, p := range descriptor.UploadPolicies {
			hosts := append([]string{}, p.Hosts...)
			sort.Strings(hosts)
			if p.Ref == "" || len(hosts) == 0 {
				return nil, errors.New("invalid controller upload policy")
			}
			if prior, ok := out[p.Ref]; ok {
				if strings.Join(prior, "\n") != strings.Join(hosts, "\n") {
					return nil, errors.New("conflicting controller upload policy")
				}
			} else {
				out[p.Ref] = hosts
			}
		}
	}
	return out, nil
}

// Historical processors require an explicitly retained recipe on the same media controller.
func LoadLegacyMedia(ctx context.Context, manager *executor.Manager) (map[string]assets.Executor, error) {
	out := map[string]assets.Executor{}
	cfg, e := readExecutorConfiguration()
	if e != nil || cfg == nil {
		return out, e
	}
	for _, connection := range cfg.Connections {
		if len(connection.LegacyMedia) == 0 {
			continue
		}
		current, ok := connection.Kinds["media"]
		if !ok || manager == nil {
			return nil, errors.New("historical media requires a media connection")
		}
		binding, ok := manager.Bindings["media"]
		if !ok || binding.ExecutorDigest != current.ExecutorDigest {
			return nil, errors.New("historical media connection mismatch")
		}
		runtime, e := binding.Client.Runtime(ctx)
		if e != nil {
			return nil, errors.New("historical media runtime unavailable")
		}
		for version, b := range connection.LegacyMedia {
			if !strings.HasPrefix(version, "sharp-") || !validBinding(b) {
				return nil, errors.New("invalid historical media binding")
			}
			if _, exists := out[version]; exists {
				return nil, errors.New("duplicate historical media processor")
			}
			retained := false
			for _, template := range runtime.Executors {
				if template.Kind != "media" {
					continue
				}
				for _, old := range template.HistoricalExecutors {
					if old.ExecutorDigest == b.ExecutorDigest {
						retained = true
					}
				}
			}
			if !retained || !runtime.AcceptsResourceRevision(b.ResourceRevision) {
				return nil, errors.New("historical media recipe is not retained by controller")
			}
			out[version] = assets.FrozenMediaExecutor{Manager: manager, Binding: executor.TemplateBinding{Client: binding.Client, ExecutorDigest: b.ExecutorDigest, ResourceRevision: b.ResourceRevision, MaxInputBytes: b.MaxInputBytes, MaxOutputBytes: b.MaxOutputBytes}}
		}
	}
	return out, nil
}
