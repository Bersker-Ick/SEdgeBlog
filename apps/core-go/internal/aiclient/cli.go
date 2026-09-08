package aiclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/mcpadapter"
)

type noCloseWriter struct{ io.Writer }

func (noCloseWriter) Close() error { return nil }

// Run writes exactly one JSON document to stdout, or serves newline-delimited MCP.
// The caller maps returned errors to a nonzero process status.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("expected ai or mcp")
	}
	mode := args[0]
	args = args[1:]
	var config, profile, input, operationID, policyID, sessionID, mimeType, updateProgress string
	profile = "default"
	input = "-"
	positional := []string{}
	stdio := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--config", "--profile", "--input", "--operation-id", "--storage-policy", "--session", "--mime", "--update-progress":
			if i+1 >= len(args) {
				return fmt.Errorf("missing value for %s", a)
			}
			i++
			switch a {
			case "--update-progress":
				updateProgress = args[i]
			case "--config":
				config = args[i]
			case "--profile":
				profile = args[i]
			case "--input":
				input = args[i]
			case "--operation-id":
				operationID = args[i]
			case "--storage-policy":
				policyID = args[i]
			case "--session":
				sessionID = args[i]
			case "--mime":
				mimeType = args[i]
			}
		case "--json":
		case "--stdio":
			stdio = true
		case "--help", "-h":
			_, err := io.WriteString(stdout, "sedge ai --config <private.json> --profile <name> context|capabilities|call <operation> --input <file|->|operation get <id>\nsedge mcp --stdio --config <private.json> --profile <name> [--update-progress <handle>]\nsedge ai update-progress --config <private.json> --profile <name> --update-progress <handle>\n")
			return err
		default:
			positional = append(positional, a)
		}
	}
	if config == "" {
		return errors.New("--config is required; use an explicitly paired profile")
	}
	client, err := Load(config, profile)
	if err != nil {
		return err
	}
	if updateProgress != "" {
		if err = client.SelectProgress(updateProgress); err != nil {
			return err
		}
	}
	if mode == "mcp" {
		if !stdio || len(positional) != 0 {
			return errors.New("expected mcp --stdio")
		}
		reader, ok := stdin.(io.ReadCloser)
		if !ok {
			reader = io.NopCloser(stdin)
		}
		return mcpadapter.RunStdio(ctx, client, reader, noCloseWriter{stdout})
	}
	if mode != "ai" || len(positional) == 0 {
		return errors.New("expected an ai command")
	}
	var result any
	switch positional[0] {
	case "update-progress":
		if len(positional) != 1 || updateProgress == "" {
			return errors.New("expected update-progress --update-progress <handle>")
		}
		result, err = client.Progress(ctx, updateProgress)
	case "context":
		if len(positional) != 1 {
			return errors.New("unexpected context arguments")
		}
		result, err = client.Context(ctx)
	case "capabilities":
		if len(positional) != 1 {
			return errors.New("unexpected capabilities arguments")
		}
		result, err = client.Capabilities(ctx)
	case "call":
		if len(positional) != 2 {
			return errors.New("expected call <operation>")
		}
		var reader io.Reader = stdin
		if input != "-" {
			f, e := os.Open(input)
			if e != nil {
				return errors.New("cannot open input file")
			}
			defer f.Close()
			reader = f
		}
		raw, e := io.ReadAll(io.LimitReader(reader, (2<<20)+1))
		if e != nil {
			return errors.New("cannot read input")
		}
		result, err = client.Execute(ctx, positional[1], raw)
	case "upload":
		if len(positional) != 2 {
			return errors.New("expected upload <file> --operation-id <uuid>")
		}
		result, err = client.Upload(ctx, positional[1], operationID, policyID, sessionID, mimeType)
	case "operation":
		if len(positional) != 3 || positional[1] != "get" {
			return errors.New("expected operation get <id>")
		}
		result, err = client.Receipt(ctx, positional[2])
	default:
		return errors.New("unknown ai command; use --help")
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(map[string]any{"data": result})
}
