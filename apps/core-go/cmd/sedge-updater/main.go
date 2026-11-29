package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updater"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type configuration struct {
	Registration           updater.Registration `json:"registration"`
	Feed                   updatefeed.Config    `json:"feed"`
	NetworkCAFile          string               `json:"networkCAFile,omitempty"`
	RootFile               string               `json:"rootFile"`
	ReadOnlyCredentialFile string               `json:"readOnlyCredentialFile"`
	ReadOnlySocket         string               `json:"readOnlySocket"`
	ProgressGID            int                  `json:"progressGid"`
	GatewayListen          string               `json:"gatewayListen"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "更新器操作未完成：", err)
		os.Exit(1)
	}
}
func run() error {
	if len(os.Args) < 2 {
		return errors.New("需要 serve/gateway/inspect/check/plan/download/apply/status/enable/self-test")
	}
	command := os.Args[1]
	if command == "self-test" {
		fmt.Println(updater.Version)
		return nil
	}
	flags := flag.NewFlagSet("sedge-updater", flag.ContinueOnError)
	instance := flags.String("instance", "", "registered installation ID")
	registryDir := flags.String("registry-dir", "/etc/sedge-updater", "host registration directory")
	root := flags.String("root", "", "installer root for local enable only")
	release := flags.String("release", "", "trusted release ID")
	input := flags.String("input", "", "private JSON request file")
	recoveryTokenFile := flags.String("recovery-token-file", "", "private local recovery credential file")
	readyFD := flags.Int("ready-fd", 0, "supervisor readiness pipe")
	if err := flags.Parse(os.Args[2:]); err != nil {
		return err
	}
	if *instance == "" || strings.ContainsAny(*instance, "/\\.") {
		return errors.New("必须选择已登记实例")
	}
	configPath := filepath.Join(*registryDir, "instances", *instance+".json")
	if command == "gateway" {
		configPath = filepath.Join(*registryDir, "gateways", *instance+".json")
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return err
	}
	var cfg configuration
	if err = json.Unmarshal(raw, &cfg); err != nil {
		return err
	}
	if command == "gateway" {
		caller := updater.NewClient(cfg.ReadOnlySocket, cfg.ReadOnlyCredentialFile, cfg.Registration.InstanceID, cfg.Registration.Epoch)
		caller.EpochFile = cfg.Registration.GatewayEpochFile
		if caller.EpochFile == "" {
			caller.EpochFile = cfg.ReadOnlyCredentialFile + ".epoch"
		}
		host, _, err := net.SplitHostPort(cfg.GatewayListen)
		if err != nil || host != "127.0.0.1" {
			return errors.New("gateway requires loopback")
		}
		server := &http.Server{
			Addr:              cfg.GatewayListen,
			Handler:           &updater.Gateway{Caller: caller, Origin: cfg.Registration.GatewayOrigin, Secure: strings.HasPrefix(cfg.Registration.GatewayOrigin, "https://")},
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       60 * time.Second,
			MaxHeaderBytes:    16 << 10,
		}
		sigCtx, stopSig := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stopSig()
		errCh := make(chan error, 1)
		go func() {
			errCh <- server.ListenAndServe()
		}()
		select {
		case err := <-errCh:
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		case <-sigCtx.Done():
			shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := server.Shutdown(shutdown); err != nil {
				_ = server.Close()
				return err
			}
			return nil
		}
	}
	cfg.Feed.Root, err = os.ReadFile(cfg.RootFile)
	if err != nil {
		return err
	}
	if cfg.NetworkCAFile != "" {
		pem, err := os.ReadFile(cfg.NetworkCAFile)
		if err != nil {
			return err
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return errors.New("registered network CA invalid")
		}
		cfg.Feed.Network.RootCAs = pool
	}
	feed, err := updatefeed.New(cfg.Feed)
	if err != nil {
		return err
	}
	ctx := context.Background()
	if command == "enable" {
		reg, err := updater.Enable(ctx, *root, *release, feed)
		if err != nil {
			return err
		}
		cfg.Registration = reg
		cfg.Registration.GatewayEpochFile = cfg.ReadOnlyCredentialFile + ".epoch"
		if err = updater.WriteGatewayEpoch(cfg.Registration.GatewayEpochFile, reg.Epoch); err != nil {
			return err
		}
		if err = os.Chown(cfg.Registration.GatewayEpochFile, 0, cfg.ProgressGID); err != nil {
			return err
		}
		if err = updater.WritePrivateJSON(filepath.Join(reg.Root, "updates", "registration.json"), cfg.Registration); err != nil {
			return err
		}
		if err = updater.WritePrivateJSON(configPath, cfg); err != nil {
			return err
		}
		fmt.Println("宿主接管记录已保存。请安装并启动更新器与进度网关服务，配置反向代理后完成连通检查。")
		return nil
	}
	store, err := updater.OpenStore(filepath.Join(cfg.Registration.Root, "updates"))
	if err != nil {
		return err
	}
	store.GateFile = filepath.Join(cfg.Registration.Root, "update-gate", "maintenance.json")
	if err = store.Read("registration.json", &cfg.Registration); err != nil {
		return err
	}
	var profile updatefeed.SourceProfile
	var profileState struct {
		Revision int64  `json:"revision"`
		Digest   string `json:"digest"`
	}
	profileErr := store.Read("source-profile.json", &profile)
	stateErr := store.Read("source-profile-state.json", &profileState)
	sourceStateNeedsRecovery := false
	if profileErr == nil {
		feed, err = feed.WithProfile(profile)
		if err != nil {
			return err
		}
		rawProfile, _ := json.Marshal(profile)
		profileDigest := updatefeed.SHA256(rawProfile)
		if os.IsNotExist(stateErr) {
			if err = store.Put("source-profile-state.json", map[string]any{"revision": profile.Revision, "digest": profileDigest}); err != nil {
				return err
			}
		} else if stateErr != nil {
			if command != "serve" {
				return errors.New("source profile state unavailable")
			}
			sourceStateNeedsRecovery = true
		} else if profileState.Revision != profile.Revision || profileState.Digest != profileDigest {
			if command != "serve" {
				return errors.New("source profile state mismatch")
			}
			sourceStateNeedsRecovery = true
		}
	} else if !os.IsNotExist(profileErr) {
		return errors.New("source profile unavailable")
	} else if !os.IsNotExist(stateErr) {
		return errors.New("source profile unavailable")
	} else {
		profile = cfg.Feed.Profile
		rawProfile, _ := json.Marshal(profile)
		if err = store.Put("source-profile.json", profile); err != nil {
			return err
		}
		if err = store.Put("source-profile-state.json", map[string]any{"revision": profile.Revision, "digest": updatefeed.SHA256(rawProfile)}); err != nil {
			return err
		}
	}
	rt := &updater.DockerRuntime{Store: store, Registration: cfg.Registration}
	engine := &updater.Engine{Store: store, Feed: feed, Runtime: rt, Profile: profile}
	progress := &updater.Progress{Engine: engine, Epoch: cfg.Registration.Epoch}
	server := &updater.Server{Engine: engine, InstanceID: cfg.Registration.InstanceID, Epoch: cfg.Registration.Epoch, CredentialFile: cfg.Registration.CredentialFile, Progress: progress}
	if command == "supervise" {
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer cancel()
		return updater.SuperviseWithRegistry(ctx, store, *instance, *registryDir)
	}
	if command == "self-update" {
		v, err := engine.StageSelfUpdate(ctx, *release, cfg.Registration.Platform)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"version": v.Version, "status": "staged", "next": "在服务器重启 supervisor 服务以完成握手切换"})
	}
	if command == "serve" {
		if err = engine.RecoverPending(ctx); err != nil {
			if saveErr := store.Put("startup-recovery-required.json", map[string]any{"at": time.Now().UTC(), "code": "RECOVERY_REQUIRED"}); saveErr != nil {
				return saveErr
			}
		}
		if sourceStateNeedsRecovery {
			rawProfile, _ := json.Marshal(profile)
			var recoveredState struct {
				Revision int64  `json:"revision"`
				Digest   string `json:"digest"`
			}
			if stateErr = store.Read("source-profile-state.json", &recoveredState); stateErr != nil || recoveredState.Revision != profile.Revision || recoveredState.Digest != updatefeed.SHA256(rawProfile) {
				return errors.New("source profile state unavailable")
			}
		}
		socket := filepath.Join(cfg.Registration.Root, "update-control", "control.sock")
		control, err := listen(socket, 1000)
		if err != nil {
			return err
		}
		defer control.Close()
		readonly, err := listen(cfg.ReadOnlySocket, cfg.ProgressGID)
		if err != nil {
			return err
		}
		defer readonly.Close()
		readonlyServer := &updater.Server{Engine: engine, InstanceID: cfg.Registration.InstanceID, Epoch: cfg.Registration.Epoch, CredentialFile: cfg.ReadOnlyCredentialFile, Progress: progress, ReadOnly: true}
		one := &http.Server{
			Handler:           server,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       60 * time.Second,
			WriteTimeout:      120 * time.Second,
			IdleTimeout:       60 * time.Second,
			MaxHeaderBytes:    16 << 10,
		}
		two := &http.Server{
			Handler:           readonlyServer,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       60 * time.Second,
			MaxHeaderBytes:    16 << 10,
		}
		workerContext, stopWorkers := context.WithCancel(context.Background())
		defer stopWorkers()
		schedulerDone := make(chan struct{})
		go func() {
			defer close(schedulerDone)
			engine.Scheduler(workerContext)
		}()
		serveErr := make(chan error, 2)
		go func() {
			if err := one.Serve(control); err != nil && !errors.Is(err, http.ErrServerClosed) {
				serveErr <- err
			}
		}()
		go func() {
			if err := two.Serve(readonly); err != nil && !errors.Is(err, http.ErrServerClosed) {
				serveErr <- err
			}
		}()
		if *readyFD > 2 {
			f := os.NewFile(uintptr(*readyFD), "ready")
			if f == nil {
				return errors.New("invalid readiness pipe")
			}
			_, _ = fmt.Fprintln(f, updater.Version)
			_ = f.Close()
		}
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
		defer signal.Stop(signals)
		var runErr error
		select {
		case <-signals:
		case runErr = <-serveErr:
		}
		stopWorkers()
		shutdown, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := one.Shutdown(shutdown); err != nil {
			_ = one.Close()
		}
		if err := two.Shutdown(shutdown); err != nil {
			_ = two.Close()
		}
		<-schedulerDone
		_ = engine.Shutdown(shutdown)
		return runErr
	}
	var payload any = map[string]any{}
	if *input != "" {
		raw, err = os.ReadFile(*input)
		if err != nil {
			return err
		}
		if err = json.Unmarshal(raw, &payload); err != nil {
			return err
		}
	}
	if command == "issue-recovery-token" {
		var request struct {
			FailedOperationID string `json:"failedOperationId"`
			Mode              string `json:"mode"`
			OutputFile        string `json:"outputFile"`
		}
		if json.Unmarshal(raw, &request) != nil {
			return errors.New("invalid token request")
		}
		if err = updater.IssueRecoveryToken(store, cfg.Registration, request.FailedOperationID, request.Mode, request.OutputFile); err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"issued": true, "expiresInSeconds": 1800})
	}
	if *recoveryTokenFile != "" {
		request, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		result, err := engine.LocalRecovery(ctx, cfg.Registration, *recoveryTokenFile, command, request)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(result)
	}
	if command == "inspect" {
		b, err := rt.Baseline(ctx)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(b)
	}
	if command == "status" {
		command = "status"
	}
	actor, err := updater.LocalActor(ctx, store)
	if err != nil {
		return err
	}
	caller := updater.NewClient(filepath.Join(cfg.Registration.Root, "update-control", "control.sock"), cfg.Registration.CredentialFile, cfg.Registration.InstanceID, cfg.Registration.Epoch)
	result, err := caller.Call(ctx, command, actor, payload)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(append(result, '\n'))
	return err
}
func listen(path string, gid int) (net.Listener, error) {
	if path == "" || !filepath.IsAbs(path) {
		return nil, errors.New("invalid socket path")
	}
	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("socket path occupied")
		}
		c, e := net.DialTimeout("unix", path, time.Second)
		if e == nil {
			c.Close()
			return nil, errors.New("updater already running")
		}
		if err = os.Remove(path); err != nil {
			return nil, err
		}
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(path, 0660); err != nil {
		l.Close()
		return nil, err
	}
	if os.Geteuid() == 0 {
		if err = os.Chown(path, 0, gid); err != nil {
			l.Close()
			return nil, err
		}
	}
	return l, nil
}
