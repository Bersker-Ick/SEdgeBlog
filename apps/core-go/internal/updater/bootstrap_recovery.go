package updater

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"time"
)

// The original stack has installer ownership, not managed-generation labels.
// Enable checked its exact project and image set before changing any service.
func (d *DockerRuntime) restoreBootstrap(ctx context.Context, images map[string]string) error {
	compose := []string{"compose", "--project-name", d.Registration.Project, "-f", filepath.Join(d.Registration.Root, "compose.json"), "-f", d.Registration.Resources}
	run := func(args ...string) error {
		_, err := d.command(ctx, append(append([]string{}, compose...), args...)...)
		return err
	}
	if err := run("stop", "--timeout", "45"); err != nil {
		return err
	}
	if err := run("up", "-d", "--force-recreate", "--no-build", "--pull", "never", "--no-deps", "controller"); err != nil {
		return err
	}
	original := Generation{Images: images, ConfigDirectory: filepath.Join(d.Registration.Root, "config")}
	if err := d.waitController(ctx, original); err != nil {
		return err
	}
	if err := run("up", "-d", "--force-recreate", "--no-build", "--pull", "never", "--no-deps", "core"); err != nil {
		return err
	}
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	origin, err := url.Parse(d.Registration.GatewayOrigin)
	if err != nil {
		return err
	}
	for {
		healthy := true
		checks := []struct{ path, key, value string }{{"/health", "status", "ok"}, {"/api/installation/status", "mode", "ready"}}
		for _, check := range checks {
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, d.Registration.CoreURL+check.path, nil)
			if err != nil {
				return err
			}
			request.Host = origin.Host
			response, err := client.Do(request)
			if err != nil {
				healthy = false
				break
			}
			raw, readErr := io.ReadAll(io.LimitReader(response.Body, 65537))
			response.Body.Close()
			var result map[string]any
			if readErr != nil || len(raw) > 65536 || response.StatusCode != http.StatusOK || json.Unmarshal(raw, &result) != nil || result[check.key] != check.value {
				healthy = false
				break
			}
		}
		if healthy {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("original core did not recover normal business service")
		case <-time.After(200 * time.Millisecond):
		}
	}
}
