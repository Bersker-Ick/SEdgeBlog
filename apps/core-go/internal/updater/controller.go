package updater

import (
	"context"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (d *DockerRuntime) waitController(ctx context.Context, g Generation) error {
	config := g.ConfigDirectory
	if config == "" {
		config = filepath.Join(d.Registration.Root, "config")
	}
	token, err := os.ReadFile(filepath.Join(config, "core-token.txt"))
	if err != nil {
		return errors.New("controller credential unavailable")
	}
	client, err := executor.New(executor.Options{URL: "http://localhost", Socket: filepath.Join(d.Registration.Root, "runner-socket", "controller.sock"), InstanceID: d.Registration.ExecutionInstanceID, Token: strings.TrimSpace(string(token))})
	clear(token)
	if err != nil {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	for {
		probe, finish := context.WithTimeout(wait, 2*time.Second)
		runtime, err := client.Runtime(probe)
		finish()
		if err == nil && runtime.SchemaVersion == 2 && (g.ResourceRevision == "" || runtime.ResourceRevision == g.ResourceRevision) {
			valid := true
			for kind, role := range map[string]string{"build": "executor", "render": "executor", "media": "media", "inspect": "media", "upload": "upload"} {
				found := false
				for _, binding := range runtime.Executors {
					if binding.Kind == kind && binding.Image == g.Images[role] {
						found = true
					}
				}
				if !found {
					valid = false
				}
			}
			if valid {
				return nil
			}
		}
		select {
		case <-wait.Done():
			return errors.New("new controller did not advertise the complete fixed runtime")
		case <-time.After(100 * time.Millisecond):
		}
	}
}
