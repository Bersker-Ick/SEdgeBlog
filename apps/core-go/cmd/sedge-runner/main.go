// sedge-runner is an execution controller, not a second business worker.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/runner"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/version"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	if len(os.Args) == 2 && os.Args[1] == "--describe" {
		return json.NewEncoder(os.Stdout).Encode(version.JSON())
	}
	configPath := flag.String("config", "", "resource YAML file")
	root := flag.String("state-dir", "", "absolute durable runner state directory")
	secrets := flag.String("tokens-file", "", "JSON object mapping instance IDs to bearer tokens")
	templatesFile := flag.String("templates-file", "", "JSON object mapping kinds to fixed image templates")
	disksFile := flag.String("disk-slots-file", "", "optional JSON array of pre-provisioned bounded filesystem slots")
	uploadPoliciesFile := flag.String("upload-policies-file", "", "operator JSON map of upload destination policies")
	uploadBridgeRoot := flag.String("upload-bridge-root", "", "controller Unix bridge root on shared Linux filesystem")
	uploadBridgeHostRoot := flag.String("upload-bridge-host-root", "", "same bridge root path visible to Docker daemon")
	listen := flag.String("listen", "127.0.0.1:4371", "loopback HTTP address or unix:/absolute/path")
	tlsCert := flag.String("tls-cert", "", "server certificate PEM; remote listening requires mTLS")
	tlsKey := flag.String("tls-key", "", "server private key PEM")
	clientCA := flag.String("client-ca", "", "CA PEM for required client certificates")
	clientBindings := flag.String("client-bindings-file", "", "JSON map instance ID to client certificate SPKI SHA256")
	scan := flag.Bool("scan-capability", false, "enable configured scan executor; site policy remains in core")
	check := flag.Bool("check", false, "resolve and validate resource config without executing tasks")
	flag.Parse()
	if *configPath == "" {
		return fmt.Errorf("--config is required")
	}
	data, err := os.ReadFile(*configPath)
	if err != nil {
		return err
	}
	env := resources.EnvironmentOverrides(os.Getenv)
	cfg, err := resources.Resolve(data, env, *scan)
	if err != nil {
		return err
	}
	if *check {
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"config": cfg, "resourceRevision": cfg.Revision()})
	}
	if *root == "" || *secrets == "" || *templatesFile == "" {
		return fmt.Errorf("--state-dir, --tokens-file and --templates-file are required")
	}
	tokens := map[string]string{}
	templates := map[string]runner.Template{}
	if err = readConfig(*secrets, &tokens); err != nil {
		return fmt.Errorf("invalid tokens file")
	}
	if len(tokens) == 0 {
		return fmt.Errorf("at least one instance token is required")
	}
	if err = readConfig(*templatesFile, &templates); err != nil {
		return fmt.Errorf("invalid templates file")
	}
	var disks []runner.DiskSlot
	if *disksFile != "" {
		if err = readConfig(*disksFile, &disks); err != nil {
			return fmt.Errorf("invalid disk slots file")
		}
	}
	policies := map[string]runner.UploadPolicy{}
	if *uploadPoliciesFile != "" {
		if err = readConfig(*uploadPoliciesFile, &policies); err != nil {
			return fmt.Errorf("invalid upload policies file")
		}
	}
	var tlsConfig *tls.Config
	bindings := map[string]string{}
	if *tlsCert != "" || *tlsKey != "" || *clientCA != "" || *clientBindings != "" {
		if *tlsCert == "" || *tlsKey == "" || *clientCA == "" || *clientBindings == "" {
			return fmt.Errorf("remote TLS requires server cert/key, client CA, and instance certificate bindings")
		}
		cert, e := tls.LoadX509KeyPair(*tlsCert, *tlsKey)
		if e != nil {
			return fmt.Errorf("invalid server TLS identity")
		}
		ca, e := os.ReadFile(*clientCA)
		if e != nil {
			return fmt.Errorf("client CA unreadable")
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(ca) {
			return fmt.Errorf("invalid client CA")
		}
		if e = readConfig(*clientBindings, &bindings); e != nil {
			return fmt.Errorf("invalid instance certificate bindings")
		}
		tlsConfig = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}
	}
	c, err := runner.Open(runner.Config{UploadPolicies: policies, UploadBridgeRoot: *uploadBridgeRoot, UploadBridgeHostRoot: *uploadBridgeHostRoot, Root: *root, Resources: cfg, Templates: templates, Tokens: tokens, ScanEnabled: *scan, DiskSlots: disks, RequireClientCertificate: tlsConfig != nil, ClientCertificateSPKI: bindings}, runner.DockerCLI{})
	if err != nil {
		return err
	}
	defer c.Close()
	var listener net.Listener
	if strings.HasPrefix(*listen, "unix:") {
		if tlsConfig != nil {
			return fmt.Errorf("use a TCP TLS listener for remote execution")
		}
		path := strings.TrimPrefix(*listen, "unix:")
		if !filepath.IsAbs(path) {
			return fmt.Errorf("Unix socket path must be absolute")
		}
		// runner.Open above holds the exclusive state lock until c.Close.
		listener, err = listenControllerUnix(path)
	} else {
		host, _, e := net.SplitHostPort(*listen)
		if e != nil {
			return e
		}
		ip := net.ParseIP(host)
		if tlsConfig == nil && (ip == nil || !ip.IsLoopback()) {
			return fmt.Errorf("HTTP listener must use a numeric loopback address; use Unix socket for Compose")
		}
		listener, err = net.Listen("tcp", *listen)
		if err == nil && tlsConfig != nil {
			listener = tls.NewListener(listener, tlsConfig)
		}
	}
	if err != nil {
		return err
	}
	defer listener.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	reloads := make(chan os.Signal, 1)
	signal.Notify(reloads, syscall.SIGHUP)
	defer signal.Stop(reloads)
	reloadDone := make(chan struct{})
	go func() {
		defer close(reloadDone)
		for {
			select {
			case <-ctx.Done():
				return
			case <-reloads:
				data, e := os.ReadFile(*configPath)
				if e == nil && len(data) > 1<<20 {
					e = fmt.Errorf("resource configuration too large")
				}
				var next resources.Config
				if e == nil {
					next, e = resources.Resolve(data, env, *scan)
				}
				if e == nil {
					e = c.ReloadResources(next)
				}
				event := map[string]string{"event": "resource_reloaded", "resourceRevision": c.ResourceRevision()}
				if e != nil {
					event["event"] = "resource_reload_rejected"
					event["code"] = "INVALID_RESOURCE_CONFIG"
					if public, ok := e.(interface{ ErrorCode() string }); ok {
						event["code"] = public.ErrorCode()
					}
				}
				_ = json.NewEncoder(os.Stderr).Encode(event)
			}
		}
	}()
	defer func() { stop(); <-reloadDone }()
	server := &http.Server{Handler: c.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 2 * time.Minute, WriteTimeout: 2 * time.Minute, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	workErr := make(chan error, 1)
	go func() { workErr <- c.Run(ctx) }()
	workDone := false
	select {
	case <-ctx.Done():
	case err = <-serveErr:
		if err != http.ErrServerClosed {
			stop()
		}
	case err = <-workErr:
		workDone = true
		stop()
	}
	stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdown)
	// Run owns task goroutines and must finish before the state lock is released.
	if !workDone {
		select {
		case e := <-workErr:
			if err == nil {
				err = e
			}
		case <-shutdown.Done():
			return fmt.Errorf("controller shutdown is pending; state remains locked until process exit")
		}
	}
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}
func readConfig(path string, out any) error {
	data, e := os.ReadFile(path)
	if e != nil {
		return e
	}
	if len(data) > 65536 {
		return fmt.Errorf("config too large")
	}
	return json.Unmarshal(data, out)
}
