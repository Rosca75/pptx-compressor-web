// =============================================================================
// main.go — Web server entry point for PPTX Compressor (web edition).
// =============================================================================
//
// The desktop app (pptx-compressor) runs inside a Wails window. This edition
// runs the SAME engine behind a plain Go net/http server (standard library
// only) so it can be hosted on Azure App Service as a Linux container:
//
//   Browser (static/ UI)  --fetch() JSON, uploads, downloads + cookie-->
//   this server  -->  per-browser *Session  -->  verbatim upstream engine
//
// Configuration comes from environment variables (all optional):
//
//   PORT                 listen port                          (8080)
//   MAX_UPLOAD_MB        largest accepted .pptx               (500)
//   MAX_UNCOMPRESSED_MB  largest deck once unpacked in RAM    (2048)
//   MAX_ZIP_ENTRIES      most parts in one deck               (20000)
//   MAX_IMAGE_MPX        largest image, in megapixels         (150)
//   MAX_BATCH_FILES      most decks in one folder run         (500)
//   MAX_CONCURRENT_JOBS  analyses/compressions run at once    (2)
//   SESSION_TTL_MIN      idle minutes before a session is deleted (30)
//   WORK_DIR             where uploads and outputs live       (<tmp>/pptxc)
//   COOKIE_SECURE        "false" to allow the cookie over plain HTTP (true)
//
// Run locally:  go run .   then open http://localhost:8080
//
// "pptx-compressor-web -healthcheck" probes /healthz on $PORT and exits 0/1;
// the container image uses it for its Docker HEALTHCHECK (the runtime image
// has no curl).
// =============================================================================

package main

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// assets embeds the frontend. "all:" includes every file under static/.
// fs.Sub (below) strips the "static/" prefix, so static/css/base.css is
// served as /css/base.css, exactly as in the desktop app.
//
//go:embed all:static
var assets embed.FS

// config is the server configuration read from the environment.
type config struct {
	port         string
	lim          limits
	maxJobs      int
	sessionTTL   time.Duration
	workDir      string
	secureCookie bool
}

// envInt reads a positive integer environment variable, or returns dflt when
// it is unset or invalid (an invalid value is logged, not fatal).
func envInt(name string, dflt int) int {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return dflt
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		log.Printf("config: ignoring %s=%q (want a positive integer), using %d", name, v, dflt)
		return dflt
	}
	return n
}

// loadConfig builds the configuration from the environment.
func loadConfig() config {
	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "8080"
	}
	workDir := strings.TrimSpace(os.Getenv("WORK_DIR"))
	if workDir == "" {
		workDir = filepath.Join(os.TempDir(), "pptxc")
	}
	return config{
		port: port,
		lim: limits{
			maxUploadBytes:       int64(envInt("MAX_UPLOAD_MB", 500)) << 20,
			maxUncompressedBytes: int64(envInt("MAX_UNCOMPRESSED_MB", 2048)) << 20,
			maxZipEntries:        envInt("MAX_ZIP_ENTRIES", 20000),
			maxImagePixels:       int64(envInt("MAX_IMAGE_MPX", 150)) * 1_000_000,
			maxBatchFiles:        envInt("MAX_BATCH_FILES", 500),
		},
		maxJobs:      envInt("MAX_CONCURRENT_JOBS", 2),
		sessionTTL:   time.Duration(envInt("SESSION_TTL_MIN", 30)) * time.Minute,
		workDir:      workDir,
		secureCookie: !strings.EqualFold(strings.TrimSpace(os.Getenv("COOKIE_SECURE")), "false"),
	}
}

// newServer wires the session store, limits and embedded frontend together.
func newServer(cfg config) (*server, error) {
	sub, err := fs.Sub(assets, "static")
	if err != nil {
		return nil, err
	}
	store, err := newSessionStore(cfg.workDir, cfg.sessionTTL, cfg.secureCookie)
	if err != nil {
		return nil, err
	}
	return &server{
		store:  store,
		lim:    cfg.lim,
		static: http.FileServer(http.FS(sub)),
	}, nil
}

// main starts the HTTP server and shuts it down cleanly on SIGTERM (which
// App Service sends before stopping a container) or Ctrl+C.
func main() {
	cfg := loadConfig()
	if len(os.Args) > 1 && os.Args[1] == "-healthcheck" {
		os.Exit(healthcheck(cfg.port))
	}
	setJobSlots(cfg.maxJobs)

	srv, err := newServer(cfg)
	if err != nil {
		log.Fatalf("startup: %v", err)
	}

	// ctx is cancelled by SIGTERM / SIGINT.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	srv.store.startSweeper(ctx, time.Minute)

	httpServer := &http.Server{
		Addr:    ":" + cfg.port,
		Handler: srv.routes(),
		// Header timeout guards against slow-loris clients. Body read/write
		// timeouts are generous: a 500 MB upload or download over a slow
		// link takes minutes.
		ReadHeaderTimeout: 15 * time.Second,
		ReadTimeout:       30 * time.Minute,
		WriteTimeout:      30 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}

	go func() {
		log.Printf("PPTX Compressor (web) listening on :%s (jobs=%d, upload cap=%d MB, work dir=%s)",
			cfg.port, cfg.maxJobs, cfg.lim.maxUploadBytes>>20, cfg.workDir)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("listen: %v", err)
		}
	}()

	<-ctx.Done()
	log.Printf("shutting down")
	// Stop accepting requests, give in-flight ones a few seconds, then
	// cancel every job and delete every workspace.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(shutdownCtx)
	srv.store.closeAll()
}

// healthcheck GETs http://127.0.0.1:<port>/healthz and returns the process
// exit code: 0 when the server answers 200, 1 otherwise.
func healthcheck(port string) int {
	client := &http.Client{Timeout: 4 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}
