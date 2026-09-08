package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/installation"
	"golang.org/x/sys/unix"
)

func consoleFallback(key, value string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return value
}

func consoleCommand(args []string) error {
	flags := flag.NewFlagSet("console", flag.ContinueOnError)
	stateDir := flags.String("state-dir", ".local/installation", "私有安装配置目录")
	listen := flags.String("listen", "127.0.0.1:3000", "浏览器访问监听地址")
	origin := flags.String("origin", "http://localhost:3000", "精确管理来源；公网使用HTTPS")
	upstream := flags.String("upstream", "127.0.0.1:3001", "仅回环监听的内部核心地址")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected console arguments")
	}
	store, err := installation.OpenStore(*stateDir)
	if err != nil {
		return err
	}
	lockPath := filepath.Join(store.Root, ".console.lock")
	fd, err := unix.Open(lockPath, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return errors.New("控制台目录无法加锁")
	}
	lock := os.NewFile(uintptr(fd), lockPath)
	defer lock.Close()
	info, err := lock.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB) != nil {
		return errors.New("已有控制台使用此安装目录，或锁文件权限不正确")
	}
	defer unix.Flock(fd, unix.LOCK_UN)
	program, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	db := consoleFallback("SEDGE_DB", ".local/data/blog.sqlite")
	console, err := installation.NewConsole(ctx, installation.ConsoleOptions{StateDir: store.Root, Origin: *origin, Upstream: *upstream, DBPath: db, DataDir: consoleFallback("SEDGE_DATA_DIR", filepath.Dir(db)), Program: []string{program}, Environment: os.Environ()})
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return errors.New("控制台端口无法监听")
	}
	server := &http.Server{Handler: console, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32768}
	workerDone := make(chan struct{})
	go func() { defer close(workerDone); console.Run(ctx) }()
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"event": "console_listening", "address": listener.Addr().String(), "origin": *origin, "setupTokenFile": filepath.Join(store.Root, "setup-token.json")})
	select {
	case err := <-done:
		stop()
		<-workerDone
		if !errors.Is(err, http.ErrServerClosed) {
			return errors.New("控制台服务意外停止")
		}
	case <-ctx.Done():
		// The child receives SIGTERM and releases the database lock before the
		// console exits. Restarting the container cannot create a second writer.
		shutdown, cancel := context.WithTimeout(context.Background(), 55*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
		<-workerDone
	}
	return nil
}

func consoleTokenCommand(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("console-token", flag.ContinueOnError)
	root := flags.String("state-dir", ".local/installation", "私有安装配置目录")
	purpose := flags.String("purpose", "recovery", "setup 或 recovery")
	ttl := flags.Duration("ttl", 15*time.Minute, "恢复凭证最长30分钟，安装凭证最长24小时")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected console-token arguments")
	}
	path, err := installation.IssueToken(*root, *purpose, *ttl)
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(map[string]any{"tokenFile": path, "purpose": *purpose, "expiresInSeconds": int(ttl.Seconds())})
}
