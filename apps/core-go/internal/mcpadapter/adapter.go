// Package mcpadapter exposes the authorized application catalog through MCP.
package mcpadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type Tool struct {
	Name, Title, Description          string
	InputSchema                       map[string]any
	ReadOnly, Destructive, Idempotent bool
}
type Backend interface {
	Tools(context.Context) ([]Tool, error)
	Call(context.Context, string, json.RawMessage) (any, error)
}

func newServer(ctx context.Context, b Backend) (*mcp.Server, error) {
	catalog, err := b.Tools(ctx)
	if err != nil {
		return nil, err
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "sedge", Version: "1.0.0"}, nil)
	for _, t := range catalog {
		s.AddTool(&mcp.Tool{Name: t.Name, Title: t.Title, Description: t.Description, InputSchema: t.InputSchema, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: t.ReadOnly, DestructiveHint: &t.Destructive, IdempotentHint: t.Idempotent}}, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			// Re-discover authorization for every call, including a long-lived stdio session.
			current, err := b.Tools(ctx)
			if err != nil {
				return nil, err
			}
			allowed := false
			var currentSchema map[string]any
			for _, entry := range current {
				if entry.Name == r.Params.Name {
					allowed = true
					currentSchema = entry.InputSchema
					break
				}
			}
			if !allowed {
				return nil, fmt.Errorf("operation unavailable")
			}
			if err := ValidateInput(currentSchema, r.Params.Arguments); err != nil {
				return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}, nil
			}
			value, err := b.Call(ctx, r.Params.Name, r.Params.Arguments)
			if err != nil {
				message := "操作未完成，请查询原操作回执或诊断摘要"
				var public interface {
					ErrorCode() string
					Error() string
				}
				if errors.As(err, &public) {
					message = public.Error()
				}
				return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}, nil
			}
			raw, err := json.Marshal(value)
			if err != nil {
				return nil, fmt.Errorf("result encoding failed")
			}
			if len(raw) > 4<<20 {
				return nil, fmt.Errorf("result exceeds output budget; use pagination")
			}
			return &mcp.CallToolResult{StructuredContent: map[string]any{"data": value}, Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}, nil
		})
	}
	s.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/list" {
				entries, err := b.Tools(ctx)
				if err != nil {
					return nil, err
				}
				result := &mcp.ListToolsResult{Cacheable: mcp.Cacheable{CacheScope: "private"}, Tools: []*mcp.Tool{}}
				for _, entry := range entries {
					result.Tools = append(result.Tools, &mcp.Tool{Name: entry.Name, Title: entry.Title, Description: entry.Description, InputSchema: entry.InputSchema, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: entry.ReadOnly, DestructiveHint: &entry.Destructive, IdempotentHint: entry.Idempotent}})
				}
				return result, nil
			}
			return next(ctx, method, req)
		}
	})
	return s, nil
}

func ValidateInput(schema map[string]any, input json.RawMessage) error {
	raw, err := json.Marshal(schema)
	if err != nil {
		return fmt.Errorf("invalid operation schema")
	}
	var parsed jsonschema.Schema
	if json.Unmarshal(raw, &parsed) != nil {
		return fmt.Errorf("invalid operation schema")
	}
	resolved, err := parsed.Resolve(nil)
	if err != nil {
		return fmt.Errorf("unresolvable operation schema")
	}
	var value any
	if len(input) > 2<<20 || json.Unmarshal(input, &value) != nil {
		return fmt.Errorf("invalid JSON input")
	}
	if err := resolved.Validate(value); err != nil {
		return fmt.Errorf("input does not match operation schema; inspect capabilities")
	}
	return nil
}

// NewHTTP builds a fresh stateless server for each authenticated request.
// No principal, catalog or session is shared with the next request.
func NewHTTP(b Backend) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, err := newServer(r.Context(), b)
		if err != nil {
			http.Error(w, "MCP catalog unavailable", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
		mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{Stateless: true}).ServeHTTP(w, r)
	})
}

func RunStdio(ctx context.Context, b Backend, input io.ReadCloser, output io.WriteCloser) error {
	s, err := newServer(ctx, b)
	if err != nil {
		return err
	}
	return s.Run(ctx, &mcp.IOTransport{Reader: input, Writer: output})
}
