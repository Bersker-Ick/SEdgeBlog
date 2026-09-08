// Package updateprotocol defines the sole host IPC envelope. Payloads are validated
// against generated packages/contracts schemas at the core boundary.
package updateprotocol

import (
	"context"
	"encoding/json"
)

type UpdateScope struct {
	SourceIDs            []string `json:"sourceIds"`
	ReleaseKinds         []string `json:"releaseKinds"`
	Channels             []string `json:"channels"`
	MaxDownloadBytes     int64    `json:"maxDownloadBytes"`
	MaxProbeBytes        int64    `json:"maxProbeBytes"`
	AllowedRepairActions []string `json:"allowedRepairActions"`
}
type Actor struct {
	PermissionsVersion int64        `json:"permissionsVersion"`
	Operation          string       `json:"operation,omitempty"`
	UpdateScope        *UpdateScope `json:"updateScope,omitempty"`
	ID                 string       `json:"id"`
	SecurityVersion    int64        `json:"securityVersion"`
	GrantID            string       `json:"grantId,omitempty"`
	AgentOperationID   string       `json:"agentOperationId,omitempty"`
	AgentPlanID        string       `json:"agentPlanId,omitempty"`
}
type Request struct {
	InstanceID        string          `json:"instanceId"`
	InstallationEpoch string          `json:"installationEpoch"`
	RequestID         string          `json:"requestId"`
	Action            string          `json:"action"`
	Actor             Actor           `json:"actor"`
	Payload           json.RawMessage `json:"payload"`
	IssuedAt          string          `json:"issuedAt"`
	ExpiresAt         string          `json:"expiresAt"`
	Nonce             string          `json:"nonce"`
}
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

type Response struct {
	Data  json.RawMessage `json:"data,omitempty"`
	Error *Error          `json:"error,omitempty"`
}
type Caller interface {
	Call(context.Context, string, Actor, any) (json.RawMessage, error)
}
