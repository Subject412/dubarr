// Command dubarr is the Dubarr appliance entrypoint: it opens DATA_DIR, wires
// every backend package, serves the embedded SPA and shuts down gracefully.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Subject412/dubarr/backend/internal/api"
	"github.com/Subject412/dubarr/backend/internal/arrrescan"
	"github.com/Subject412/dubarr/backend/internal/arrsync"
	"github.com/Subject412/dubarr/backend/internal/auth"
	"github.com/Subject412/dubarr/backend/internal/extract"
	"github.com/Subject412/dubarr/backend/internal/gate"
	"github.com/Subject412/dubarr/backend/internal/health"
	"github.com/Subject412/dubarr/backend/internal/httpsec"
	"github.com/Subject412/dubarr/backend/internal/library"
	"github.com/Subject412/dubarr/backend/internal/logs"
	"github.com/Subject412/dubarr/backend/internal/mux"
	"github.com/Subject412/dubarr/backend/internal/naming"
	"github.com/Subject412/dubarr/backend/internal/preview"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/queue"
	"github.com/Subject412/dubarr/backend/internal/secrets"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/syncjob"
	"github.com/Subject412/dubarr/backend/internal/syncworker"
	"github.com/Subject412/dubarr/backend/internal/vault"
	"github.com/Subject412/dubarr/backend/internal/vaultapi"
	"github.com/Subject412/dubarr/backend/internal/vaultpath"
	"github.com/Subject412/dubarr/backend/internal/watch"
	"github.com/Subject412/dubarr/backend/web"
)

const (
	// dataDirPerm is the required mode for DATA_DIR.
	dataDirPerm = 0o700
	// sessionTTL mirrors the auth package's 7-day session lifetime.
	sessionTTL = 7 * 24 * time.Hour
	// shutdownTimeout bounds graceful shutdown on SIGINT/SIGTERM.
	shutdownTimeout = 10 * time.Second
	// vaultSetCleanupTimeout bounds the post-failure set cleanup, which must
	// still run after the request context that triggered the failure is gone.
	vaultSetCleanupTimeout = 5 * time.Second
)

// version is the build version reported by /api/health; overridable with
// -ldflags "-X main.version=...".
var version = "dev"

// newServerFn builds the wired server. Tests replace it to keep secrets on the
// 0600 keyfile path instead of touching the developer's OS keyring.
var newServerFn = newServer

// Config holds the resolved runtime configuration for the appliance.
//
// dubarr never reads settings or secrets from the environment: only these
// three flags (plus PUID/PGID in the Docker image) configure a process.
type Config struct {
	// DataDir is the appliance data root (database, keyfile, cache). Created
	// with 0700 when it does not exist yet.
	DataDir string
	// Listen is the host:port the HTTP server will bind to.
	Listen string
	// Desktop marks a desktop (native) deployment and opens the default
	// browser via xdg-open once the server is listening.
	Desktop bool
	// LogLevel is the minimum severity written to any sink
	// (debug|info|warn|error, default info). A flag, never an env var
	// (ADR-0003); the Docker entrypoint forwards it via "$@".
	LogLevel string
	// LogFile enables the optional rotating file sink at
	// <data-dir>/logs/dubarr.log (10 MB x 3). Off by default.
	LogFile bool
}

// newFlagSet binds cfg to a fresh flag set. Help is left to the caller: with
// ContinueOnError, -h/--help returns flag.ErrHelp.
func newFlagSet(cfg *Config) *flag.FlagSet {
	fs := flag.NewFlagSet("dubarr", flag.ContinueOnError)
	fs.StringVar(&cfg.DataDir, "data-dir", "./data", "appliance data directory")
	fs.StringVar(&cfg.Listen, "listen", "127.0.0.1:8080", "HTTP listen address")
	fs.BoolVar(&cfg.Desktop, "desktop", false, "run as a desktop (native) deployment")
	fs.StringVar(&cfg.LogLevel, "log-level", "info", "minimum log level: debug, info, warn or error")
	fs.BoolVar(&cfg.LogFile, "log-file", false, "also write logs to <data-dir>/logs/dubarr.log (rotated)")
	return fs
}

// parseFlags parses CLI arguments into a Config. It returns an error rather
// than exiting so callers (and tests) stay in control of the process. Help
// requests are reported as flag.ErrHelp.
func parseFlags(args []string) (Config, error) {
	var cfg Config
	fs := newFlagSet(&cfg)
	fs.SetOutput(io.Discard)

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() > 0 {
		return Config{}, fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}
	if cfg.DataDir == "" {
		return Config{}, errors.New("--data-dir must not be empty")
	}
	if cfg.Listen == "" {
		return Config{}, errors.New("--listen must not be empty")
	}
	if _, ok := logs.ParseLevel(cfg.LogLevel); !ok {
		return Config{}, fmt.Errorf("--log-level must be debug, info, warn or error (got %q)", cfg.LogLevel)
	}
	return cfg, nil
}

// writeUsage prints the CLI help text to w.
func writeUsage(w io.Writer) {
	var cfg Config
	fs := newFlagSet(&cfg)
	fs.SetOutput(w)
	fmt.Fprintln(w, "Usage: dubarr [flags]")
	fmt.Fprintln(w, "       dubarr rekey --data-dir DIR --keyfile PATH")
	fmt.Fprintln(w)
	fs.PrintDefaults()
}

// runRekey implements the one-shot rekey subcommand: it re-encrypts every
// secret under the supplied keyfile and pins the keyfile source.
func runRekey(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("dubarr rekey", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dataDir := fs.String("data-dir", "./data", "appliance data directory")
	keyfile := fs.String("keyfile", "", "path to the new master keyfile")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, "Usage: dubarr rekey --data-dir DIR --keyfile PATH")
			return 0
		}
		fmt.Fprintf(stderr, "dubarr: %v\n", err)
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "dubarr: unexpected positional arguments: %v\n", fs.Args())
		return 2
	}
	if *dataDir == "" || *keyfile == "" {
		fmt.Fprintln(stderr, "dubarr: rekey requires --data-dir and --keyfile")
		return 2
	}

	st, err := store.Open(*dataDir)
	if err != nil {
		fmt.Fprintf(stderr, "dubarr: open store: %v\n", err)
		return 1
	}
	defer func() {
		if cerr := st.Close(); cerr != nil {
			fmt.Fprintf(stderr, "dubarr: close: %v\n", cerr)
		}
	}()
	if err := secrets.Rekey(st, secrets.DefaultOptions(*dataDir), *keyfile); err != nil {
		fmt.Fprintf(stderr, "dubarr: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "dubarr: rekey complete: data-dir=%s\n", *dataDir)
	return 0
}

// server owns the opened stores and the HTTP server. It is the composition
// root: nothing outside this file constructs these packages.
type server struct {
	cfg      Config
	store    *store.Store
	secrets  *secrets.Service
	settings *settings.Store
	// sup owns the pipeline subsystems, including the ones it starts after a
	// settings save when boot found their settings empty (#53).
	sup  *subsystemSupervisor
	mux  *http.ServeMux
	http *http.Server
	// logs owns the central slog logger, its ring and optional file sink.
	logs *logs.Logger

	closeOnce sync.Once
	closeErr  error

	// serveMu guards serveDone, the channel Serve closes once it has returned
	// (which, with the graceful shutdown below, means in-flight handlers have
	// drained). Close reads it to stop the HTTP server before releasing the
	// store. It is nil until Serve starts, so Close on a never-served server
	// does not block.
	serveMu   sync.Mutex
	serveDone chan struct{}
}

// newServer opens DATA_DIR, wires every package onto one mux and returns a
// ready-to-serve server. secrets.Open uses the native production path (OS
// keyring with 0600 keyfile fallback).
func newServer(cfg Config) (*server, error) {
	return newServerWithSecrets(cfg, secrets.DefaultOptions(cfg.DataDir))
}

// newServerWithSecrets is newServer with injectable secrets options so tests
// never touch the developer's real keyring.
func newServerWithSecrets(cfg Config, secOpts secrets.Options) (*server, error) {
	if err := os.MkdirAll(cfg.DataDir, dataDirPerm); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	// MkdirAll keeps the mode of an existing directory; tighten it explicitly.
	if err := os.Chmod(cfg.DataDir, dataDirPerm); err != nil {
		return nil, fmt.Errorf("chmod data dir: %w", err)
	}

	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}

	sec, err := secrets.Open(st, secOpts)
	if err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("open secrets: %w", err)
	}

	settingsStore := settings.New(st.DB)
	if err := settingsStore.Seed(context.Background(), cfg.DataDir); err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("seed settings: %w", err)
	}

	logOpts := logs.Options{Level: cfg.LogLevel, Stderr: os.Stderr}
	if cfg.LogFile {
		logOpts.FilePath = filepath.Join(cfg.DataDir, "logs", "dubarr.log")
	}
	logger, err := logs.New(logOpts)
	if err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("open log sink: %w", err)
	}
	logger.Logger().Info("dubarr starting", "component", "main", "version", version)

	// ADR-0030: the disposable sync-bench sample cache. A boot failure only
	// disables the samples; the numeric hint path stays usable.
	previewManager, previewErr := preview.New(preview.Dependencies{
		CacheDir: filepath.Join(cfg.DataDir, "preview"),
		Store:    st,
		Settings: settingsStore,
		Logger:   logger.Logger(),
	})
	if previewErr != nil {
		logger.Logger().Warn("preview samples disabled", "component", "preview", "error", previewErr)
		previewManager = nil
	}

	// Built here and mounted last as the catch-all, so this is the last boot
	// step that can fail. Every worker context below is created after it, so
	// no error return can skip a cancel func and leak a context.
	spa, err := newSPAHandler(web.FS)
	if err != nil {
		_ = st.Close()
		_ = logger.Close()
		return nil, fmt.Errorf("mount SPA: %w", err)
	}

	// M6-1: poll Radarr/Sonarr and refresh arr_library_cache so the manual
	// search bridge and approvals always see the current library. Disabled
	// (no instances, or a non-positive interval) rather than fatal.
	//
	// Built before the routes so POST /api/library/refresh shares this one
	// poller (and therefore its single pass slot) with the scheduled loop.
	// U5: the queue's automatic matcher is registered later (with the routes),
	// but the arr poller here needs its post-pass retry and the watch scanner
	// below needs its ingest hook. The closure reads this variable when a pass
	// finishes, by which time the service is assigned; the poller is only
	// started after the routes are mounted.
	var queueSvc *queue.Service
	// The two hooks below are wired at boot and again by the post-boot
	// supervisor; both read queueSvc when they fire, never at construction.
	afterPass := func(ctx context.Context) {
		if queueSvc == nil {
			return
		}
		if err := queueSvc.RetryUnmatched(ctx); err != nil {
			logger.Logger().Warn("queue auto-match retry", "component", "queue", "error", err)
		}
	}
	autoMatch := func(ctx context.Context, sourcePath string) error {
		if queueSvc == nil {
			return nil
		}
		// Fire and forget: the ingest hook must not block the scan loop on a
		// parse. Single-flight, bounded by the queue's own row cap and retry.
		queueSvc.EnqueueAutoMatch(ctx, sourcePath)
		return nil
	}

	libraryCtx, libraryCancel := context.WithCancel(context.Background())
	libraryPoller, libraryErr := wireArrSync(libraryCtx, arrSyncWiring{
		Settings:  settingsStore,
		Store:     st,
		Secrets:   sec,
		Logf:      logger.Logf("arrsync"),
		Debugf:    logger.Debugf("arrsync"),
		AfterPass: afterPass,
	})
	if libraryErr != nil {
		logger.Logger().Warn("arr library sync disabled", "component", "arrsync", "error", libraryErr)
		libraryCancel()
		libraryCancel = nil
	} else if libraryPoller == nil {
		libraryCancel()
		libraryCancel = nil
	}
	// A typed nil *arrsync.Poller would satisfy the interface and panic on the
	// first trigger, so the "disabled" case stays a nil interface.
	var libraryRefresher library.Refresher
	if libraryPoller != nil {
		libraryRefresher = libraryPoller
	}

	mux := http.NewServeMux()

	authSvc := auth.RegisterRoutes(mux, auth.Dependencies{
		DB:               st.DB,
		SessionTTL:       sessionTTL,
		KeyringAvailable: sec.KeyringAvailable,
		KeySourceChanged: sec.KeySourceChanged,
		Logger:           logger.Logger(),
		Settings:         settingsStore,
	})

	api.RegisterRoutes(mux, api.Dependencies{
		DB:           st.DB,
		Settings:     settingsStore,
		Secrets:      sec,
		RequireAdmin: authSvc.RequireAdmin,
	})

	queueSvc = queue.RegisterRoutes(mux, queue.Dependencies{
		DB:           st.DB,
		Settings:     settingsStore,
		Secrets:      sec,
		RequireAdmin: authSvc.RequireAdmin,
	})

	libraryService := library.RegisterRoutes(mux, library.Dependencies{
		DB:           st.DB,
		Settings:     settingsStore,
		Refresher:    libraryRefresher,
		Secrets:      sec,
		RequireAdmin: authSvc.RequireAdmin,
		Logf:         logger.Logf("library"),
	})

	// The API asks this flag, not the settings, when deciding whether a mux
	// request can be consumed. It flips to true only when the worker is started
	// (boot here, or the supervisor after a settings save).
	syncPresence := &syncWorkerPresence{}
	syncjob.RegisterRoutes(mux, syncjob.Dependencies{
		DB:               st.DB,
		Settings:         settingsStore,
		MuxWorkerPresent: syncPresence,
		RequireAdmin:     authSvc.RequireAdmin,
		Logger:           logger.Logger(),
		Previewer:        syncPreviewer(previewManager),
	})

	logs.RegisterRoutes(mux, logs.Dependencies{
		Logs:         logger,
		RequireAdmin: authSvc.RequireAdmin,
	})

	// One vault writer serves both the extraction pipeline and the operator
	// maintenance actions (language-tag backfill), so their in-process locks
	// are the same. It holds no configuration: storage.paths is read per write.
	vaultWriter, err := vault.New(vault.Dependencies{
		Store:    st,
		Settings: settingsStore,
		DataDir:  cfg.DataDir,
	})
	if err != nil {
		logger.Logger().Warn("vault writer unavailable", "component", "vault", "error", err)
		vaultWriter = nil
	}

	vaultapi.RegisterRoutes(mux, vaultapi.Dependencies{
		DB:           st.DB,
		RequireAdmin: authSvc.RequireAdmin,
		Rewriter:     vaultWriter,
		Prober:       probe.New(probe.Dependencies{}),
	})

	health.RegisterRoutes(mux, health.Dependencies{
		DB:               st.DB,
		Version:          version,
		KeyringAvailable: sec.KeyringAvailable,
		SecretsInitialized: func() bool {
			return sec != nil && sec.KeySource() != ""
		},
		AuthInitialized: func() bool {
			var users int
			if err := st.DB.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&users); err != nil {
				return false
			}
			return users > 0
		},
	})

	mux.Handle("/", spa)

	scanCtx, scanCancel := context.WithCancel(context.Background())
	watchScanner, scanErr := wireScanner(scanCtx, scannerWiring{
		Settings:  settingsStore,
		Store:     st,
		Logf:      logger.Logf("watch"),
		Debugf:    logger.Debugf("watch"),
		AutoMatch: autoMatch,
	})
	if scanErr != nil {
		// A broken watch path must not take the HTTP API down: the operator
		// can still fix storage.paths in the UI and restart.
		logger.Logger().Warn("watch scanner disabled", "component", "watch", "error", scanErr)
		scanCancel()
		scanCancel = nil
	} else if watchScanner != nil {
		watchScanner.Start(scanCtx)
	} else {
		// No watch_dir yet: release the loop context until the supervisor
		// builds the scanner after a settings save (#53).
		scanCancel()
		scanCancel = nil
	}

	// M3-4: approval → extraction → vault. The worker consumes rows the user
	// approved (status extracting) and hands each validated staging output to
	// the vault writer. A broken storage/vault configuration must not take the
	// HTTP API down; approvals then stay queued until the next boot.
	extractCtx, extractCancel := context.WithCancel(context.Background())
	extractWorker, extractErr := wireExtractWorker(extractCtx, extractWiring{
		Settings: settingsStore,
		Store:    st,
		DataDir:  cfg.DataDir,
		Writer:   vaultWriter,
		Logf:     logger.Logf("extract"),
		Debugf:   logger.Debugf("extract"),
	})
	if extractErr != nil {
		logger.Logger().Warn("extraction worker disabled", "component", "extract", "error", extractErr)
		extractCancel()
		extractCancel = nil
	} else if extractWorker != nil {
		extractWorker.Start(extractCtx)
	} else {
		extractCancel()
		extractCancel = nil
	}

	// M5-3: queued sync job → Execute → mux → arr rescan. Disabled (rows stay
	// queued) when the storage or sync configuration is not complete yet; a
	// broken chain must not take the HTTP API down.
	syncCtx, syncCancel := context.WithCancel(context.Background())
	// The sample cache keeps its own context: disabling the sync worker must
	// not stop generation and sweeping for jobs already in review.
	previewCtx, previewCancel := context.WithCancel(context.Background())
	if previewManager != nil {
		go previewManager.Run(previewCtx)
		go previewManager.SweepLoop(previewCtx)
	}
	syncWorker, syncErr := wireSyncWorker(syncCtx, syncWiring{
		Settings:  settingsStore,
		Store:     st,
		Secrets:   sec,
		Previewer: previewManager,
		Logf:      logger.Logf("syncworker"),
		Errorf:    logger.Errorf("syncworker"),
	})
	if syncErr != nil {
		logger.Logger().Warn("sync worker disabled", "component", "syncworker", "error", syncErr)
		syncCancel()
		syncCancel = nil
	} else if syncWorker != nil {
		syncWorker.Start(syncCtx)
		syncPresence.markRunning()
	} else {
		syncCancel()
		syncCancel = nil
	}

	// Start the arr loop only after every route is mounted: a boot failure
	// before this point must not leave a polling goroutine behind.
	if libraryPoller != nil {
		libraryPoller.Start(libraryCtx)
	}

	// Issue #53: boot sees the settings the first-run wizard has not written
	// yet, so a subsystem with an empty setting stays disabled here. The
	// supervisor re-reads the settings after every successful save and starts
	// only what is still missing, reusing the same wire* constructors. It
	// never stops a running subsystem: a path change is a restart, not a swap.
	sup := newSubsystemSupervisor(supervisorWiring{
		Settings:              settingsStore,
		Store:                 st,
		Secrets:               sec,
		DataDir:               cfg.DataDir,
		Logger:                logger,
		AttachLibrary:         libraryService.SetRefresher,
		AutoMatch:             autoMatch,
		AfterPass:             afterPass,
		MarkSyncWorkerRunning: syncPresence.markRunning,
		Previewer:             previewManager,
	})
	sup.adoptBoot(context.Background(), bootSubsystems{
		Scanner:     watchScanner,
		ScannerStop: scanCancel,
		Extract:     extractWorker,
		ExtractStop: extractCancel,
		Sync:        syncWorker,
		SyncStop:    syncCancel,
		Library:     libraryPoller,
		LibraryStop: libraryCancel,
		PreviewStop: previewCancel,
	})
	// The wizard and the settings editor both go through the settings store,
	// so one hook covers both save paths.
	settingsStore.OnWrite(sup.HandleSettingsWrite)

	s := &server{
		cfg:      cfg,
		store:    st,
		secrets:  sec,
		settings: settingsStore,
		sup:      sup,
		mux:      mux,
		logs:     logger,
	}
	s.http = &http.Server{
		Addr:              cfg.Listen,
		Handler:           httpsec.SecurityHeaders(mux),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	return s, nil
}

// scannerWiring is the collaborator set the composition root needs to build
// the watch scanner. It is a struct rather than positional arguments so tests
// can substitute a logging sink without touching the production path.
type scannerWiring struct {
	Settings *settings.Store
	Store    *store.Store
	// Logf reports why the scanner stays disabled, and carries the per-scan
	// info line. Nil means log.Printf.
	Logf func(format string, args ...any)
	// Debugf carries the per-path scan detail. Nil keeps it silent.
	Debugf func(format string, args ...any)
	// AutoMatch runs for each newly recorded candidate. The queue uses it to
	// match an exact library candidate at ingest; nil disables it.
	AutoMatch func(ctx context.Context, sourcePath string) error
}

// wireScanner builds the M2 ingest pipeline: watch scanner over the configured
// watch folder, with a post-record hook that auto-matches each new candidate
// against the arr library.
//
// Discovery records the donor ungated: the Processing Gate is a target concern
// (ADR-0005) and is consulted only at sync-job birth and mux, never against a
// dropped file's own filename.
//
// The scanner watches storage.paths.watch_dir, the dropzone for
// incoming donor media; the arr root folders Dubarr mirrors (ADR-0025) are the
// target libraries and are not scanned for donors. With no watch_dir configured
// it returns (nil, nil) after logging once, so a fresh install can serve the
// setup wizard.
//
// watch_dir and the stability window are read at boot; watch_dir still needs a
// restart to change. scan_interval_sec and stability_check_interval_sec are
// re-read every scan iteration through watchSettingsProvider, so edits to those
// apply live.
func wireScanner(ctx context.Context, deps scannerWiring) (*watch.Scanner, error) {
	logf := deps.Logf
	if logf == nil {
		logf = log.Printf
	}
	if deps.Settings == nil || deps.Store == nil {
		return nil, errors.New("watch scanner needs the settings store and the database store")
	}

	paths, err := loadStoragePaths(ctx, deps.Settings)
	if err != nil {
		return nil, err
	}
	watchDir := strings.TrimSpace(paths.WatchDir)
	if watchDir == "" {
		logf("dubarr: watch scanner disabled: storage.paths.watch_dir is not configured")
		return nil, nil
	}

	scanner, err := watch.New(deps.Store, []string{watchDir}, watchSettingsProvider{settings: deps.Settings})
	if err != nil {
		return nil, fmt.Errorf("watch scanner: %w", err)
	}
	scanner.SetLogging(logf, deps.Debugf)

	// Discovery records the donor; the Processing Gate is a target concern and
	// is consulted only at sync-job birth and mux (ADR-0005).
	if deps.AutoMatch != nil {
		scanner.SetCandidateHook(func(ctx context.Context, sourcePath, _ string, _ int64) error {
			return deps.AutoMatch(ctx, sourcePath)
		})
	}
	return scanner, nil
}

// extractWiring is the collaborator set for the approval-to-vault worker.
type extractWiring struct {
	Settings *settings.Store
	Store    *store.Store
	DataDir  string
	// Writer is the shared vault writer. Nil builds one here; production passes
	// the instance the vault API also uses.
	Writer *vault.Writer
	// Interval overrides the idle cadence; 0 keeps extract.DefaultInterval.
	Interval time.Duration
	// Logf reports why the worker stays disabled, and carries the per-job
	// claim/finish lines. Nil means log.Printf.
	Logf func(format string, args ...any)
	// Debugf carries the per-probe detail. Nil keeps it silent.
	Debugf func(format string, args ...any)
}

// wireExtractWorker builds the M3-4 pipeline: the M3-1 extraction worker over
// approved queue rows, with a vault hook that publishes every validated
// staging output through the M3-2 writer.
//
// The vault directory is required. With none configured it returns (nil, nil)
// after logging once, leaving approved rows queued rather than failing them
// against a missing vault. storage.paths and languages.policy are read per job
// by the worker; the vault writer re-reads storage.paths per write.
func wireExtractWorker(ctx context.Context, deps extractWiring) (*extract.Worker, error) {
	logf := deps.Logf
	if logf == nil {
		logf = log.Printf
	}
	if deps.Settings == nil || deps.Store == nil {
		return nil, errors.New("extraction worker needs the settings store and the database store")
	}

	paths, err := loadStoragePaths(ctx, deps.Settings)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(paths.VaultDir) == "" {
		logf("dubarr: extraction worker disabled: storage.paths.vault_dir is not configured")
		return nil, nil
	}

	writer := deps.Writer
	if writer == nil {
		var err error
		writer, err = vault.New(vault.Dependencies{
			Store:    deps.Store,
			Settings: deps.Settings,
			DataDir:  deps.DataDir,
		})
		if err != nil {
			return nil, fmt.Errorf("vault writer: %w", err)
		}
	}

	worker, err := extract.New(extract.Dependencies{
		Store:     deps.Store,
		Settings:  deps.Settings,
		DataDir:   deps.DataDir,
		Interval:  deps.Interval,
		VaultHook: newVaultHook(writer, deps.Store, deps.Settings),
		Logf:      logf,
		Debugf:    deps.Debugf,
	})
	if err != nil {
		return nil, fmt.Errorf("extraction worker: %w", err)
	}
	return worker, nil
}

// syncWorkerPresence is the composition root's answer to whether the sync
// worker is running. The HTTP API asks it for the mux request decision instead
// of inferring presence from settings, which cannot express a worker disabled
// for another reason. It is set once the worker's Start has been called.
type syncWorkerPresence struct {
	running atomic.Bool
}

func (p *syncWorkerPresence) MuxWorkerPresent() bool {
	return p != nil && p.running.Load()
}

func (p *syncWorkerPresence) markRunning() {
	if p != nil {
		p.running.Store(true)
	}
}

// syncWiring is the collaborator set for the M5-3 sync job worker.
type syncWiring struct {
	Settings *settings.Store
	Store    *store.Store
	// Secrets decrypts arr_instances.api_key_enc for the M5-4 rescan.
	Secrets arrrescan.Decrypter
	// Previewer is the shared disposable sample cache (ADR-0030). Nil when its
	// boot construction failed; the worker's hooks are then no-ops.
	Previewer *preview.Manager
	// Interval overrides the idle cadence; 0 keeps syncworker.DefaultInterval.
	Interval time.Duration
	// Logf reports why the worker stays disabled, and carries the per-job
	// claim/publish lines. Nil means log.Printf.
	Logf func(format string, args ...any)
	// Errorf carries a job failure at error level (job id + stage). Nil falls
	// back to Logf.
	Errorf func(format string, args ...any)
}

// syncPreviewer converts the concrete sample cache to the route hook interface.
// Assigning a nil *preview.Manager straight to the interface would produce a
// non-nil interface holding a nil pointer, so every `previewer == nil` guard
// would pass the trap through to Ensure/Delete/State.
func syncPreviewer(m *preview.Manager) syncjob.Previewer {
	if m == nil {
		return nil
	}
	return m
}

// workerPreviewer is syncPreviewer for the worker's narrower hook interface.
func workerPreviewer(m *preview.Manager) syncworker.Previewer {
	if m == nil {
		return nil
	}
	return m
}

// wireSyncWorker builds the M5-3 chain: queued sync jobs are analysed by the
// M4-6 Execute seam, muxed by M5-1 and rescanned by M5-4.
//
// vault_dir, work_dir and sync.defaults are required. With any of them missing
// it returns (nil, nil) after logging once, leaving jobs queued rather than
// failing them against incomplete storage. The analysis settings and gate rule
// are re-read per job by the worker.
func wireSyncWorker(ctx context.Context, deps syncWiring) (*syncworker.Worker, error) {
	logf := deps.Logf
	if logf == nil {
		logf = log.Printf
	}
	if deps.Settings == nil || deps.Store == nil {
		return nil, errors.New("sync worker needs the settings store and the database store")
	}
	if deps.Secrets == nil {
		return nil, errors.New("sync worker needs the secret decrypter for arr rescans")
	}

	paths, err := loadStoragePaths(ctx, deps.Settings)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(paths.VaultDir) == "" {
		logf("dubarr: sync worker disabled: storage.paths.vault_dir is not configured")
		return nil, nil
	}
	if strings.TrimSpace(paths.WorkDir) == "" {
		logf("dubarr: sync worker disabled: storage.paths.work_dir is not configured")
		return nil, nil
	}
	if _, ok, err := deps.Settings.Get(ctx, settings.KeySyncDefaults); err != nil {
		return nil, fmt.Errorf("read sync.defaults: %w", err)
	} else if !ok {
		logf("dubarr: sync worker disabled: sync.defaults is not configured")
		return nil, nil
	}

	// Execute lives behind the same service the HTTP API registers, but the
	// worker only needs the method: mount it on a throwaway mux.
	executor := syncjob.RegisterRoutes(http.NewServeMux(), syncjob.Dependencies{
		DB:       deps.Store.DB,
		Settings: deps.Settings,
		WorkDir:  paths.WorkDir,
	})

	rescanner, err := arrrescan.New(arrrescan.Deps{
		DB:      deps.Store.DB,
		Secrets: deps.Secrets,
	})
	if err != nil {
		return nil, fmt.Errorf("arr rescanner: %w", err)
	}

	// #48: release before the worker exists. The hold is state, not a timer, so
	// a job held when the appliance last stopped has to be re-projected against
	// the tags as they are now; otherwise it waits for an arr pass that may be
	// hours away. This is the same projection the poller runs after a pass.
	releaseHeldSyncJobs(ctx, deps.Store, deps.Settings, logf)

	worker, err := syncworker.New(syncworker.Dependencies{
		Store:     deps.Store,
		Settings:  deps.Settings,
		Executor:  executor,
		Muxer:     mux.New(mux.Dependencies{}),
		Rescanner: rescanner,
		Previewer: workerPreviewer(deps.Previewer),
		WorkDir:   paths.WorkDir,
		Interval:  deps.Interval,
		Logf:      logf,
		Errorf:    deps.Errorf,
	})
	if err != nil {
		return nil, fmt.Errorf("sync worker: %w", err)
	}
	return worker, nil
}

// releaseHeldSyncJobs runs one eligibility projection over the held sync jobs.
// It is called before the sync worker starts (boot, and a post-boot activation
// of the same wiring) so a job whose target is already tagged runs on the first
// drain instead of waiting for the next arr pass.
//
// A failure is logged and swallowed: an unreadable tag filter must not disable
// the worker, and the next pass re-projects.
func releaseHeldSyncJobs(ctx context.Context, st *store.Store, settingsStore *settings.Store, logf func(string, ...any)) {
	rule, err := loadGateRule(ctx, settingsStore)
	if err != nil {
		logf("dubarr: release held sync jobs: %v", err)
		return
	}
	n, err := st.ReleaseHeldJobs(ctx, arrsync.HeldEligible(rule))
	if err != nil {
		logf("dubarr: release held sync jobs: %v", err)
		return
	}
	if n > 0 {
		logf("dubarr: released %d held sync job(s) whose target is now eligible", n)
	}
}

// arrSyncWiring is the collaborator set for the M6-1 library poller.
type arrSyncWiring struct {
	Settings *settings.Store
	Store    *store.Store
	// Secrets reads arr.<kind>.api_key and re-encrypts it for arr_instances.
	Secrets arrsync.SecretStore
	// Interval overrides settings arr.options.poll_interval_sec. 0 reads the
	// setting; a negative value disables the poller (test seam, like the other
	// workers' Interval field).
	Interval time.Duration
	// Logf reports why the poller stays disabled, and carries the pass
	// start/finish lines. Nil means log.Printf.
	Logf func(format string, args ...any)
	// Debugf carries the per-cache-row detail. Nil keeps it silent.
	Debugf func(format string, args ...any)
	// AfterPass runs after each completed pass (scheduled or manual). The
	// queue uses it to retry its unmatched rows against the refreshed cache;
	// nil disables the hook.
	AfterPass func(context.Context)
}

// wireArrSync builds the M6-1 poller over the enabled arr.connections.
//
// It returns (nil, nil) — the documented "disabled" case — when no connection is
// enabled or the interval is not positive, so a fresh install serves the wizard
// and a deliberately disabled sync never starts a goroutine. The pass refreshes
// arr_library_cache; the manual search bridge and approvals read that table.
func wireArrSync(ctx context.Context, deps arrSyncWiring) (*arrsync.Poller, error) {
	logf := deps.Logf
	if logf == nil {
		logf = log.Printf
	}
	if deps.Settings == nil || deps.Store == nil {
		return nil, errors.New("arr library sync needs the settings store and the database store")
	}
	if deps.Secrets == nil {
		return nil, errors.New("arr library sync needs the secret store for arr API keys")
	}

	conns, err := loadArrConnections(ctx, deps.Settings)
	if err != nil {
		return nil, err
	}
	enabled := 0
	for _, conn := range conns.Instances {
		if conn.Enabled && strings.TrimSpace(conn.BaseURL) != "" {
			enabled++
		}
	}
	if enabled == 0 {
		logf("dubarr: arr library sync disabled: no enabled arr instances")
		return nil, nil
	}

	interval := deps.Interval
	if interval == 0 {
		interval, err = loadArrSyncInterval(ctx, deps.Settings)
		if err != nil {
			return nil, err
		}
	}
	if interval <= 0 {
		logf("dubarr: arr library sync disabled: arr.options.poll_interval_sec is not positive")
		return nil, nil
	}

	poller, err := arrsync.New(arrsync.Deps{
		Store:     deps.Store,
		Settings:  deps.Settings,
		Secrets:   deps.Secrets,
		Interval:  interval,
		Logf:      logf,
		Debugf:    deps.Debugf,
		AfterPass: deps.AfterPass,
	})
	if err != nil {
		return nil, fmt.Errorf("arr library sync: %w", err)
	}
	return poller, nil
}

// loadArrConnections reads the seeded arr.connections section. A missing row
// means no instance is configured yet.
func loadArrConnections(ctx context.Context, st *settings.Store) (settings.ArrConnections, error) {
	raw, ok, err := st.Get(ctx, settings.KeyArrConnections)
	if err != nil {
		return settings.ArrConnections{}, fmt.Errorf("read arr.connections: %w", err)
	}
	if !ok {
		return settings.ArrConnections{}, nil
	}
	var conns settings.ArrConnections
	if err := json.Unmarshal(raw, &conns); err != nil {
		return settings.ArrConnections{}, fmt.Errorf("decode arr.connections: %w", err)
	}
	return conns, nil
}

// loadArrSyncInterval reads both per-product options sections and returns the
// shorter configured interval: that is the poll loop's wake cadence, while the
// loop itself re-reads both and runs each kind only when its own interval has
// elapsed. A missing section falls back to the settled DefaultInterval; a
// hand-edited non-positive or undecodable value is invalid and falls back the
// same way (the loop logs the section on its first read). Only an explicit
// non-positive deps.Interval disables the poller, which wireArrSync owns.
func loadArrSyncInterval(ctx context.Context, st *settings.Store) (time.Duration, error) {
	radarr, err := loadArrPollInterval(ctx, st, settings.KeyArrRadarrOptions)
	if err != nil {
		return 0, err
	}
	sonarr, err := loadArrPollInterval(ctx, st, settings.KeyArrSonarrOptions)
	if err != nil {
		return 0, err
	}
	if radarr < sonarr {
		return radarr, nil
	}
	return sonarr, nil
}

// loadArrPollInterval reads one product's poll interval. An unreadable store is
// an error; a missing, undecodable or non-positive section falls back to
// DefaultInterval so boot never invents "disabled" from a stored value.
func loadArrPollInterval(ctx context.Context, st *settings.Store, key string) (time.Duration, error) {
	raw, ok, err := st.Get(ctx, key)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", key, err)
	}
	if !ok {
		return arrsync.DefaultInterval, nil
	}
	var secs int
	switch key {
	case settings.KeyArrRadarrOptions:
		var opts settings.ArrRadarrOptions
		if err := json.Unmarshal(raw, &opts); err != nil {
			return arrsync.DefaultInterval, nil
		}
		secs = opts.PollIntervalSec
	case settings.KeyArrSonarrOptions:
		var opts settings.ArrSonarrOptions
		if err := json.Unmarshal(raw, &opts); err != nil {
			return arrsync.DefaultInterval, nil
		}
		secs = opts.PollIntervalSec
	}
	if secs <= 0 {
		return arrsync.DefaultInterval, nil
	}
	return time.Duration(secs) * time.Second, nil
}

// newVaultHook adapts vault.Writer to extract.VaultHook: one Write per extracted
// staged track, all sharing a Donor Group UUID so sibling tracks stay linked.
//
// Reuse entries are not written again: the approval already found an existing
// vault track for that language, so the hook only verifies it belongs to the same
// vault_media and uses it to birth the job. Archive-only approvals (no mux entry)
// archive what was extracted and return without a sync job.
//
// The job is created here, from the one mux entry (extracted or reused), with the
// queue row's force flag and matched library target. The gate is consulted at
// that birth (extract.BirthSyncJob): an eligible pair is born queued, an
// ineligible one born held with a reason and promoted later by the release
// projection.
func newVaultHook(writer *vault.Writer, st *store.Store, settingsStore *settings.Store) extract.VaultHook {
	return func(ctx context.Context, job store.ImportExtractionJob, tracks []extract.StagedTrack) (err error) {
		// The title comes from the cache row the approval named, never from a
		// survivor join or a neighbouring instance's row (#192.2). A movie has
		// no cache row id to read and needs no title.
		episodeTitle, err := st.EpisodeTitleForCacheRow(ctx, job.MatchedLibraryCacheID)
		if err != nil {
			return fmt.Errorf("queue row %d: resolve the episode title: %w", job.ID, err)
		}
		media, folder, stems, err := archivePlanFor(ctx, st, settingsStore, episodeTitle, job, tracks)
		if err != nil {
			return err
		}
		groupUUID, err := newDonorGroupUUID()
		if err != nil {
			return err
		}
		// One Vault Set per extraction job (ADR-0028): every track archived from
		// this donor joins the same set and the same group UUID, so a later
		// replacement treats the donor's tracks as one unit. A pure replacement
		// pass writes no new member and leaves the existing set untouched, so a
		// set is created only when at least one track is a new archive.
		var (
			setID   int64
			upgrade *vaultSetUpgrade
		)
		if job.ReplaceSetID > 0 {
			upgrade, err = beginVaultSetUpgrade(ctx, st, job, media, groupUUID)
			if err != nil {
				return err
			}
			setID = upgrade.newSetID
		} else {
			setID, err = archiveSetFor(ctx, st, job, media, groupUUID, tracks)
			if err != nil {
				return err
			}
			// One cleanup path for every failure after the set exists: a set
			// whose writes left it member-less is superseded, and a cleanup
			// failure is joined into the error instead of masking the original
			// cause.
			defer func() {
				if err == nil {
					return
				}
				// The failed request's ctx may already be cancelled; cleanup
				// still has to read and transition the set, so it gets its own
				// short budget that keeps the request's values.
				cleanupCtx, cancel := vaultSetCleanupContext(ctx)
				defer cancel()
				if cleanupErr := discardEmptyArchiveSet(cleanupCtx, st, setID); cleanupErr != nil {
					err = errors.Join(err, cleanupErr)
				}
			}()
		}
		staged := make(map[int]*vault.Entry, len(tracks))
		for i, track := range tracks {
			entry, err := writer.Write(ctx, vault.Request{
				StagedPath:         track.Path,
				BaseName:           stems[i],
				Folder:             folder,
				Language:           track.Language,
				Media:              media,
				SeasonNumber:       job.SeasonNumber,
				EpisodeNumber:      job.EpisodeNumber,
				GroupUUID:          groupUUID,
				SetID:              setID,
				Variant:            track.Variant,
				TrackRole:          track.Role,
				Codec:              track.Codec,
				Channels:           track.Channels,
				ChannelCount:       track.ChannelCount,
				BitrateBPS:         track.BitrateBPS,
				SampleRate:         track.SampleRate,
				SourceCodec:        track.SourceCodec,
				SourceChannelCount: track.SourceChannelCount,
				SourceFPS:          track.SourceFPS,
				DurationMS:         track.Duration.Milliseconds(),
				SourceReleaseName:  job.Filename,
				ImportQueueID:      job.ID,
				// A manual upgrade records the row it replaces at approval; the
				// writer swaps the bytes in place instead of archiving a second
				// track for the same language (ADR-0015).
				ReplaceTrackID: replaceTrackIDFor(job.SelectedTracks, track.StreamIndex),
				ReplaceSetID:   job.ReplaceSetID,
				// Actor and Reason stay empty: the approved queue row is the actor.
			})
			if entry != nil && upgrade != nil {
				// Write can return an entry with a staging-cleanup error after
				// the bytes and row are durable: count it as a write so a
				// later failure is treated as partial, not compensated.
				upgrade.writes++
			}
			if err != nil {
				if upgrade != nil {
					// writeNew publishes its destination before it records the
					// row, and a plain archive writes no vault_replacements
					// row, so a (nil, err) return can leave bytes that
					// CountPreparedVaultReplacementsForQueue cannot see. The destination this
					// track would occupy is the durable evidence; a lookup we
					// cannot complete counts as a write, so a failure is never
					// compensated over an artifact we could not rule out.
					if replaceTrackIDFor(job.SelectedTracks, track.StreamIndex) == 0 {
						checkCtx, cancel := vaultSetCleanupContext(ctx)
						published, checkErr := newMemberPublished(checkCtx, settingsStore, folder, track, stems[i])
						cancel()
						if checkErr != nil {
							err = errors.Join(err, checkErr)
						}
						if published || checkErr != nil {
							upgrade.writes++
						}
					}
					return upgrade.fail(ctx, st, fmt.Errorf("archive %s: %w", filepath.Base(track.Path), err))
				}
				return fmt.Errorf("archive %s: %w", filepath.Base(track.Path), err)
			}
			staged[track.StreamIndex] = entry
		}
		if upgrade != nil {
			if err := upgrade.finish(ctx, st, writer, job); err != nil {
				return upgrade.fail(ctx, st, err)
			}
		}

		mux := muxSelection(job.SelectedTracks)
		if mux == nil {
			// Archive-only: every selected track is a vault reference and nothing
			// is muxed. No sync job is born.
			return nil
		}

		var (
			vaultTrackID  int64
			vaultLangISO2 string
			muxRole       store.TrackRole
		)
		if mux.ReuseVaultTrackID != 0 {
			mediaID, err := st.EnsureVaultMedia(ctx, media)
			if err != nil {
				return fmt.Errorf("birth sync job for queue row %d: read vault media: %w", job.ID, err)
			}
			rec, ok, err := st.VaultTrackByID(ctx, mux.ReuseVaultTrackID)
			if err != nil {
				return fmt.Errorf("birth sync job for queue row %d: read reuse track: %w", job.ID, err)
			}
			if !ok {
				return fmt.Errorf("birth sync job for queue row %d: reuse vault track %d is gone", job.ID, mux.ReuseVaultTrackID)
			}
			if rec.VaultMediaID != mediaID {
				return fmt.Errorf("birth sync job for queue row %d: reuse vault track %d belongs to another media", job.ID, mux.ReuseVaultTrackID)
			}
			if !strings.EqualFold(rec.LangISO2, mux.LangISO2) {
				return fmt.Errorf("birth sync job for queue row %d: reuse vault track %d is %s, not %s",
					job.ID, mux.ReuseVaultTrackID, rec.LangISO2, mux.LangISO2)
			}
			vaultTrackID, vaultLangISO2 = rec.ID, rec.LangISO2
			muxRole = rec.TrackRole
		} else {
			entry, ok := staged[mux.StreamIndex]
			if !ok {
				return fmt.Errorf("birth sync job for queue row %d: no staged track for stream index %d", job.ID, mux.StreamIndex)
			}
			vaultTrackID, vaultLangISO2 = entry.ID, entry.LanguageISO2
			// The just-archived row is the authority on its role: the selection
			// JSON is not re-read once the row exists (ADR-0031).
			archived, ok, err := st.VaultTrackByID(ctx, vaultTrackID)
			if err != nil {
				return fmt.Errorf("birth sync job for queue row %d: read vault track %d: %w", job.ID, vaultTrackID, err)
			}
			if !ok {
				return fmt.Errorf("birth sync job for queue row %d: vault track %d is gone", job.ID, vaultTrackID)
			}
			muxRole = archived.TrackRole
		}
		// A reference-only row is a legal timing reference but never a mux
		// source: the birth fails the queue row loudly instead of muxing it.
		if muxRole.Effective() == store.TrackRoleReference {
			return fmt.Errorf("birth sync job for queue row %d: vault track %d is reference-only and cannot be a mux source", job.ID, vaultTrackID)
		}

		// A birth failure fails the queue row instead of leaving an archived
		// track with no job to mux it: the intent was approved, and a silent
		// half-import would only surface as a dub nobody can find.
		rule, err := loadGateRule(ctx, settingsStore)
		if err != nil {
			return fmt.Errorf("birth sync job for queue row %d: %w", job.ID, err)
		}
		if _, err := extract.BirthSyncJob(ctx, st, rule, job, vaultTrackID, vaultLangISO2); err != nil {
			return err
		}
		return nil
	}
}

// vaultSetUpgrade is the in-flight whole-set replacement: the old set moving to
// retiring, the new set installing, and the members the donor does not supply.
// It is constructed before the first write so a failure can be classified as
// compensated (no write landed) or unprovable (a partial set was written).
type vaultSetUpgrade struct {
	oldSet   store.VaultSetRecord
	newSetID int64
	jobID    int64
	missing  []store.VaultTrackRecord
	writes   int
}

// vaultSetUpgradeRetireReason is the audit reason for a member a whole-set
// upgrade retires because the donor does not supply it.
const vaultSetUpgradeRetireReason = "whole-set upgrade: the donor does not supply this member"

// beginVaultSetUpgrade creates the new installing set and moves the old set to
// retiring (ADR-0028). The new set is created first: a failure before any write
// then only has to return the old set to active and abandon the empty new set.
func beginVaultSetUpgrade(ctx context.Context, st *store.Store, job store.ImportExtractionJob, media store.VaultMediaRecord, groupUUID string) (*vaultSetUpgrade, error) {
	old, found, err := st.VaultSetByID(ctx, job.ReplaceSetID)
	if err != nil {
		return nil, fmt.Errorf("queue row %d: read the set being replaced: %w", job.ID, err)
	}
	if !found {
		return nil, fmt.Errorf("queue row %d: the set being replaced %d does not exist", job.ID, job.ReplaceSetID)
	}
	if old.State != store.VaultSetActive {
		return nil, fmt.Errorf("queue row %d: vault set %d is %s, not active", job.ID, old.ID, old.State)
	}
	members, err := st.VaultSetMembers(ctx, old.ID)
	if err != nil {
		return nil, fmt.Errorf("queue row %d: read members of vault set %d: %w", job.ID, old.ID, err)
	}
	supplied := make(map[int64]bool, len(job.SelectedTracks))
	for _, track := range job.SelectedTracks {
		if track.ReplaceVaultTrackID > 0 {
			supplied[track.ReplaceVaultTrackID] = true
		}
	}
	missing := make([]store.VaultTrackRecord, 0, len(members))
	for _, member := range members {
		if !supplied[member.ID] {
			missing = append(missing, member)
		}
	}
	if len(missing) > 0 && !job.RetireUnsupplied {
		return nil, fmt.Errorf("queue row %d: the donor does not supply %d member(s) of vault set %d and retire_missing was not approved",
			job.ID, len(missing), old.ID)
	}

	mediaID, err := st.EnsureVaultMedia(ctx, media)
	if err != nil {
		return nil, fmt.Errorf("queue row %d: record the vault media before the new set: %w", job.ID, err)
	}
	newSet, err := st.CreateVaultSet(ctx, store.VaultSetCreate{
		GroupUUID:     groupUUID,
		VaultMediaID:  mediaID,
		SeasonNumber:  job.SeasonNumber,
		EpisodeNumber: job.EpisodeNumber,
		State:         store.VaultSetInstalling,
		ImportQueueID: job.ID,
		DonorLabel:    job.Filename,
	})
	if err != nil {
		return nil, fmt.Errorf("queue row %d: create the new vault set: %w", job.ID, err)
	}
	moved, err := st.TransitionVaultSet(ctx, old.ID, store.VaultSetRetiring)
	if err != nil {
		return nil, errors.Join(
			fmt.Errorf("queue row %d: start retiring vault set %d: %w", job.ID, old.ID, err),
			abandonNewVaultSet(ctx, st, newSet.ID))
	}
	if !moved {
		return nil, errors.Join(
			fmt.Errorf("queue row %d: vault set %d could not move to retiring", job.ID, old.ID),
			abandonNewVaultSet(ctx, st, newSet.ID))
	}
	return &vaultSetUpgrade{
		oldSet:   old,
		newSetID: newSet.ID,
		jobID:    job.ID,
		missing:  missing,
	}, nil
}

// abandonNewVaultSet supersedes the empty installing set a failed upgrade
// created. It reuses the archive cleanup so a set that already has a member is
// left for the partial-failure path, and a set already superseded is the end
// state this cleanup wanted. Cleanup gets its own budget because the request
// that failed may have a cancelled context.
func abandonNewVaultSet(ctx context.Context, st *store.Store, setID int64) error {
	cleanupCtx, cancel := vaultSetCleanupContext(ctx)
	defer cancel()
	return discardEmptyArchiveSet(cleanupCtx, st, setID)
}

// finish completes the upgrade: retire the members the operator agreed to lose,
// then move the old set to superseded and the new set to active. Archive-only
// upgrades call it too, so the set lifecycle never depends on a mux being born.
func (u *vaultSetUpgrade) finish(ctx context.Context, st *store.Store, writer *vault.Writer, job store.ImportExtractionJob) error {
	if job.RetireUnsupplied {
		for _, member := range u.missing {
			if err := writer.RetireTrack(ctx, member.ID, vaultSetUpgradeRetireReason, ""); err != nil {
				return fmt.Errorf("retire unsupplied member %d (%s/%s): %w",
					member.ID, member.LangISO2, member.Variant, err)
			}
		}
	}
	if _, err := st.TransitionVaultSet(ctx, u.oldSet.ID, store.VaultSetSuperseded); err != nil {
		return fmt.Errorf("supersede the replaced vault set %d: %w", u.oldSet.ID, err)
	}
	moved, err := st.TransitionVaultSet(ctx, u.newSetID, store.VaultSetActive)
	if err != nil {
		return fmt.Errorf("activate the new vault set %d: %w", u.newSetID, err)
	}
	if !moved {
		return fmt.Errorf("new vault set %d could not move to active", u.newSetID)
	}
	return nil
}

// fail settles a failed upgrade. Before any write the old set can be returned to
// active and the empty new set abandoned; after a write the state cannot be
// undone, so both sets are marked needs_attention for the operator and the
// report. Cleanup gets its own context budget so a cancelled request can still
// record the outcome.
func (u *vaultSetUpgrade) fail(ctx context.Context, st *store.Store, cause error) error {
	cleanupCtx, cancel := vaultSetCleanupContext(ctx)
	defer cancel()

	errs := []error{cause}
	// A write can return nil with an error after its bytes and prepared
	// vault_replacements row are durable. Counting the open rows for this queue
	// row is the proof that nothing was written; entry != nil is not. If the
	// count itself fails, assume a write may have landed: compensating on an
	// unproven empty set would reactivate the old set over new bytes and strand
	// the track on a digest no later write can match.
	prepared, countErr := st.CountPreparedVaultReplacementsForQueue(cleanupCtx, u.jobID)
	if countErr != nil {
		errs = append(errs, fmt.Errorf("count prepared vault replacements for queue row %d: %w", u.jobID, countErr))
		prepared = 1
	}
	if u.writes == 0 && prepared == 0 {
		if _, err := st.TransitionVaultSet(cleanupCtx, u.oldSet.ID, store.VaultSetActive); err != nil &&
			!errors.Is(err, store.ErrVaultSetNotFound) {
			errs = append(errs, fmt.Errorf("return vault set %d to active: %w", u.oldSet.ID, err))
		}
		if _, err := st.TransitionVaultSet(cleanupCtx, u.newSetID, store.VaultSetSuperseded); err != nil &&
			!errors.Is(err, store.ErrVaultSetNotFound) {
			errs = append(errs, fmt.Errorf("abandon the new vault set %d: %w", u.newSetID, err))
		}
		return errors.Join(errs...)
	}
	reason := fmt.Sprintf("whole-set upgrade from set %d failed after %d write(s) and %d prepared replacement(s): %v",
		u.oldSet.ID, u.writes, prepared, cause)
	for _, id := range []int64{u.oldSet.ID, u.newSetID} {
		if err := st.MarkVaultSetNeedsAttention(cleanupCtx, id, reason); err != nil &&
			!errors.Is(err, store.ErrVaultSetState) && !errors.Is(err, store.ErrVaultSetNotFound) {
			errs = append(errs, fmt.Errorf("mark vault set %d needs_attention: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// newMemberPublished reports whether the destination a new-language member
// would occupy exists. writeNew renames the bytes there before recording the
// audio_tracks row, so a published file is durable evidence of a write even
// when Write returned no entry. A path that cannot be resolved is an error,
// which the caller treats as evidence rather than absence.
func newMemberPublished(ctx context.Context, settingsStore *settings.Store, folder string, track extract.StagedTrack, stem string) (bool, error) {
	cfg, err := loadWriteNaming(ctx, settingsStore)
	if err != nil {
		return false, fmt.Errorf("read vault naming to check a failed new member: %w", err)
	}
	if strings.TrimSpace(cfg.vaultDir) == "" {
		return false, errors.New("storage.paths.vault_dir is not configured to check a failed new member")
	}
	iso2 := probe.ISO639_1(track.Language)
	if iso2 == "" {
		return false, fmt.Errorf("language %q has no ISO 639-1 code to check a failed new member", track.Language)
	}
	finalPath := naming.VaultPath(
		filepath.Join(cfg.vaultDir, filepath.FromSlash(strings.TrimSpace(folder))),
		naming.Track{LangISO2: iso2},
		stem,
	)
	info, err := os.Stat(finalPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("check failed new member %s: %w", finalPath, err)
	}
	return info.Mode().IsRegular(), nil
}

// archiveSetFor creates the one active Vault Set an extraction job writes into
// (ADR-0028). It returns 0 for a pass that only replaces existing rows: a
// replacement keeps its row's set until whole-set replacement lands, so no
// empty set is created. The set is created before the first write so every
// track from the donor shares its id and one group UUID.
func archiveSetFor(ctx context.Context, st *store.Store, job store.ImportExtractionJob, media store.VaultMediaRecord, groupUUID string, tracks []extract.StagedTrack) (int64, error) {
	needsSet := false
	for _, track := range tracks {
		if replaceTrackIDFor(job.SelectedTracks, track.StreamIndex) == 0 {
			needsSet = true
			break
		}
	}
	if !needsSet {
		return 0, nil
	}
	mediaID, err := st.EnsureVaultMedia(ctx, media)
	if err != nil {
		return 0, fmt.Errorf("queue row %d: record the vault media before the set: %w", job.ID, err)
	}
	set, err := st.CreateVaultSet(ctx, store.VaultSetCreate{
		GroupUUID:     groupUUID,
		VaultMediaID:  mediaID,
		SeasonNumber:  job.SeasonNumber,
		EpisodeNumber: job.EpisodeNumber,
		State:         store.VaultSetActive,
		ImportQueueID: job.ID,
		DonorLabel:    job.Filename,
	})
	if err != nil {
		return 0, fmt.Errorf("queue row %d: create the vault set: %w", job.ID, err)
	}
	return set.ID, nil
}

// vaultSetCleanupContext derives the post-failure cleanup budget from ctx while
// keeping its values. context.WithoutCancel drops the request's cancellation and
// deadline, so a request that failed because its ctx was cancelled can still
// read and transition the set it leaves behind.
func vaultSetCleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), vaultSetCleanupTimeout)
}

// discardEmptyArchiveSet supersedes a set this hook created when its writes
// left it with no member. A set that already holds a member is left alone:
// superseded is refused while the set is not member-less, and the rows already
// written must stay accounted for. A set id of 0 (a pure replacement pass) has
// nothing to clean up. A set already superseded by another cleanup is the
// desired end state, not a failure. The returned error names the cleanup
// failure so the hook can join it rather than masking the failure that
// triggered it.
func discardEmptyArchiveSet(ctx context.Context, st *store.Store, setID int64) error {
	if setID == 0 {
		return nil
	}
	members, err := st.VaultSetMembers(ctx, setID)
	if err != nil {
		return fmt.Errorf("read members of vault set %d: %w", setID, err)
	}
	if len(members) > 0 {
		return nil
	}
	moved, err := st.TransitionVaultSet(ctx, setID, store.VaultSetSuperseded)
	if errors.Is(err, store.ErrVaultSetNotFound) {
		// The set is already gone: there is nothing left to supersede.
		return nil
	}
	if err != nil {
		return fmt.Errorf("supersede empty vault set %d: %w", setID, err)
	}
	if !moved {
		// A concurrent cleanup already superseded the set: the end state is
		// the one this cleanup wanted.
		return nil
	}
	return nil
}

// replaceTrackIDFor returns the vault track the operator chose to replace for
// this stream, or 0 when the approval is an ordinary archive.
func replaceTrackIDFor(tracks []store.ImportTrackSelection, streamIndex int) int64 {
	for i := range tracks {
		if tracks[i].StreamIndex == streamIndex {
			return tracks[i].ReplaceVaultTrackID
		}
	}
	return 0
}

// muxSelection returns the one selection entry marked for muxing, or nil for an
// archive-only approval.
func muxSelection(tracks []store.ImportTrackSelection) *store.ImportTrackSelection {
	for i := range tracks {
		if tracks[i].Mux {
			return &tracks[i]
		}
	}
	return nil
}

// vaultMediaFor derives the vault catalogue row from the queue row's matched
// arr target. An unmatched donor cannot be catalogued and fails the row with a
// reason rather than archiving anonymously. The folder hint is filled in by
// archivePlanFor.
func vaultMediaFor(job store.ImportExtractionJob) (store.VaultMediaRecord, error) {
	title := strings.TrimSpace(job.Title)
	if title == "" {
		return store.VaultMediaRecord{}, fmt.Errorf("queue row %d has no matched library target", job.ID)
	}
	var mediaType string
	switch job.MediaType {
	case "movie":
		mediaType = "movie"
	case "episode":
		mediaType = "series"
	default:
		return store.VaultMediaRecord{}, fmt.Errorf("queue row %d has unsupported media type %q", job.ID, job.MediaType)
	}
	return store.VaultMediaRecord{
		MediaType:            mediaType,
		Title:                title,
		Year:                 job.Year,
		TMDBID:               job.TMDBID,
		TVDBID:               job.TVDBID,
		OriginalLanguageISO2: job.OriginalLanguage,
	}, nil
}

// writeNaming is what the write path reads from settings: the archive templates
// and the vault folder so a root that overlaps it is skipped instead of being
// projected into. Roots are not a setting: they come from the arr mirror.
type writeNaming struct {
	movie    naming.Template
	episode  naming.Template
	vaultDir string
}

// loadWriteNaming reads vault.naming once for one archive hook call. A missing
// section keeps the shipped defaults; an unreadable or invalid row is an error,
// because archiving with a name nobody configured is worse than failing the
// queue row with a reason.
func loadWriteNaming(ctx context.Context, settingsStore *settings.Store) (writeNaming, error) {
	var out writeNaming
	movie, err := naming.Parse(settings.DefaultMovieTemplate)
	if err != nil {
		return out, fmt.Errorf("default movie template: %w", err)
	}
	episode, err := naming.Parse(settings.DefaultEpisodeTemplate)
	if err != nil {
		return out, fmt.Errorf("default episode template: %w", err)
	}
	out.movie, out.episode = movie, episode
	if settingsStore == nil {
		return out, nil
	}

	if raw, ok, err := settingsStore.Get(ctx, settings.KeyVaultNaming); err != nil {
		return out, fmt.Errorf("read %s: %w", settings.KeyVaultNaming, err)
	} else if ok {
		var section settings.VaultNaming
		if err := json.Unmarshal(raw, &section); err != nil {
			return out, fmt.Errorf("read %s: %w", settings.KeyVaultNaming, err)
		}
		if out.movie, err = naming.Parse(section.MovieTemplate); err != nil {
			return out, fmt.Errorf("%s.movie_template: %w", settings.KeyVaultNaming, err)
		}
		if out.episode, err = naming.Parse(section.EpisodeTemplate); err != nil {
			return out, fmt.Errorf("%s.episode_template: %w", settings.KeyVaultNaming, err)
		}
	}

	if raw, ok, err := settingsStore.Get(ctx, settings.KeyStoragePaths); err != nil {
		return out, fmt.Errorf("read %s: %w", settings.KeyStoragePaths, err)
	} else if ok {
		var paths settings.StoragePaths
		if err := json.Unmarshal(raw, &paths); err != nil {
			return out, fmt.Errorf("read %s: %w", settings.KeyStoragePaths, err)
		}
		out.vaultDir = paths.VaultDir
	}
	return out, nil
}

// archivePlanFor derives the vault media row, the vault-relative folder and one
// template-rendered stem per staged track. episodeTitle is resolved by the
// caller from the queue row's matched cache id (#192.2); passing the string
// keeps this function free of a database. The folder comes from the arr target
// path under the library roots the mirror recorded (ADR-0025), with a root that
// overlaps the vault skipped; a target that cannot be projected archives at the
// vault root (decision 4), never blocks the archive. An unreadable root list is
// an error rather than an empty one: it would silently file every track at the
// vault root.
func archivePlanFor(
	ctx context.Context,
	st *store.Store,
	settingsStore *settings.Store,
	episodeTitle string,
	job store.ImportExtractionJob,
	tracks []extract.StagedTrack,
) (store.VaultMediaRecord, string, []string, error) {
	media, err := vaultMediaFor(job)
	if err != nil {
		return store.VaultMediaRecord{}, "", nil, err
	}
	cfg, err := loadWriteNaming(ctx, settingsStore)
	if err != nil {
		return store.VaultMediaRecord{}, "", nil, fmt.Errorf("queue row %d: %w", job.ID, err)
	}
	roots, err := st.DistinctLibraryRoots(ctx)
	if err != nil {
		return store.VaultMediaRecord{}, "", nil, fmt.Errorf("queue row %d: read library roots: %w", job.ID, err)
	}

	folder := ""
	if projection, failure := vaultpath.Folder(cfg.vaultDir, job.TargetVideoPath, job.MediaFolderPath, roots); failure == vaultpath.FailureNone {
		folder = projection.Folder
		media.FolderPath = projection.TitleFolder
	}

	tmpl := cfg.movie
	if media.MediaType == "series" {
		tmpl = cfg.episode
	}
	stems := make([]string, len(tracks))
	for i, track := range tracks {
		// The writer normalizes an empty variant to "standard" before storing
		// it; the stem renders the same value so the name and the row agree.
		variant := strings.TrimSpace(track.Variant)
		if variant == "" {
			variant = "standard"
		}
		tr := naming.Track{
			Title:        media.Title,
			Year:         media.Year,
			Variant:      variant,
			Codec:        track.Codec,
			Channels:     track.Channels,
			LangISO2:     track.Language,
			EpisodeTitle: episodeTitle,
			TMDBID:       int(job.TMDBID),
			TVDBID:       int(job.TVDBID),
			IMDBID:       job.IMDBID,
		}
		if job.SeasonNumber != nil {
			tr.Season = *job.SeasonNumber
		}
		if job.EpisodeNumber != nil {
			tr.Episode = *job.EpisodeNumber
		}
		stem, err := tmpl.Render(tr)
		if err != nil {
			return store.VaultMediaRecord{}, "", nil, fmt.Errorf("queue row %d: render the archive name: %w", job.ID, err)
		}
		stems[i] = stem
	}
	return media, folder, stems, nil
}

// newDonorGroupUUID returns a random hex id linking the tracks archived from
// one donor (GLOSSARY "Donor Group").
func newDonorGroupUUID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate donor group uuid: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

// loadStoragePaths reads the seeded storage.paths section. A missing row means
// the wizard has not run yet and yields the zero value (no watch dir).
func loadStoragePaths(ctx context.Context, st *settings.Store) (settings.StoragePaths, error) {
	raw, ok, err := st.Get(ctx, settings.KeyStoragePaths)
	if err != nil {
		return settings.StoragePaths{}, fmt.Errorf("read storage.paths: %w", err)
	}
	if !ok {
		return settings.StoragePaths{}, nil
	}
	var paths settings.StoragePaths
	if err := json.Unmarshal(raw, &paths); err != nil {
		return settings.StoragePaths{}, fmt.Errorf("decode storage.paths: %w", err)
	}
	return paths, nil
}

// loadGateRule converts target.tag_filter into the gate rule, falling back to
// the seeded default when the section is missing or unreadable.
func loadGateRule(ctx context.Context, st *settings.Store) (gate.Rule, error) {
	raw, ok, err := st.Get(ctx, settings.KeyTargetTagFilter)
	if err != nil {
		return gate.Rule{}, fmt.Errorf("read target.tag_filter: %w", err)
	}
	if !ok {
		return gate.RuleFromTagFilter(defaultTagFilter()), nil
	}
	var tf settings.TargetTagFilter
	if err := json.Unmarshal(raw, &tf); err != nil {
		return gate.Rule{}, fmt.Errorf("decode target.tag_filter: %w", err)
	}
	return gate.RuleFromTagFilter(tf), nil
}

// defaultTagFilter is the seeded target.tag_filter, used when the row is
// absent (fresh DATA_DIR before Seed, e.g. a hand-built test store).
func defaultTagFilter() settings.TargetTagFilter {
	tf, _ := settings.Defaults("")[settings.KeyTargetTagFilter].(settings.TargetTagFilter)
	return tf
}

// watchSettingsProvider is the watch scanner's live settings source. Every
// call re-reads watch.options, so editing scan_interval_sec or
// stability_check_interval_sec in the UI changes the cadence on the scanner's
// next iteration — no restart (the #53 class of bug).
type watchSettingsProvider struct {
	settings *settings.Store
}

// watchOptions reads and decodes the current watch.options section, falling
// back to the seeded defaults when the row is absent (a hand-built store
// before Seed).
func (p watchSettingsProvider) watchOptions() (settings.WatchOptions, error) {
	raw, ok, err := p.settings.Get(context.Background(), settings.KeyWatchOptions)
	if err != nil {
		return settings.WatchOptions{}, fmt.Errorf("read watch.options: %w", err)
	}
	if !ok {
		return defaultWatchOptions(), nil
	}
	var opts settings.WatchOptions
	if err := json.Unmarshal(raw, &opts); err != nil {
		return settings.WatchOptions{}, fmt.Errorf("decode watch.options: %w", err)
	}
	return opts, nil
}

// ScanInterval implements watch.OptionsProvider.
//
// A non-positive stored value cannot come from the API (validation enforces
// 1..3600), so it means a hand-written or restored row: it falls back to
// watch.DefaultInterval, which is pinned equal to the seeded settings default
// (watch.TestDefaultIntervalMatchesSettingsDefault), so the fallback lane and
// every UI surface state the same cadence.
func (p watchSettingsProvider) ScanInterval() (time.Duration, error) {
	opts, err := p.watchOptions()
	if err != nil {
		return 0, err
	}
	if opts.ScanIntervalSec <= 0 {
		return watch.DefaultInterval, nil
	}
	return time.Duration(opts.ScanIntervalSec) * time.Second, nil
}

// StabilityWindow implements watch.OptionsProvider. A non-positive stored
// value is clamped to the settled 4 s default rather than disabling the
// stability gate: settings validation rejects it, but a hand-written row must
// not make the scanner enqueue a file mid-copy.
func (p watchSettingsProvider) StabilityWindow() (time.Duration, error) {
	opts, err := p.watchOptions()
	if err != nil {
		return 0, err
	}
	if opts.StabilityCheckIntervalSec <= 0 {
		return watch.DefaultStabilityWindow, nil
	}
	return time.Duration(opts.StabilityCheckIntervalSec) * time.Second, nil
}

// defaultWatchOptions is the seeded watch.options value, used when the row is
// absent (fresh DATA_DIR before Seed, e.g. a hand-built test store).
func defaultWatchOptions() settings.WatchOptions {
	opts, _ := settings.Defaults("")[settings.KeyWatchOptions].(settings.WatchOptions)
	return opts
}

// Handler exposes the server's handler — the root mux behind the security
// header middleware — so tests exercise the same chain the listener serves.
func (s *server) Handler() http.Handler { return s.http.Handler }

// Close stops the HTTP server, the watch loop and releases the database handle.
// It is safe to call more than once.
//
// Ordering matters (issue #62): the HTTP server is shut down and Serve is
// allowed to finish before the store is closed. Serve returns as soon as the
// listener closes, which happens before the last in-flight handler has run, so
// stopping the store first would let a running handler query a closed pool.
// Shutdown is bounded by shutdownTimeout, so a wedged handler delays — but never
// blocks — the release; once the window expires the handler only sees a
// closed-database error, never a nil handle.
func (s *server) Close() error {
	s.closeOnce.Do(func() {
		if s.sup != nil {
			s.sup.Stop()
		}
		s.stopHTTP()
		if s.logs != nil {
			if err := s.logs.Close(); err != nil && s.closeErr == nil {
				s.closeErr = err
			}
		}
		if s.store != nil {
			if err := s.store.Close(); err != nil && s.closeErr == nil {
				s.closeErr = err
			}
		}
	})
	return s.closeErr
}

// stopHTTP gracefully stops the HTTP server, bounded by shutdownTimeout, and
// waits until Serve has returned so no handler is still executing when the
// caller releases the store. It is a no-op when Serve never ran.
func (s *server) stopHTTP() {
	s.serveMu.Lock()
	done := s.serveDone
	s.serveMu.Unlock()
	if done == nil || s.http == nil {
		return
	}
	shutCtx, shutCancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer shutCancel()
	_ = s.http.Shutdown(shutCtx)
	<-done
}

// Serve binds cfg.Listen, reports the bound address through onListen and blocks
// until ctx is cancelled or the server fails. Cancellation triggers a bounded
// graceful shutdown; ErrServerClosed is reported as success.
func (s *server) Serve(ctx context.Context, onListen func(addr string)) error {
	// Register the completion channel before listening: Close consults it to
	// stop the HTTP server first and wait for handlers, and must not observe a
	// half-started server (nil) after the listener is accepting.
	done := make(chan struct{})
	s.serveMu.Lock()
	s.serveDone = done
	s.serveMu.Unlock()
	defer close(done)

	ln, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen %s: %w", s.cfg.Listen, err)
	}
	addr := ln.Addr().String()
	s.http.Addr = addr
	if onListen != nil {
		onListen(addr)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer shutCancel()
		_ = s.http.Shutdown(shutCtx)
	}()

	err = s.http.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	// Always wait for the graceful shutdown to drain in-flight handlers before
	// returning: http.Serve returns when the listener closes, which is earlier
	// than the last handler. Close relies on this to release the store only
	// after the HTTP server has stopped (issue #62).
	cancel()
	<-stopped
	return err
}

// newSPAHandler serves the embedded SPA from root (backend/web). Unknown
// non-API paths fall back to index.html so client-side routes deep-link, while
// /api/* misses stay 404.
func newSPAHandler(root fs.FS) (http.Handler, error) {
	index, err := fs.ReadFile(root, "index.html")
	if err != nil {
		return nil, fmt.Errorf("embedded index.html: %w", err)
	}
	files := http.FileServerFS(root)

	serveIndex := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(index)
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api" {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name == "" || name == "." {
			serveIndex(w, r)
			return
		}
		if info, statErr := fs.Stat(root, name); statErr == nil && !info.IsDir() {
			files.ServeHTTP(w, r)
			return
		}
		serveIndex(w, r)
	}), nil
}

// browserURL turns a listen address into a URL a desktop browser can open.
func browserURL(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "http://" + addr
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// openBrowser launches xdg-open detached. Failure is non-fatal: the URL is
// printed either way.
func openBrowser(url string) error {
	cmd := exec.Command("xdg-open", url)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// run executes the command as the real CLI: SIGINT/SIGTERM cancel the server.
func run(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runContext(ctx, args, stdout, stderr)
}

// runContext executes the command until ctx is cancelled. It returns the exit
// code so tests can drive the whole lifecycle without sending signals.
func runContext(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "rekey" {
		return runRekey(args[1:], stdout, stderr)
	}
	cfg, err := parseFlags(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			writeUsage(stdout)
			return 0
		}
		fmt.Fprintf(stderr, "dubarr: %v\n", err)
		return 2
	}

	srv, err := newServerFn(cfg)
	if err != nil {
		fmt.Fprintf(stderr, "dubarr: %v\n", err)
		return 1
	}
	defer func() {
		if cerr := srv.Close(); cerr != nil {
			fmt.Fprintf(stderr, "dubarr: close: %v\n", cerr)
		}
	}()

	fmt.Fprintf(stdout, "dubarr: data-dir=%s version=%s\n", cfg.DataDir, version)

	err = srv.Serve(ctx, func(addr string) {
		fmt.Fprintf(stdout, "dubarr: listening on http://%s\n", addr)
		if cfg.Desktop {
			url := browserURL(addr)
			if oerr := openBrowser(url); oerr != nil {
				fmt.Fprintf(stderr, "dubarr: could not open browser: %v\n", oerr)
			}
		}
	})
	if err != nil {
		fmt.Fprintf(stderr, "dubarr: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, "dubarr: shut down")
	return 0
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
