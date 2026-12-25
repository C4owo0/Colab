package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/media-vault/backend/internal/api"
	"github.com/media-vault/backend/internal/cache"
	"github.com/media-vault/backend/internal/config"
	"github.com/media-vault/backend/internal/credstore"
	"github.com/media-vault/backend/internal/drive"
	"github.com/media-vault/backend/internal/embedder"
	"github.com/media-vault/backend/internal/r2"
	"github.com/media-vault/backend/internal/store"
	"github.com/media-vault/backend/internal/webui"
	"github.com/media-vault/backend/internal/winservice"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "serve":
			runServe(os.Args[2:])
			return
		case "auth":
			runAuth(os.Args[2:])
			return
		case "migrate":
			runMigrate(os.Args[2:])
			return
		case "backup":
			runBackup(os.Args[2:])
			return
		case "service":
			runServiceCmd(os.Args[2:])
			return
		case "help", "-h", "--help":
			printUsage()
			return
		}
	}
	runServe(os.Args[1:])
}

func printUsage() {
	fmt.Println(`Media Vault Server (Private Localhost Media Library)

Usage:
  vault-server [serve] [-env .env] [-demo]
  vault-server auth [-env .env] [-export-colab token.json]
  vault-server migrate [-env .env] [-dir db/migrations]
  vault-server backup [-env .env]
  vault-server service install [-env .env] [-user .\YourUser -password ...]
  vault-server service uninstall`)
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	envPath := fs.String("env", "", "path to .env file")
	demoFlag := fs.Bool("demo", false, "run with in-memory demo dataset (no Postgres/Drive/R2 required)")
	listenFlag := fs.String("listen", "", "override listen address (default 127.0.0.1:8787)")
	_ = fs.Parse(args)

	cfg := config.Load(*envPath)
	if *demoFlag {
		cfg.DemoMode = true
	}
	if *listenFlag != "" {
		cfg.ListenAddr = *listenFlag
	}

	startServer := func(ctx context.Context) error {
		var repo store.Repository
		var err error
		if cfg.DemoMode || cfg.DatabaseURL == "" {
			if !cfg.DemoMode {
				log.Printf("[startup] DATABASE_URL not set; starting in DEMO mode (set DATABASE_URL or use -demo)")
			}
			repo = store.NewDemoMemStore()
		} else {
			repo, err = store.NewPGStore(ctx, cfg.DatabaseURL)
			if err != nil {
				return err
			}
		}
		defer repo.Close()

		var signer cache.URLSigner
		if cfg.R2Enabled() {
			p, err := r2.NewPresigner(cfg.R2Endpoint, cfg.R2Bucket, cfg.R2AccessKeyID, cfg.R2SecretAccessKey, cfg.R2PresignTTL)
			if err != nil {
				return fmt.Errorf("init R2 presigner: %w", err)
			}
			signer = p
			log.Printf("[startup] R2 presigner enabled for bucket=%s (ttl=%s)", cfg.R2Bucket, cfg.R2PresignTTL)
		}

		cStore := credstore.NewDefaultStore(cfg.GoogleTokenFile)
		driveClient := drive.NewClient(cfg.GoogleClientID, cfg.GoogleClientSecret, cfg.GoogleTokenTarget, cStore)
		if driveClient.HasCredentials() {
			log.Printf("[startup] Google Drive OAuth credentials loaded from %s", cStore.BackendName())
		}

		emb := embedder.NewHFEmbedder(cfg.HFAPIToken, cfg.HFEmbedModel, cfg.HFEmbedURL)
		libCache := cache.New(signer)

		uiAssets, err := webui.Assets()
		if err != nil {
			log.Printf("[startup] embedded UI unavailable: %v", err)
		}

		srv := api.NewServer(repo, libCache, driveClient, signer, emb, uiAssets)
		if err := srv.ReloadCache(ctx); err != nil {
			return fmt.Errorf("initial cache load failed: %w", err)
		}
		mCnt, tCnt, pCnt, cCnt, _ := libCache.Stats()
		log.Printf("[startup] RAM cache loaded: %d media, %d tags (%d pending), %d collections (mode=%s)", mCnt, tCnt, pCnt, cCnt, repo.Mode())

		// Live cache sync via Postgres LISTEN/NOTIFY (debounced) + optional periodic poll.
		// On Neon Postgres Free, both default to disabled so compute scales to zero after 5 min idle.
		triggerCh := make(chan struct{}, 1)
		if cfg.DisablePGListen {
			log.Printf("[startup] Postgres LISTEN/NOTIFY disabled (scale-to-zero friendly; use Sync button or POST /api/cache/refresh after Colab runs)")
		} else {
			go repo.ListenChanges(ctx, func(_ string) {
				select {
				case triggerCh <- struct{}{}:
				default:
				}
			})
		}
		if !cfg.DisablePGListen || cfg.CachePollSec > 0 {
			go func() {
				var ticker *time.Ticker
				var tickCh <-chan time.Time
				if cfg.CachePollSec > 0 {
					ticker = time.NewTicker(time.Duration(cfg.CachePollSec) * time.Second)
					tickCh = ticker.C
					defer ticker.Stop()
				}
				var debounceTimer *time.Timer
				var debounceCh <-chan time.Time
				for {
					select {
					case <-ctx.Done():
						if debounceTimer != nil {
							debounceTimer.Stop()
						}
						return
					case <-triggerCh:
						// Coalesce burst DB triggers into a single cache reload after 300ms quiet window.
						if debounceTimer == nil {
							debounceTimer = time.NewTimer(300 * time.Millisecond)
							debounceCh = debounceTimer.C
						} else {
							if !debounceTimer.Stop() {
								select {
								case <-debounceTimer.C:
								default:
								}
							}
							debounceTimer.Reset(300 * time.Millisecond)
						}
					case <-debounceCh:
						debounceCh = nil
						debounceTimer = nil
						if err := srv.ReloadCache(ctx); err != nil && ctx.Err() == nil {
							log.Printf("[cache] notify reload error: %v", err)
						}
					case <-tickCh:
						if err := srv.ReloadCache(ctx); err != nil && ctx.Err() == nil {
							log.Printf("[cache] poll reload error: %v", err)
						}
					}
				}
			}()
		}

		httpSrv := &http.Server{
			Addr:              cfg.ListenAddr,
			Handler:           srv.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
		}

		go func() {
			<-ctx.Done()
			shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = httpSrv.Shutdown(shutCtx)
		}()

		log.Printf("[startup] Media Vault listening on http://%s (localhost private)", cfg.ListenAddr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}

	if winservice.IsWindowsService() {
		if err := winservice.RunService(startServer); err != nil {
			log.Fatalf("windows service error: %v", err)
		}
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := startServer(ctx); err != nil {
		log.Fatalf("server error: %v", err)
	}
}

func runAuth(args []string) {
	fs := flag.NewFlagSet("auth", flag.ExitOnError)
	envPath := fs.String("env", "", "path to .env file")
	exportColab := fs.String("export-colab", "", "optional file path to write token JSON for Google Colab secrets")
	_ = fs.Parse(args)

	cfg := config.Load(*envPath)
	cStore := credstore.NewDefaultStore(cfg.GoogleTokenFile)
	driveClient := drive.NewClient(cfg.GoogleClientID, cfg.GoogleClientSecret, cfg.GoogleTokenTarget, cStore)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	tok, err := driveClient.RunInteractiveAuth(ctx, func(authURL string) {
		fmt.Println("Opening browser for Google Drive OAuth (scope: drive.file)...")
		fmt.Println("If the browser does not open automatically, visit:")
		fmt.Println(authURL)
		openBrowser(authURL)
	})
	if err != nil {
		log.Fatalf("OAuth failed: %v", err)
	}
	fmt.Printf("Saved OAuth token to %s (target=%s)\n", cStore.BackendName(), cfg.GoogleTokenTarget)

	if *exportColab != "" {
		raw, err := drive.ExportColabTokenJSON(tok)
		if err != nil {
			log.Fatalf("Failed to serialize colab token export: %v", err)
		}
		if err := os.WriteFile(*exportColab, raw, 0o600); err != nil {
			log.Fatalf("Failed to write colab token export: %v", err)
		}
		fmt.Printf("Exported Colab-compatible token JSON to %s (keep private!)\n", *exportColab)
	}
}

func runMigrate(args []string) {
	fs := flag.NewFlagSet("migrate", flag.ExitOnError)
	envPath := fs.String("env", "", "path to .env file")
	dir := fs.String("dir", "", "path to SQL migrations directory")
	_ = fs.Parse(args)

	cfg := config.Load(*envPath)
	if cfg.DatabaseURL == "" {
		log.Fatal("DATABASE_URL is required for migrate")
	}
	migDir := *dir
	if migDir == "" {
		migDir = cfg.MigrationsDir
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pg, err := store.NewPGStore(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("connect postgres: %v", err)
	}
	defer pg.Close()

	if err := pg.RunMigrations(ctx, migDir); err != nil {
		log.Fatalf("migration failed: %v", err)
	}
	fmt.Printf("Migrations from %s applied successfully.\n", migDir)
}

func runBackup(args []string) {
	fs := flag.NewFlagSet("backup", flag.ExitOnError)
	envPath := fs.String("env", "", "path to .env file")
	_ = fs.Parse(args)

	cfg := config.Load(*envPath)
	if cfg.DatabaseURL == "" {
		log.Fatal("DATABASE_URL is required for backup")
	}
	cStore := credstore.NewDefaultStore(cfg.GoogleTokenFile)
	driveClient := drive.NewClient(cfg.GoogleClientID, cfg.GoogleClientSecret, cfg.GoogleTokenTarget, cStore)
	if !driveClient.HasCredentials() {
		log.Fatal("Google Drive OAuth token missing; run `vault-server auth` first")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	// 1. Check Google Drive quota and warn if >= 85%
	if q, err := driveClient.GetStorageQuota(ctx); err == nil {
		fmt.Printf("Drive storage: %.2f GB / %.2f GB (%.1f%%)\n",
			float64(q.UsageBytes)/(1<<30), float64(q.LimitBytes)/(1<<30), q.UsedPercent)
		if q.Warning {
			fmt.Println("WARNING: Google Drive storage exceeds 85% capacity!")
		}
	}

	// 2. Stream pg_dump -> gzip -> Google Drive resumable upload (zero local temp files, no 5 MB multipart cap)
	folderID, err := driveClient.EnsureFolder(ctx, "Backups", "")
	if err != nil {
		log.Fatalf("ensure /Backups folder on Drive: %v", err)
	}
	filename := fmt.Sprintf("mediavault_%s.sql.gz", time.Now().UTC().Format("20060102_150405"))

	pr, pw := io.Pipe()
	dumpErrCh := make(chan error, 1)
	go func() {
		cmd := exec.CommandContext(ctx, "pg_dump", "--no-owner", "--no-acl", cfg.DatabaseURL)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		gw := gzip.NewWriter(pw)
		cmd.Stdout = gw
		runErr := cmd.Run()
		closeErr := gw.Close()
		if runErr != nil {
			err := fmt.Errorf("pg_dump failed: %w (%s)", runErr, stderr.String())
			_ = pw.CloseWithError(err)
			dumpErrCh <- err
			return
		}
		if closeErr != nil {
			err := fmt.Errorf("gzip close failed: %w", closeErr)
			_ = pw.CloseWithError(err)
			dumpErrCh <- err
			return
		}
		_ = pw.Close()
		dumpErrCh <- nil
	}()

	fileID, uploadedBytes, uploadErr := driveClient.UploadResumable(ctx, filename, folderID, "application/gzip", pr)
	_ = pr.Close()
	dumpErr := <-dumpErrCh
	if dumpErr != nil {
		log.Fatalf("backup dump failed: %v", dumpErr)
	}
	if uploadErr != nil {
		log.Fatalf("upload backup to Drive: %v", uploadErr)
	}
	fmt.Printf("Uploaded backup %s (%d bytes gzipped) to Drive /Backups (file_id=%s)\n", filename, uploadedBytes, fileID)
}

func runServiceCmd(args []string) {
	if len(args) == 0 {
		log.Fatal("usage: vault-server service [install|uninstall]")
	}
	switch args[0] {
	case "install":
		fs := flag.NewFlagSet("install", flag.ExitOnError)
		envPath := fs.String("env", ".env", "path to .env file")
		svcUser := fs.String("user", "", "Windows account to run the service under (e.g. .\\YourUser) so it can access your Windows Credential Manager")
		svcPass := fs.String("password", "", "Windows account password (required when -user is specified)")
		_ = fs.Parse(args[1:])
		if err := winservice.Install(*envPath, *svcUser, *svcPass); err != nil {
			log.Fatalf("service install failed: %v", err)
		}
		fmt.Printf("Installed Windows service %q. Start it with: Start-Service %s\n", winservice.ServiceName, winservice.ServiceName)
		if *svcUser == "" {
			fmt.Println("NOTE: Service installed under LocalSystem. Because Windows Credential Manager is per-user, either:")
			fmt.Println("  1) Reinstall with `-user .\\<YourWindowsUser> -password <YourPass>`, OR")
			fmt.Println("  2) Set GOOGLE_TOKEN_FILE=<absolute-path-to-token.json> in your .env file.")
		}
	case "uninstall":
		if err := winservice.Uninstall(); err != nil {
			log.Fatalf("service uninstall failed: %v", err)
		}
		fmt.Printf("Uninstalled Windows service %q.\n", winservice.ServiceName)
	default:
		log.Fatalf("unknown service action %q (use install or uninstall)", args[0])
	}
}

func openBrowser(u string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	_ = cmd.Start()
}
