package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/aiclient"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/config"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/httpapi"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/installation"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/operations"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/themes"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/version"
	"golang.org/x/sys/unix"
)

func main() {
	if e := run(); e != nil {
		fmt.Fprintln(os.Stderr, e.Error())
		os.Exit(1)
	}
}
func run() error {
	command := "serve"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command = args[0]
		args = args[1:]
	}
	if command == "version" || command == "--version" {
		return json.NewEncoder(os.Stdout).Encode(version.JSON())
	}
	if command == "update-candidate" || command == "update-inspect" || command == "update-revoke-restored-auth" {
		return updateCandidateCommand(command, args, os.Stdout)
	}
	if command == "ai" || command == "mcp" {
		return aiclient.Run(context.Background(), append([]string{command}, args...), os.Stdin, os.Stdout, os.Stderr)
	}
	if command == "resources" {
		return resourceCommand(args, os.Stdout)
	}
	if command == "instance" {
		return instanceCommand(args, os.Stdout)
	}
	if command == "console" {
		return consoleCommand(args)
	}
	if command == "console-token" {
		return consoleTokenCommand(args, os.Stdout)
	}
	subcommand := ""
	if command == "content" {
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			return errors.New("content 需要一个子命令")
		}
		subcommand, args = args[0], args[1:]
		if subcommand != "import-stats" {
			return errors.New("unknown content subcommand")
		}
	}
	maintenance := command == "maintenance-serve"
	loader := config.Load
	if maintenance {
		loader = config.LoadMaintenance
	}
	c, e := loader()
	if e != nil {
		return e
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	dbPath := flags.String("db", c.Database, "SQLite database")
	listen := flags.String("listen", c.Listen, "HTTP address")
	username := flags.String("username", "admin", "initial owner username")
	passwordFile := flags.String("password-file", "", "initial password file")
	dataDir := flags.String("data-dir", "", "data directory override")
	full := flags.Bool("full", false, "include assets, themes, releases and source in backup")
	source := flags.String("source", "", "restore source backup")
	destination := flags.String("destination", "", "new isolated restore destination")
	assetsSource := flags.String("assets-source", "", "matching assets for database-only restore")
	inventory := flags.String("inventory", "", "verified Halo inventory JSON")
	apply := flags.Bool("apply", false, "write instead of a dry run (Halo drafts or legacy counters)")
	report := flags.String("report", "", "private import report")
	output := flags.String("output", "", "new export JSON file")
	statsFile := flags.String("file", "", "legacy counter JSON")
	clearStats := flags.Bool("clear", false, "remove the stored legacy counters")
	if e = flags.Parse(args); e != nil {
		return e
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	if *report == "" {
		if command == "content" {
			*report = ".local/migration/import-stats-report.json"
		} else {
			*report = ".local/migration/import-report.json"
		}
	}
	if command != "serve" && !maintenance && command != "setup" && command != "backup" && command != "backup-run" && command != "restore" && command != "export" && command != "import-halo" && command != "content" {
		return errors.New("unknown command")
	}
	if e = c.SetPaths(*dbPath, *dataDir); e != nil {
		return e
	}
	if command == "restore" {
		if *source == "" || *destination == "" {
			return errors.New("restore requires --source and a new isolated --destination")
		}
		options := c.HTTP.Operations
		options.VerifyAssets = func(ctx context.Context, db *database.Store, root string) error {
			return assets.New(db, nil, nil, assets.Options{Root: root}).VerifyBackupFiles(ctx, root)
		}
		options.ResetAssets = func(ctx context.Context, db *database.Store) error {
			return assets.New(db, nil, nil, assets.Options{Root: c.HTTP.Assets.Root}).ResetAfterRestore(ctx)
		}
		options.VerifyThemes = func(ctx context.Context, db *database.Store, root string) error {
			return themes.VerifySnapshot(ctx, db, filepath.Dir(root))
		}
		service := &operations.Service{Options: options}
		var result map[string]any
		if strings.HasSuffix(*source, ".tar.gz") {
			result, e = service.RestoreFullBackup(context.Background(), *source, *destination)
		} else {
			result, e = service.RestoreDatabase(context.Background(), *source, *destination, *assetsSource)
		}
		if e != nil {
			return errors.New("restore failed: verify the backup, matching assets and new destination")
		}
		return json.NewEncoder(os.Stdout).Encode(result)
	}
	if command == "import-halo" && !*apply {
		if *inventory == "" {
			return errors.New("import-halo requires --inventory")
		}
		r, e := operations.ImportHalo(context.Background(), operations.ImportOptions{InventoryPath: *inventory, DBPath: c.Database, ReportPath: *report})
		if e != nil {
			return errors.New("import inventory or source validation failed")
		}
		return printImport(r)
	}
	if command == "export" && *output == "" {
		return errors.New("export requires --output pointing to a new private JSON file")
	}
	if command == "import-halo" && *inventory == "" {
		return errors.New("import-halo requires --inventory")
	}
	debug.SetMemoryLimit(int64(c.Resources.Core.GoMemoryTarget))
	absolute, e := filepath.Abs(*dbPath)
	if e != nil {
		return e
	}
	if e = os.MkdirAll(filepath.Dir(absolute), 0700); e != nil {
		return e
	}
	instanceLease, e := instanceWriterLease()
	if e != nil {
		return e
	}
	if instanceLease != nil {
		defer instanceLease.Close()
	}
	// The lock is opened without following links and validated after open, so a
	// pre-existing symlink or a foreign file can never be locked or trusted.
	lock, e := instanceLock(absolute + ".core.lock")
	if e != nil {
		return e
	}
	defer lock.Close()
	defer unix.Flock(int(lock.Fd()), unix.LOCK_UN)
	if command == "import-halo" {
		r, e := operations.ImportHalo(context.Background(), operations.ImportOptions{InventoryPath: *inventory, DBPath: absolute, ReportPath: *report, Apply: true})
		if e != nil {
			return errors.New("import inventory or source validation failed")
		}
		return printImport(r)
	}
	if command == "content" {
		r, e := operations.ImportStats(context.Background(), operations.StatsOptions{
			FilePath: *statsFile, DBPath: absolute, ReportPath: *report, Apply: *apply, Clear: *clearStats,
		})
		if e != nil {
			return e
		}
		return printStats(r)
	}
	db, e := database.Open(absolute, database.Options{ExistingOnly: c.HTTP.Updates.Caller != nil, NoMigrate: c.HTTP.Updates.Caller != nil, ReadConnections: c.Resources.Database.ReadConnections, CacheKiB: int(c.Resources.Database.CachePerConnection) / 1024, BusyTimeout: time.Duration(c.Resources.Database.BusyTimeout)})
	if e != nil {
		return fmt.Errorf("cannot open database: %w", e)
	}
	defer db.Close()

	if command == "export" {
		v, e := (&operations.Service{DB: db}).ExportData(context.Background())
		if e != nil {
			return errors.New("export failed")
		}
		path, e := filepath.Abs(*output)
		if e != nil {
			return e
		}
		if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			return e
		}
		file, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return errors.New("export destination must be a new writable file")
		}
		writeErr := json.NewEncoder(file).Encode(v)
		syncErr := file.Sync()
		closeErr := file.Close()
		if e = errors.Join(writeErr, syncErr, closeErr); e != nil {
			os.Remove(path)
			return errors.New("export file could not be saved")
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"exported": true, "path": path})
	}
	if command == "setup" {
		password := os.Getenv("SEDGE_ADMIN_PASSWORD")
		if *passwordFile != "" {
			b, e := os.ReadFile(*passwordFile)
			if e != nil {
				return errors.New("password file unavailable")
			}
			password = strings.TrimSpace(string(b))
		}
		if len([]rune(password)) < 14 || len([]rune(password)) > 2048 {
			return errors.New("initial password must have 14 to 2048 characters")
		}
		if len([]rune(*username)) < 1 || len([]rune(*username)) > 100 {
			return errors.New("invalid username")
		}
		hash, e := cryptox.HashPassword(password)
		if e != nil {
			return e
		}
		e = db.Tx(context.Background(), func(ctx context.Context) error {
			r, e := db.One(ctx, "SELECT username FROM admins LIMIT 1")
			if e != nil {
				return e
			}
			if r != nil {
				return errors.New("administrator already exists")
			}
			_, e = db.Exec(ctx, "INSERT INTO admins VALUES(?,?)", *username, hash)
			return e
		})
		if e != nil {
			return e
		}
		if _, e = security.Register(http.NewServeMux(), db, c.HTTP.Security); e != nil {
			return e
		}
		fmt.Println("管理员已创建。")
		return nil
	}
	stop, closeSignal := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	var workers sync.WaitGroup
	defer func() { closeSignal(); workers.Wait() }()
	var manager *executor.Manager
	if command == "serve" {
		manager, e = config.LoadExecutors(stop, db)
		if e != nil {
			return e
		}
	}
	c.HTTP.SkipInitialization = c.HTTP.Updates.Caller != nil
	c.HTTP.Executors = manager
	if manager != nil {
		initCtx, cancel := context.WithTimeout(stop, 15*time.Second)
		e = manager.Initialize(initCtx)
		if e == nil {
			c.HTTP.UploadPolicies, e = config.LoadUploadPolicies(initCtx, manager)
		}
		if e == nil {
			c.HTTP.Assets.LegacyExecutors, e = config.LoadLegacyMedia(initCtx, manager)
		}
		cancel()
		if e != nil {
			return e
		}
	}
	app, e := httpapi.New(db, c.HTTP)
	if e != nil {
		return e
	}
	if manager != nil {
		workers.Add(1)
		go func() { defer workers.Done(); manager.Run(stop) }()
	}

	if command == "backup" {
		var v map[string]any
		if *full {
			v, e = app.Operations.CreateFullBackup(stop, nil)
		} else {
			v, e = app.Operations.CreateBackup(stop)
		}
		if e != nil {
			return errors.New("backup failed: check data, theme and storage configuration")
		}
		return json.NewEncoder(os.Stdout).Encode(v)
	}
	if command == "backup-run" {
		actor, e := app.Security.ResolveActor(stop, *username)
		if e != nil {
			return errors.New("backup operator unavailable")
		}
		job, e := database.NewID()
		if e != nil {
			return errors.New("backup operation identity unavailable")
		}
		v, e := app.Operations.EnqueueBackup(stop, actor, job)
		if e != nil {
			return e
		}
		attempt, e := database.NewID()
		if e != nil {
			return errors.New("backup operation identity unavailable")
		}
		if _, e = app.Operations.RunOne(stop, attempt, nil); e != nil {
			return errors.New("backup worker failed")
		}
		return json.NewEncoder(os.Stdout).Encode(contracts.Plain(v))
	}
	// Theme package validation may enqueue work, so the manager must already run.
	if !maintenance && !db.Maintenance.Closed() && c.HTTP.ThemeRuntimeDigest != "" && manager != nil {
		if e = app.Themes.Ensure(stop); e != nil {
			return e
		}
	}
	listener, e := net.Listen("tcp", *listen)
	if e != nil {
		return errors.New("cannot bind HTTP address")
	}
	server := &http.Server{Handler: installation.BackendHandler(app.Handler(), maintenance, app.Security), ReadHeaderTimeout: c.HTTP.ReadHeaderTimeout, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32768}
	if !maintenance {
		workers.Add(1)
		go func() { defer workers.Done(); app.Run(stop) }()
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	json.NewEncoder(os.Stdout).Encode(map[string]any{"event": "server_listening", "address": listener.Addr().String(), "runtime": "go"})
	select {
	case e := <-done:
		if e != nil && !errors.Is(e, http.ErrServerClosed) {
			return errors.New("HTTP service stopped unexpectedly")
		}
	case <-stop.Done():
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if e = server.Shutdown(ctx); e != nil {
			server.Close()
			return errors.New("HTTP shutdown deadline exceeded")
		}
	}
	return nil
}

func printStats(report operations.StatsReport) error {
	counts := map[string]int{}
	for _, record := range report.Records {
		counts[record.Status]++
	}
	if e := json.NewEncoder(os.Stdout).Encode(map[string]any{
		"mode": report.Mode, "subjects": report.Totals.Subjects, "views": report.Totals.Views,
		"likes": report.Totals.Likes, "written": report.Totals.Written, "cleared": report.Cleared, "counts": counts,
	}); e != nil {
		return e
	}
	if report.Mode == "applied" && report.Totals.Written == 0 && report.Cleared == 0 {
		return errors.New("没有写入任何计数；核对内容 id 后重试")
	}
	return nil
}

func printImport(report operations.ImportReport) error {
	counts := map[string]int{}
	for _, record := range report.Records {
		counts[record.Status]++
	}
	if e := json.NewEncoder(os.Stdout).Encode(map[string]any{"mode": report.Mode, "records": len(report.Records), "blocked": report.Blocked, "counts": counts}); e != nil {
		return e
	}
	if report.Blocked {
		return errors.New("import has conflicts; inspect the private report before retrying")
	}
	return nil
}
