// Package mcptest provides an actual MCP client for isolated integration tests.
// Callers supply their test transport; this package does not load credentials.
package mcptest

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func ConnectHTTP(ctx context.Context, endpoint string, client *http.Client) (*mcp.ClientSession, error) {
	c := mcp.NewClient(&mcp.Implementation{Name: "sedge-integration-client", Version: "1"}, nil)
	return c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: client}, nil)
}

// Call checks MCP execution status and returns structured business data.
func Call(ctx context.Context, session *mcp.ClientSession, name string, input any) (any, error) {
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: input})
	if err != nil {
		return nil, err
	}
	if result.IsError {
		return nil, fmt.Errorf("MCP operation %s returned an error: %v", name, result.Content)
	}
	if result.StructuredContent == nil {
		return nil, fmt.Errorf("MCP operation %s omitted structured content", name)
	}
	return result.StructuredContent, nil
}

// ConnectCommand starts an isolated CLI process over the actual stdio transport.
// Pass profile paths in args; credentials remain in the private files.
func ConnectCommand(ctx context.Context, command *exec.Cmd) (*mcp.ClientSession, error) {
	c := mcp.NewClient(&mcp.Implementation{Name: "sedge-stdio-integration-client", Version: "1"}, nil)
	return c.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
}
