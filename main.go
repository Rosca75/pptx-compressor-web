// =============================================================================
// main.go — TEMPORARY bootstrap entry point (Phase 0).
// =============================================================================
//
// Serves the embedded static/ directory on $PORT (default 8080) so that
// `go build` and the verbatim engine tests work on a Wails-free go.mod. The
// real web server (API handlers, sessions) replaces this file in Phase 2.
// =============================================================================

package main

import (
	"embed"
	"io/fs"
	"log"
	"net/http"
	"os"
)

// assets embeds the frontend. fs.Sub strips the "static/" prefix so that
// static/css/base.css is served as /css/base.css, exactly like upstream.
//
//go:embed all:static
var assets embed.FS

// main serves the static frontend only.
func main() {
	sub, err := fs.Sub(assets, "static")
	if err != nil {
		log.Fatalf("sub-filesystem: %v", err)
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	log.Printf("listening on :%s", port)
	log.Fatal(http.ListenAndServe(":"+port, http.FileServer(http.FS(sub))))
}
