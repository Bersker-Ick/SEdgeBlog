package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"regexp"
	"strings"
)

var warmCodePattern = regexp.MustCompile(`^WARM_[A-Z_]{1,80}$`)

func (d DockerCLI) CreateWarm(ctx context.Context, w WarmRecord) error {
	r := Record{Key: w.ID, Container: w.Container, Image: w.Image, Network: "none", Limits: w.Limits, HostWorkPath: w.HostWorkPath, DiskSlot: w.DiskSlot, Request: Request{SchemaVersion: 2, InstanceID: w.InstanceID, ExecutionEpoch: "warm", JobID: "slot", Attempt: 1, Fence: 1, Kind: "render", InputDigest: strings.Repeat("0", 64), ExecutorDigest: w.ExecutorDigest, ResourceRevision: w.ResourceRevision}}
	args, err := dockerArguments(r, true)
	if err != nil {
		return err
	}
	args = append(args[:len(args)-1], "--env", "SEDGE_EXECUTOR_MODE=warm", w.Image)
	cmd := d.command(ctx, args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err = cmd.Run(); err != nil {
		return fail(503, "WARM_CREATE_UNCONFIRMED")
	}
	cmd = d.command(ctx, "start", w.Container)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err = cmd.Run(); err != nil {
		return fail(503, "WARM_START_UNCONFIRMED")
	}
	return nil
}
func (d DockerCLI) WarmAction(parent context.Context, w WarmRecord, action, key, digest string, input io.Reader, output io.Writer) error {
	if w.Kind != "render" || w.Container != "sedge-warm-"+w.ID || !digestPattern.MatchString(w.ID) {
		return fail(400, "INVALID_WARM_SLOT")
	}
	if action != "health" && action != "execute" && action != "output" && action != "acknowledge" {
		return fail(400, "INVALID_WARM_ACTION")
	}
	if action != "health" && (!digestPattern.MatchString(key) || !digestPattern.MatchString(digest)) {
		return fail(400, "INVALID_WARM_JOB")
	}
	metadata, _ := json.Marshal(map[string]string{"action": action, "executionKey": key, "inputDigest": digest})
	metadata = append(metadata, '\n')
	if input == nil {
		input = bytes.NewReader(nil)
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	cmd := d.command(ctx, "exec", "-i", w.Container, "node", "--import", "tsx", "tools/executor-warm-bridge.ts")
	cmd.Stdin = io.MultiReader(bytes.NewReader(metadata), input)
	limit := int64(8192)
	if action == "execute" || action == "output" {
		limit = int64(w.Limits.MaxOutputBytes) + 2048
	}
	stdout := &boundedWriter{dst: output, left: limit, cancel: cancel}
	var errorBytes bytes.Buffer
	stderr := &boundedWriter{dst: &errorBytes, left: 4096, cancel: cancel}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	if stdout.exceeded || stderr.exceeded {
		return fail(422, "WARM_OUTPUT_LIMIT")
	}
	if err != nil {
		var response struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(bytes.TrimSpace(errorBytes.Bytes()), &response) == nil && warmCodePattern.MatchString(response.Error.Code) {
			return fail(422, response.Error.Code)
		}
		return fail(503, "WARM_RESPONSE_UNCONFIRMED")
	}
	return nil
}
