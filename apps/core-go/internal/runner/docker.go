package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DockerCLI invokes a fixed binary without a shell. Requests cannot contribute
// commands, mounts, environment variables, capabilities, or entrypoint arguments.
type DockerCLI struct{ Binary string }

func (d DockerCLI) binary() string {
	if d.Binary != "" {
		return d.Binary
	}
	return "docker"
}
func (d DockerCLI) command(ctx context.Context, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, d.binary(), args...)
	c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	for _, k := range []string{"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG"} {
		if v := os.Getenv(k); v != "" {
			c.Env = append(c.Env, k+"="+v)
		}
	}
	return c
}
func DockerArguments(r Record) ([]string, error) {
	return dockerArguments(r, false)
}
func dockerArguments(r Record, warm bool) ([]string, error) {
	identityValid := r.Key == r.Request.Key() && r.Container == "sedge-v2-"+r.Key
	if warm {
		identityValid = digestPattern.MatchString(r.Key) && r.Container == "sedge-warm-"+r.Key && r.Request.Kind == "render"
	}
	if r.Request.Validate() != nil || !identityValid || !imagePattern.MatchString(r.Image) {
		return nil, fail(400, "INVALID_EXECUTION_TEMPLATE")
	}
	if r.Network != "none" {
		return nil, fail(400, "INVALID_EXECUTION_NETWORK")
	}
	l := r.Limits
	if (l.WorkStorage != "tmpfs" && l.WorkStorage != "disk") || l.Memory <= 0 || l.PIDs < 8 || l.CPU <= 0 || l.WorkBytes <= 0 || l.TempBytes <= 0 {
		return nil, fail(400, "INVALID_EXECUTION_LIMITS")
	}
	args := []string{"create", "--pull=never", "--name", r.Container, "--network", r.Network, "--user", "1000:1000", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit", strconv.FormatInt(l.PIDs, 10), "--memory", strconv.FormatInt(int64(l.Memory), 10), "--memory-swap", strconv.FormatInt(int64(l.Memory), 10), "--cpus", strconv.FormatFloat(l.CPU, 'f', 3, 64), "--ulimit", "nofile=256:256", "--tmpfs", fmt.Sprintf("/tmp:rw,nosuid,nodev,noexec,size=%d,mode=1777", l.TempBytes), "--log-driver=local", "--log-opt", fmt.Sprintf("max-size=%d", int64(l.MaxOutputBytes)*3+1024*1024), "--log-opt", "max-file=1", "--log-opt", "compress=false", "--log-opt", "mode=blocking", "-i"}
	if l.WorkStorage == "tmpfs" {
		args = append(args, "--tmpfs", fmt.Sprintf("/work:rw,nosuid,nodev,noexec,size=%d,nr_inodes=%d,mode=1777", l.WorkBytes, l.WorkInodes))
	} else {
		if !filepath.IsAbs(r.HostWorkPath) || filepath.Base(r.HostWorkPath) != r.Key || strings.ContainsAny(r.HostWorkPath, ",\n\r") {
			return nil, fail(400, "INVALID_DISK_WORK_PATH")
		}
		args = append(args, "--mount", "type=bind,src="+r.HostWorkPath+",dst=/work,bind-propagation=rprivate")
	}
	if r.Request.Kind == "upload" {
		if !filepath.IsAbs(r.UploadBridgeHostPath) || filepath.Base(r.UploadBridgeHostPath) != r.Key || strings.ContainsAny(r.UploadBridgeHostPath, ",\n\r") {
			return nil, fail(400, "INVALID_UPLOAD_BRIDGE_PATH")
		}
		args = append(args, "--mount", "type=bind,src="+r.UploadBridgeHostPath+",dst=/run/sedge-task,readonly,bind-propagation=rprivate")
	}
	args = append(args, "--env", "SEDGE_EXECUTOR_THREADS="+strconv.Itoa(l.Threads), "--env", "VIPS_CONCURRENCY="+strconv.Itoa(l.Threads))
	labels := Labels(r)
	if warm {
		labels["org.sedge.warm-slot"] = r.Key
		labels["org.sedge.executor-digest"] = r.Request.ExecutorDigest
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "--label", k+"="+labels[k])
	}
	return append(args, r.Image), nil
}
func (d DockerCLI) Create(ctx context.Context, r Record) error {
	args, e := DockerArguments(r)
	if e != nil {
		return e
	}
	cmd := d.command(ctx, args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if e = cmd.Run(); e != nil {
		return fail(503, "CONTAINER_CREATE_UNCONFIRMED")
	}
	return nil
}
func (d DockerCLI) Inspect(ctx context.Context, name string) (Container, error) {
	cmd := d.command(ctx, "inspect", "--type=container", "--format={{json .}}", name)
	var out bytes.Buffer
	cmd.Stdout = &boundedWriter{dst: &out, left: 1 << 20}
	cmd.Stderr = io.Discard
	if e := cmd.Run(); e != nil {
		// A failed inspect is not proof of absence (daemon may be unavailable).
		list := d.command(ctx, "container", "ls", "-a", "--filter=name=^/"+name+"$", "--format={{.Names}}")
		var names bytes.Buffer
		list.Stdout = &boundedWriter{dst: &names, left: 4096}
		list.Stderr = io.Discard
		if e = list.Run(); e != nil {
			return Container{}, fail(503, "DOCKER_UNAVAILABLE")
		}
		if len(bytes.TrimSpace(names.Bytes())) == 0 {
			return Container{Exists: false}, nil
		}
		return Container{}, fail(503, "CONTAINER_INSPECT_FAILED")
	}
	var v struct {
		Config struct{ Labels map[string]string }
		State  struct {
			Status     string
			ExitCode   int
			OOMKilled  bool
			StartedAt  time.Time
			FinishedAt time.Time
		}
	}
	if e := json.Unmarshal(out.Bytes(), &v); e != nil {
		return Container{}, fail(503, "INVALID_DOCKER_RESPONSE")
	}
	return Container{Exists: true, Status: v.State.Status, ExitCode: v.State.ExitCode, OOMKilled: v.State.OOMKilled, StartedAt: v.State.StartedAt, FinishedAt: v.State.FinishedAt, Labels: v.Config.Labels}, nil
}
func (d DockerCLI) Start(ctx context.Context, r Record, input io.Reader, output io.Writer) error {
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := d.command(child, "start", "--attach", "--interactive", r.Container)
	cmd.Stdin = input
	stdout := &boundedWriter{dst: output, left: int64(r.Limits.MaxOutputBytes) + 2048, cancel: cancel}
	stderr := &boundedWriter{dst: io.Discard, left: 65536, cancel: cancel}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	if stdout.exceeded || stderr.exceeded {
		return fail(422, "EXECUTOR_OUTPUT_LIMIT")
	}
	if err != nil {
		return fail(503, "CONTAINER_START_UNCONFIRMED")
	}
	return nil
}
func (d DockerCLI) Wait(ctx context.Context, name string) error {
	cmd := d.command(ctx, "wait", name)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return fail(503, "CONTAINER_WAIT_UNCONFIRMED")
	}
	return nil
}
func (d DockerCLI) Output(ctx context.Context, name string, dst io.Writer, limit int64) error {
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := d.command(child, "logs", name)
	w := &boundedWriter{dst: dst, left: limit, cancel: cancel}
	cmd.Stdout = w
	cmd.Stderr = &boundedWriter{dst: io.Discard, left: 65536, cancel: cancel}
	err := cmd.Run()
	if w.exceeded {
		return fail(422, "EXECUTOR_OUTPUT_LIMIT")
	}
	if err != nil {
		return fail(503, "CONTAINER_OUTPUT_UNAVAILABLE")
	}
	return nil
}
func (d DockerCLI) Remove(ctx context.Context, name string) error {
	cmd := d.command(ctx, "rm", "--force", name)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return fail(503, "CONTAINER_CLEANUP_UNCONFIRMED")
	}
	return nil
}

var errOutputLimit = errors.New("output limit")

type boundedWriter struct {
	mu       sync.Mutex
	dst      io.Writer
	left     int64
	exceeded bool
	cancel   context.CancelFunc
}

func (w *boundedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if int64(len(p)) > w.left {
		w.exceeded = true
		if w.cancel != nil {
			w.cancel()
		}
		return 0, errOutputLimit
	}
	n, e := w.dst.Write(p)
	w.left -= int64(n)
	if e != nil && w.cancel != nil {
		w.cancel()
	}
	return n, e
}
