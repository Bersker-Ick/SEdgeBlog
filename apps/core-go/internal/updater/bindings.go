package updater

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func (d *DockerRuntime) candidateConfig(ctx context.Context, g *Generation, b updatefeed.Bundle, document map[string]any, sourceConfig string) error {
	configDir := filepath.Join(d.Store.root, "generations", g.Generation, "config")
	if sourceConfig == "" {
		sourceConfig = filepath.Join(d.Registration.Root, "config")
	}
	g.ConfigDirectory = configDir
	if err := copyTree(sourceConfig, configDir, nil); err != nil {
		return err
	}
	taskRoles := map[string]string{"build": "executor", "render": "executor", "media": "media", "inspect": "media", "upload": "upload"}
	digests := map[string]string{}
	for _, image := range b.Release.Images {
		p, ok := image.Platforms[g.Platform]
		if !ok {
			return errors.New("image platform binding missing")
		}
		if p.ExecutorDigest != "" {
			digests[image.Role] = p.ExecutorDigest
		}
	}
	var templates map[string]map[string]any
	raw, err := os.ReadFile(filepath.Join(configDir, "templates.json"))
	if err != nil || json.Unmarshal(raw, &templates) != nil {
		return errors.New("runner template baseline missing")
	}
	oldRuntime := g.RuntimeDigest
	if oldRuntime == "" {
		if services, ok := document["services"].(map[string]any); ok {
			if core, ok := services["core"].(map[string]any); ok {
				if env, ok := core["environment"].(map[string]any); ok {
					oldRuntime, _ = env["SEDGE_THEME_RUNTIME_DIGEST"].(string)
				}
			}
		}
	}
	oldBuildDigest, _ := templates["build"]["executorDigest"].(string)
	newRuntime := b.Release.RuntimeBindings[g.Platform].RuntimeDigest
	for kind, role := range taskRoles {
		if templates[kind] == nil || digests[role] == "" {
			return errors.New("frozen executor binding missing")
		}
		if kind == "media" || kind == "build" {
			previousDigest, _ := templates[kind]["executorDigest"].(string)
			previousImage, _ := templates[kind]["image"].(string)
			historical, _ := templates[kind]["historicalExecutors"].([]any)
			retained := []any{}
			seen := map[string]bool{digests[role]: true}
			for _, entry := range historical {
				item, ok := entry.(map[string]any)
				if !ok {
					return errors.New("historical runtime binding invalid")
				}
				d, _ := item["executorDigest"].(string)
				if d != "" && !seen[d] {
					retained = append(retained, item)
					seen[d] = true
				}
			}
			if previousDigest != "" && !seen[previousDigest] {
				retained = append(retained, map[string]any{"executorDigest": previousDigest, "image": previousImage})
			}
			if len(retained) > 16 {
				return errors.New("historical runtime retention requires operator review")
			}
			if len(retained) > 0 {
				templates[kind]["historicalExecutors"] = retained
			} else {
				delete(templates[kind], "historicalExecutors")
			}
		}
		templates[kind]["image"] = b.Images[role]
		templates[kind]["executorDigest"] = digests[role]
	}
	raw, _ = json.Marshal(templates)
	if err = d.Store.PutBytes("generations/"+g.Generation+"/config/templates.json", raw); err != nil {
		return err
	}
	var executors map[string]any
	raw, err = os.ReadFile(filepath.Join(configDir, "executors.json"))
	if err != nil || json.Unmarshal(raw, &executors) != nil {
		return errors.New("executor baseline missing")
	}
	connections, ok := executors["connections"].([]any)
	if !ok {
		return errors.New("executor connection missing")
	}
	for _, value := range connections {
		connection := value.(map[string]any)
		kinds := connection["kinds"].(map[string]any)
		if oldRuntime != "" && oldRuntime != newRuntime {
			if len(oldRuntime) != 64 || oldBuildDigest == "" {
				return errors.New("previous builder runtime is not pinned")
			}
			legacy, ok := connection["legacyBuild"].(map[string]any)
			if !ok {
				legacy = map[string]any{}
			}
			if existing, ok := legacy[oldRuntime].(map[string]any); ok {
				if existing["executorDigest"] != oldBuildDigest {
					return errors.New("historical runtime maps to a different builder")
				}
			} else {
				old, ok := kinds["build"].(map[string]any)
				if !ok {
					return errors.New("previous build binding missing")
				}
				binding := map[string]any{}
				for key, value := range old {
					binding[key] = value
				}
				legacy[oldRuntime] = binding
			}
			if len(legacy) > 16 {
				return errors.New("historical builder retention requires operator review")
			}
			connection["legacyBuild"] = legacy
		}
		if legacy, ok := connection["legacyBuild"].(map[string]any); ok {
			delete(legacy, newRuntime)
			current, ok := kinds["build"].(map[string]any)
			if !ok {
				return errors.New("current build limits missing")
			}
			for _, value := range legacy {
				old, ok := value.(map[string]any)
				if !ok {
					return errors.New("historical build binding malformed")
				}
				for _, key := range []string{"maxInputBytes", "maxOutputBytes"} {
					oldLimit, oldOK := old[key].(float64)
					newLimit, newOK := current[key].(float64)
					if !oldOK || !newOK || oldLimit <= 0 || newLimit <= 0 {
						return errors.New("historical build limits invalid")
					}
					if oldLimit > newLimit {
						old[key] = newLimit
					}
				}
			}
		}
		for kind, role := range taskRoles {
			if binding, ok := kinds[kind].(map[string]any); ok {
				binding["executorDigest"] = digests[role]
			}
		}
	}
	history := map[string]bool{}
	for _, value := range connections {
		connection := value.(map[string]any)
		if legacy, ok := connection["legacyBuild"].(map[string]any); ok {
			for runtime := range legacy {
				history[runtime] = true
			}
		}
	}
	g.HistoricalBuildRuntimes = []string{}
	for runtime := range history {
		g.HistoricalBuildRuntimes = append(g.HistoricalBuildRuntimes, runtime)
	}
	sort.Strings(g.HistoricalBuildRuntimes)
	raw, _ = json.Marshal(executors)
	if err = d.Store.PutBytes("generations/"+g.Generation+"/config/executors.json", raw); err != nil {
		return err
	}
	// The executable reports its embedded runtime under an isolated network. A
	// signed declaration is necessary but is not used as the probe's result.
	output, err := d.command(ctx, "run", "--rm", "--network=none", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--read-only", "--tmpfs=/tmp:rw,nosuid,nodev,noexec,size=64m", b.Images["executor"], "--describe")
	if err != nil {
		return err
	}
	var descriptor struct {
		RuntimeDigest string `json:"runtimeDigest"`
	}
	if json.Unmarshal(output, &descriptor) != nil || descriptor.RuntimeDigest == "" || descriptor.RuntimeDigest != b.Release.RuntimeBindings[g.Platform].RuntimeDigest {
		return errors.New("executor runtime probe mismatch")
	}
	g.RuntimeDigest = descriptor.RuntimeDigest
	media, err := d.command(ctx, "run", "--rm", "--network=none", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--read-only", "--tmpfs=/tmp:rw,nosuid,nodev,noexec,size=64m", b.Images["media"], "--version")
	if err != nil || strings.TrimSpace(string(media)) == "" {
		return errors.New("media runtime probe failed")
	}
	services := document["services"].(map[string]any)
	for name, value := range services {
		service := value.(map[string]any)
		volumes := service["volumes"].([]any)
		for _, v := range volumes {
			m, ok := v.(map[string]any)
			if !ok {
				continue
			}
			source, ok := m["source"].(string)
			if ok && (source == sourceConfig || strings.HasPrefix(source, sourceConfig+"/")) {
				rel, _ := filepath.Rel(sourceConfig, source)
				m["source"] = filepath.Join(configDir, rel)
			}
		}
		if name == "core" {
			env := service["environment"].(map[string]any)
			env["SEDGE_THEME_RUNTIME_DIGEST"] = descriptor.RuntimeDigest
			env["SEDGE_IMAGE_PROCESSOR_VERSION"] = strings.TrimSpace(string(media))
			env["SEDGE_RELEASE_VERSION"] = b.Release.Version

			if _, ok := service["env_file"]; ok {
				service["env_file"] = []string{filepath.Join(configDir, "provider.env")}
			}
		}
	}
	return filepath.WalkDir(configDir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chown(path, 1000, 1000)
	})
}
func (d *DockerRuntime) verifyRunning(ctx context.Context, g Generation) error {
	ids, err := d.owned(ctx)
	if err != nil {
		return err
	}
	running := 0
	for _, id := range ids {
		raw, err := d.command(ctx, "inspect", id)
		if err != nil {
			return err
		}
		var records []struct {
			Image  string
			Config struct{ Labels map[string]string }
			State  struct{ Running bool }
			Mounts []struct{ Source, Destination string }
		}
		if json.Unmarshal(raw, &records) != nil || len(records) != 1 {
			return errors.New("container inspection failed")
		}
		r := records[0]
		if !r.State.Running {
			continue
		}
		running++
		role := r.Config.Labels["com.docker.compose.service"]
		if role == "controller" {
			role = "runner"
		}
		if r.Config.Labels["io.sedge.generation"] != g.Generation || g.Images[role] != r.Image {
			return errors.New("mixed deployment generation")
		}
		if role == "core" {
			found := false
			for _, m := range r.Mounts {
				if m.Destination == "/database" && m.Source == filepath.Dir(g.Database) {
					found = true
				}
			}
			if !found {
				return errors.New("active database generation mismatch")
			}
		}
	}
	if running == 0 {
		return nil
	}
	if running != 2 {
		return errors.New("incomplete running deployment")
	}
	v, err := d.core(ctx, "probe", updateprotocol.Actor{}, nil)
	if err != nil {
		return err
	}
	if v["generation"] != g.Generation || g.SchemaFingerprint != "" && v["schemaFingerprint"] != g.SchemaFingerprint {
		return errors.New("core generation probe mismatch")
	}
	return verifyPublishedRuntime(g, v)
}
func (d *DockerRuntime) stopWarm(ctx context.Context) error {
	if d.Registration.ExecutionInstanceID == "" {
		return errors.New("execution ownership missing")
	}
	raw, err := d.command(ctx, "ps", "-q", "--filter", "label=org.sedge.instance="+d.Registration.ExecutionInstanceID)
	if err != nil {
		return err
	}
	for _, id := range strings.Fields(string(raw)) {
		data, err := d.command(ctx, "inspect", id)
		if err != nil {
			return err
		}
		var rows []struct {
			Config struct{ Labels map[string]string }
		}
		if json.Unmarshal(data, &rows) != nil || len(rows) != 1 {
			return errors.New("executor ownership unverifiable")
		}
		labels := rows[0].Config.Labels
		if labels["org.sedge.instance"] != d.Registration.ExecutionInstanceID || labels["org.sedge.warm-slot"] == "" {
			return errors.New("active executor must reconcile before stop")
		}
		if _, err = d.command(ctx, "stop", "--time", "30", id); err != nil {
			return err
		}
	}
	return nil
}

func verifyPublishedRuntime(g Generation, identity map[string]any) error {
	published, _ := identity["publishedThemeRuntime"].(string)
	current, _ := identity["runtimeDigest"].(string)
	if g.PublishedThemeRuntime != "" && published != g.PublishedThemeRuntime {
		return errors.New("published theme runtime changed during candidate switch")
	}
	if published == "" {
		return nil
	}
	if current == "" || g.RuntimeDigest != "" && current != g.RuntimeDigest {
		return errors.New("candidate runtime identity mismatch")
	}
	if published == current {
		return nil
	}
	history, _ := identity["historicalBuildRuntimes"].([]any)
	for _, value := range history {
		if runtime, ok := value.(string); ok && runtime == published {
			return nil
		}
	}
	return errors.New("published theme runtime is not retained by candidate")
}
