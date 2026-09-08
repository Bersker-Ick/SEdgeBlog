package aiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/mcpadapter"
	"github.com/google/uuid"
)

const progressTool = "sedge_updates_operation_get"

type progressRecord struct {
	Origin           string    `json:"origin"`
	InstanceID       string    `json:"instanceId"`
	HostInstanceID   string    `json:"hostInstanceId,omitempty"`
	AgentPlanID      string    `json:"agentPlanId"`
	AgentOperationID string    `json:"agentOperationId"`
	HostOperationID  string    `json:"hostOperationId"`
	Capability       string    `json:"capability"`
	ExpiresAt        time.Time `json:"expiresAt"`
}

func (p *progressRecord) public() map[string]any {
	return map[string]any{"handle": p.HostOperationID, "hostOperationId": p.HostOperationID, "expiresAt": p.ExpiresAt}
}
func (c *Client) progressRecord() *progressRecord {
	c.progressMu.RLock()
	defer c.progressMu.RUnlock()
	if c.progress == nil {
		return nil
	}
	value := *c.progress
	return &value
}
func (c *Client) setProgress(value *progressRecord) {
	c.progressMu.Lock()
	defer c.progressMu.Unlock()
	c.progress = value
}
func (c *Client) progressPath(handle string) (string, error) {
	id, err := uuid.Parse(handle)
	if err != nil || id.String() != handle || c.progressDir == "" {
		return "", errors.New("invalid update progress handle")
	}
	return filepath.Join(c.progressDir, handle+".json"), nil
}
func (c *Client) SelectProgress(handle string) error {
	path, err := c.progressPath(handle)
	if info, e := os.Lstat(c.progressDir); e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0077 != 0 {
		return errors.New("update progress directory must be private and not a symlink")
	}
	if err != nil {
		return err
	}
	data, err := readPrivate(path)
	if err != nil {
		return errors.New("cannot read private update progress record")
	}
	var p progressRecord
	if json.Unmarshal(data, &p) != nil || p.HostOperationID != handle || p.Origin != c.base || p.InstanceID != c.instanceID || len(p.Capability) < 32 || strings.ContainsAny(p.Capability, " \t\r\n") || time.Now().After(p.ExpiresAt) || p.ExpiresAt.After(time.Now().Add(time.Hour+time.Minute)) {
		return errors.New("update progress handle is expired or belongs to another instance")
	}
	c.setProgress(&p)
	return nil
}
func (c *Client) saveProgress(p *progressRecord) error {
	if err := os.Mkdir(c.progressDir, 0700); err != nil && !os.IsExist(err) {
		return errors.New("cannot prepare private progress directory")
	}
	info, err := os.Lstat(c.progressDir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0077 != 0 {
		return errors.New("update progress directory must be private and not a symlink")
	}
	path, err := c.progressPath(p.HostOperationID)
	if err != nil {
		return err
	}
	// A grant cannot silently replace an existing handle. Retries load the original.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("cannot save private progress record; inspect existing handle before retrying")
	}
	raw, _ := json.Marshal(p)
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
		return errors.New("cannot persist update progress access")
	}
	if dir, e := os.Open(c.progressDir); e == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	c.setProgress(p)
	return nil
}

// prepareProgress is a CLI-internal request. Its credential never enters an MCP
// result or a model-visible argument; the server validates approval and reserves
// exactly one host operation for this plan before the core can stop.
func (c *Client) prepareProgress(ctx context.Context, input json.RawMessage) (*progressRecord, error) {
	var execute struct {
		PlanID      string `json:"planId"`
		Digest      string `json:"digest"`
		OperationID string `json:"operationId"`
	}
	if json.Unmarshal(input, &execute) != nil {
		return nil, errors.New("invalid plan execution input")
	}
	lookup, _ := json.Marshal(map[string]string{"id": execute.PlanID})
	raw, err := c.request(ctx, http.MethodPost, "/operations/plans.get", bytes.NewReader(lookup))
	if err != nil {
		return nil, err
	}
	var plan struct {
		ID        string    `json:"id"`
		Operation string    `json:"operation"`
		State     string    `json:"state"`
		Digest    string    `json:"digest"`
		ExpiresAt time.Time `json:"expiresAt"`
	}
	if json.Unmarshal(raw, &plan) != nil || plan.ID != execute.PlanID {
		return nil, errors.New("invalid plan response")
	}
	if plan.Operation != "updates.apply.plan" || plan.State == "executed" {
		return nil, nil
	}
	if plan.State != "approved" || plan.Digest != execute.Digest || time.Now().After(plan.ExpiresAt) {
		return nil, errors.New("update plan must have current owner approval before execution")
	}
	if current := c.progressRecord(); current != nil && current.AgentPlanID == execute.PlanID {
		if current.AgentOperationID != execute.OperationID || !time.Now().Before(current.ExpiresAt) {
			return nil, errors.New("retain the original operation ID and valid progress handle")
		}
		return current, nil
	}
	if c.progressDir == "" {
		return nil, errors.New("private progress storage is required before system installation")
	}
	raw, err = c.request(ctx, http.MethodPost, "/operations/updates.status", strings.NewReader("{}"))
	if err != nil {
		return nil, err
	}
	var status struct {
		Managed bool `json:"managed"`
		Enabled bool `json:"enabled"`
		Current struct {
			InstanceID string `json:"instanceId"`
		} `json:"current"`
	}
	if json.Unmarshal(raw, &status) != nil || !status.Managed || !status.Enabled || status.Current.InstanceID == "" {
		return nil, errors.New("managed update installation identity is unavailable")
	}
	request, _ := json.Marshal(map[string]string{"agentPlanId": execute.PlanID})
	raw, err = c.request(ctx, http.MethodPost, "/update-progress-grants", bytes.NewReader(request))
	if err != nil {
		return nil, err
	}
	var grant struct {
		Capability  string    `json:"capability"`
		OperationID string    `json:"operationId"`
		InstanceID  string    `json:"instanceId"`
		ExpiresAt   time.Time `json:"expiresAt"`
	}
	if json.Unmarshal(raw, &grant) != nil || grant.InstanceID != status.Current.InstanceID || len(grant.Capability) < 32 || strings.ContainsAny(grant.Capability, " \t\r\n") || !time.Now().Before(grant.ExpiresAt) || grant.ExpiresAt.After(time.Now().Add(time.Hour+time.Minute)) {
		return nil, errors.New("invalid update progress grant")
	}
	p := &progressRecord{Origin: c.base, InstanceID: c.instanceID, HostInstanceID: grant.InstanceID, AgentPlanID: execute.PlanID, AgentOperationID: execute.OperationID, HostOperationID: grant.OperationID, Capability: grant.Capability, ExpiresAt: grant.ExpiresAt}
	if err = c.saveProgress(p); err != nil {
		return nil, err
	}
	return p, nil
}
func (c *Client) Progress(ctx context.Context, id string) (json.RawMessage, error) {
	p := c.progressRecord()
	if p == nil || p.HostOperationID != id || p.Origin != c.base || p.InstanceID != c.instanceID || !time.Now().Before(p.ExpiresAt) {
		return nil, errors.New("no valid progress handle for this operation")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/api/update-progress/agent/operations/"+p.HostOperationID, nil)
	if err != nil {
		return nil, errors.New("invalid progress request")
	}
	req.Header.Set("Authorization", "Bearer "+p.Capability)
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return nil, errors.New("update progress is unavailable; retain the original operation and retry later")
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil || len(raw) > maxBody || res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, errors.New("update progress access was rejected or interrupted; reauthenticate after the core returns")
	}
	if bytes.Contains(raw, []byte(p.Capability)) || bytes.Contains(raw, []byte(c.token)) {
		return nil, errors.New("progress response contains credential material")
	}
	var operation struct {
		OperationID string `json:"operationId"`
	}
	if json.Unmarshal(raw, &operation) != nil || operation.OperationID != p.HostOperationID {
		return nil, errors.New("progress response does not match the reserved operation")
	}
	return raw, nil
}
func (c *Client) progressInput(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var args map[string]json.RawMessage
	if json.Unmarshal(input, &args) != nil || len(args) != 1 {
		return nil, errors.New("progress queries require only the original operationId")
	}
	var id string
	if json.Unmarshal(args["operationId"], &id) != nil {
		return nil, errors.New("invalid progress operationId")
	}
	return c.Progress(ctx, id)
}
func (c *Client) progressTools() []mcpadapter.Tool {
	p := c.progressRecord()
	if p == nil || !time.Now().Before(p.ExpiresAt) {
		return nil
	}
	return []mcpadapter.Tool{{Name: progressTool, Title: "读取本次更新进度", Description: "核心暂时不可用时，只读已授权的本次宿主更新记录。", ReadOnly: true, InputSchema: map[string]any{"type": "object", "properties": map[string]any{"operationId": map[string]any{"type": "string", "const": p.HostOperationID}}, "required": []string{"operationId"}, "additionalProperties": false}}}
}
func progressResult(raw json.RawMessage, p *progressRecord, operationID string, unknown bool) json.RawMessage {
	var result map[string]any
	if json.Unmarshal(raw, &result) != nil || result == nil {
		result = map[string]any{"result": raw}
	}
	result["updateProgress"] = p.public()
	if unknown {
		result["state"] = "unknown"
		result["operationId"] = operationID
		result["message"] = "核心暂时不可用，安装结果待查询。请按原宿主操作号读取更新进度。"
	}
	out, _ := json.Marshal(result)
	return out
}
