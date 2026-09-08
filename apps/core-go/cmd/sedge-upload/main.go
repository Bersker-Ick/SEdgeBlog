package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/uploadtask"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/version"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--describe" {
		if json.NewEncoder(os.Stdout).Encode(version.JSON()) != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) != 1 {
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	if e := uploadtask.Run(ctx, os.Stdin, os.Stdout, uploadtask.Options{WorkRoot: "/work", Bridge: uploadtask.Bridge{Socket: "/run/sedge-task/bridge.sock"}}); e != nil {
		fmt.Fprintln(os.Stderr, "UPLOAD_EXECUTOR_FAILED")
		os.Exit(1)
	}
}
