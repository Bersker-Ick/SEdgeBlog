package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/version"
	"os"
	"os/signal"
	"syscall"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/imageprocess"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--describe" {
		data := version.JSON()
		data["processorVersion"] = imageprocess.ProcessorVersion()
		if json.NewEncoder(os.Stdout).Encode(data) != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(imageprocess.ProcessorVersion())
		return
	}
	if len(os.Args) != 1 {
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	options := imageprocess.RunOptions{WorkRoot: "/work", FFprobe: "/usr/bin/ffprobe", Clamscan: "/usr/bin/clamscan", ScanDatabase: "/var/lib/clamav"}
	if e := imageprocess.Run(ctx, os.Stdin, os.Stdout, options); e != nil {
		fmt.Fprintln(os.Stderr, "MEDIA_EXECUTOR_FAILED")
		os.Exit(1)
	}
}
