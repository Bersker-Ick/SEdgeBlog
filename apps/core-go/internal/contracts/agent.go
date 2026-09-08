package contracts

import (
	_ "embed"
	"encoding/json"
)

//go:embed agent-catalog.generated.json
var agentCatalog []byte

type AgentOperation struct {
	Name        string         `json:"name"`
	ToolName    string         `json:"toolName"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Capability  string         `json:"capability"`
	SchemaName  string         `json:"schemaName"`
	ReadOnly    bool           `json:"readOnly"`
	Approval    string         `json:"approval"`
	InputSchema map[string]any `json:"inputSchema"`
}

func AgentOperations() []AgentOperation {
	var out []AgentOperation
	if err := json.Unmarshal(agentCatalog, &out); err != nil {
		panic(err)
	}
	return out
}
