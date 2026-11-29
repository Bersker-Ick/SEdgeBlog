package updater

import (
	"bufio"
	"context"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type UpdaterVersion struct {
	Version  string          `json:"version"`
	Binary   string          `json:"binary"`
	SHA256   string          `json:"sha256"`
	Previous *UpdaterVersion `json:"previous,omitempty"`
}

func (e *Engine) StageSelfUpdate(ctx context.Context, releaseID, platform string) (UpdaterVersion, error) {
	var result UpdaterVersion
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.active != "" || len(e.downloads) > 0 || e.pendingRecovery() {
		return result, fault("UPDATE_BUSY")
	}
	if !e.Profile.Enabled {
		return result, fault("SOURCE_DISABLED")
	}
	lock, err := e.Store.Lock()
	if err != nil {
		return result, err
	}
	defer lock.Close()
	cat, err := e.Feed.Check(ctx)
	if err != nil {
		return result, err
	}
	var release updatefeed.Release
	for _, r := range cat.Releases {
		if r.ID == releaseID && r.Kind == "updater" && !r.Revoked && contains(r.Platforms, platform) {
			release = r
		}
	}
	if release.ID == "" {
		return result, fault("UPDATE_INCOMPATIBLE")
	}
	e.cacheMu.Lock()
	defer e.cacheMu.Unlock()
	peak, err := cacheDownloadPeak(release, platform)
	if err != nil {
		return result, err
	}
	if err = e.ensureCacheSpace(e.Policy().MaxCacheBytes, peak, nil); err != nil {
		return result, err
	}
	selfStaging := filepath.Join(e.Store.root, "self-staging")
	if err = os.MkdirAll(selfStaging, 0700); err != nil {
		return result, err
	}
	dest, err := os.MkdirTemp(selfStaging, "download-")
	if err != nil {
		return result, err
	}
	defer os.RemoveAll(dest)
	var bundle updatefeed.Bundle
	if expected, ok := e.Feed.(interface {
		DownloadExpectedWithBudget(context.Context, string, string, string, int64) (updatefeed.Bundle, error)
	}); ok {
		bundle, err = expected.DownloadExpectedWithBudget(ctx, releaseID, release.ManifestDigest, dest, e.Policy().MaxDownloadBytes)
	} else {
		bundle, err = e.Feed.Download(ctx, releaseID, dest)
	}
	if err != nil {
		return result, err
	}
	name := "sedge-updater-" + strings.ReplaceAll(platform, "/", "-")
	source := bundle.Artifacts[name]
	if source == "" {
		return result, errors.New("signed updater binary absent")
	}
	var expected string
	for _, a := range release.Artifacts {
		if a.Name == name {
			expected = a.SHA256
		}
	}
	raw, err := os.ReadFile(source)
	if err != nil || expected == "" || digest(raw) != expected {
		return result, errors.New("updater binary digest mismatch")
	}
	key := "updater-versions/" + release.Version + "/sedge-updater"
	if err = e.Store.PutBytes(key, raw); err != nil {
		return result, err
	}
	binary, _ := e.Store.path(key)
	if err = os.Chmod(binary, 0700); err != nil {
		return result, err
	}
	probe, err := exec.CommandContext(ctx, binary, "self-test").Output()
	if err != nil || strings.TrimSpace(string(probe)) != release.Version {
		return result, errors.New("updater isolated self-test failed")
	}
	var previous UpdaterVersion
	if err = e.Store.Read("updater-active.json", &previous); err != nil {
		return result, err
	}
	result = UpdaterVersion{Version: release.Version, Binary: binary, SHA256: expected, Previous: &previous}
	return result, e.Store.Put("updater-pending.json", result)
}

// Supervise is the stable host process. It never replaces itself and requires
// the candidate to open both sockets and recover the journal before readiness.
func Supervise(ctx context.Context, store *Store, instance string) error {
	return SuperviseWithRegistry(ctx, store, instance, "/etc/sedge-updater")
}
func SuperviseWithRegistry(ctx context.Context, store *Store, instance, registry string) error {
	for {
		var active UpdaterVersion
		if err := store.Read("updater-active.json", &active); err != nil {
			return err
		}
		var pending UpdaterVersion
		if store.Read("updater-pending.json", &pending) == nil {
			active = pending
		}
		raw, err := os.ReadFile(active.Binary)
		if err != nil || digest(raw) != active.SHA256 {
			if active.Previous != nil {
				if err = supervisorFallback(store, active); err != nil {
					return err
				}
				continue
			}
			return errors.New("supervised binary identity invalid")
		}
		reader, writer, err := os.Pipe()
		if err != nil {
			return err
		}
		cmd := exec.Command(active.Binary, "serve", "--instance", instance, "--registry-dir", registry, "--ready-fd", "3")
		cmd.ExtraFiles = []*os.File{writer}
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err = cmd.Start(); err != nil {
			reader.Close()
			writer.Close()
			if active.Previous != nil {
				if err = supervisorFallback(store, active); err != nil {
					return err
				}
				continue
			}
			return err
		}
		writer.Close()
		ready := make(chan string, 1)
		go func() {
			line, _ := bufio.NewReader(reader).ReadString('\n')
			reader.Close()
			ready <- strings.TrimSpace(line)
		}()
		good := false
		select {
		case version := <-ready:
			good = version == active.Version
		case <-time.After(30 * time.Second):
		case <-ctx.Done():
		}
		if !good {
			cmd.Process.Signal(syscall.SIGTERM)
			stopped := make(chan error, 1)
			go func() { stopped <- cmd.Wait() }()
			select {
			case <-stopped:
			case <-time.After(10 * time.Second):
				cmd.Process.Kill()
				<-stopped
			}
			if active.Previous == nil {
				return errors.New("updater handshake failed")
			}
			if err = supervisorFallback(store, active); err != nil {
				return err
			}
			continue
		}
		if err = store.Put("updater-active.json", active); err != nil {
			return err
		}
		path, _ := store.path("updater-pending.json")
		if rmErr := os.Remove(path); rmErr != nil && !os.IsNotExist(rmErr) {
			slog.Warn("updater: failed to remove updater-pending.json", "error", rmErr)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-ctx.Done():
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(35 * time.Second):
				slog.Warn("updater: supervised child did not exit within grace period, sending SIGKILL")
				_ = cmd.Process.Kill()
				<-done
			}
			return ctx.Err()
		case err = <-done:
			if err != nil {
				return errors.New("updater process stopped unexpectedly")
			}
			return nil
		}
	}
}

func supervisorFallback(store *Store, active UpdaterVersion) error {
	if active.Previous == nil {
		return errors.New("updater fallback unavailable")
	}
	if err := store.Put("updater-active.json", *active.Previous); err != nil {
		return err
	}
	if err := store.Put("updater-last-failure.json", map[string]any{"version": active.Version, "at": time.Now().UTC(), "reason": "startup handshake failed"}); err != nil {
		return err
	}
	path, err := store.path("updater-pending.json")
	if err != nil {
		return err
	}
	if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
