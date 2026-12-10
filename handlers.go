// =============================================================================
// handlers.go — HTTP API: the web counterpart of upstream app.go.
// =============================================================================
//
// Every desktop method that Wails bound to JavaScript has an HTTP endpoint
// here (see the table in CLAUDE.md). Each handler follows the same shape:
// decode JSON -> work on the caller's *Session -> encode JSON. Responses reuse
// the upstream types from types.go (AnalysisResult, ProgressResult, ...), so
// the JSON the frontend receives has exactly the fields it had under Wails.
//
// What changes compared with the desktop app:
//   - files arrive as uploads (single file: POST /api/upload; folder: one
//     POST /api/folder/upload per deck) instead of native file dialogs;
//   - results leave as downloads instead of "open folder";
//   - paths reported to the browser are display names or folder-relative
//     paths, never server paths;
//   - "replace the original" does not exist (the original is on the user's
//     disk, out of the server's reach).
// =============================================================================

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// server bundles what the handlers share.
type server struct {
	store  *sessionStore
	lim    limits
	static http.Handler // the embedded frontend
}

// analyzeWait is how long an analysis waits for a free job slot before the
// server answers "busy" (kept well under App Service's ~230 s request limit).
const analyzeWait = 90 * time.Second

// routes builds the request multiplexer. Go 1.22+ patterns ("POST /path")
// make the mux itself reject wrong methods with 405.
func (s *server) routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ok")
	})

	// Single-file mode.
	mux.HandleFunc("POST /api/upload", s.api(s.handleUpload))
	mux.HandleFunc("POST /api/analyze", s.api(s.handleAnalyze))
	mux.HandleFunc("GET /api/preview", s.api(s.handlePreview))
	mux.HandleFunc("POST /api/compress/start", s.api(s.handleCompressStart))
	mux.HandleFunc("GET /api/compress/progress", s.api(s.handleCompressProgress))
	mux.HandleFunc("GET /api/compress/download", s.api(s.handleCompressDownload))
	mux.HandleFunc("POST /api/cancel", s.api(s.handleCancel))

	// Folder (batch) mode.
	mux.HandleFunc("POST /api/folder/scan", s.api(s.handleFolderScan))
	mux.HandleFunc("POST /api/folder/upload", s.api(s.handleFolderUpload))
	mux.HandleFunc("POST /api/folder/start", s.api(s.handleFolderStart))
	mux.HandleFunc("GET /api/folder/progress", s.api(s.handleFolderProgress))
	mux.HandleFunc("GET /api/folder/download", s.api(s.handleFolderDownload))

	// Unknown /api/ paths get a JSON 404 rather than the frontend.
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "unknown API endpoint")
	})

	// Everything else is the embedded frontend. no-cache makes browsers
	// revalidate after a deploy instead of running a stale mix of JS modules.
	// (Registered without a method so it does not clash with "/api/";
	// the method is checked here instead.)
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		s.static.ServeHTTP(w, r)
	}))

	return securityHeaders(mux)
}

// sessionHandler is an API handler that receives the caller's session.
type sessionHandler func(w http.ResponseWriter, r *http.Request, sess *Session)

// api wraps a sessionHandler with the checks every API call needs: the
// same-origin check on state-changing requests, no caching, and the session
// lookup/creation.
//
// Only state-changing calls (POST) create a session. A GET without a session
// (a probe, a stale tab after a restart) is answered from an empty,
// throw-away Session that is never stored: progress reads "idle", a preview
// is "" and a download is 404, and no workspace is created.
func (s *server) api(h sessionHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodGet {
			sess := s.store.lookup(r)
			if sess == nil {
				sess = &Session{} // empty and unstored: GET handlers only read
			}
			h(w, r, sess)
			return
		}
		if !sameOrigin(r) {
			writeError(w, http.StatusForbidden, "bad_origin", "cross-origin request refused")
			return
		}
		sess, err := s.store.getOrCreate(w, r)
		if errors.Is(err, errTooManySessions) {
			writeError(w, http.StatusServiceUnavailable, "busy", "the server is busy; please try again later")
			return
		}
		if err != nil {
			log.Printf("session: %v", err)
			writeError(w, http.StatusInternalServerError, "server_error", "could not create a session")
			return
		}
		h(w, r, sess)
	}
}

// =============================================================================
// JSON helpers
// =============================================================================

// apiError is the body of every non-2xx JSON response.
type apiError struct {
	Error   string   `json:"error"`             // human-readable message (shown in a toast)
	Code    string   `json:"code"`              // machine-readable reason
	Missing []string `json:"missing,omitempty"` // folder start: decks to upload again
}

// writeJSON encodes v with the given status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("encode response: %v", err)
	}
}

// writeError sends an apiError.
func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, apiError{Error: msg, Code: code})
}

// decodeJSON reads a small JSON request body into v (1 MB cap: options and
// file lists only; decks travel as multipart uploads).
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request body: "+err.Error())
		return false
	}
	return true
}

// writeRunning answers a Start call the way upstream's StartX methods do.
func writeRunning(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "running", "message": msg})
}

// =============================================================================
// Uploads (shared by single-file and folder mode)
// =============================================================================

// receivedFile is a validated upload sitting in a temporary location.
type receivedFile struct {
	name  string // sanitised base name from the multipart part
	path  string // temporary location (moved into place by the caller)
	bytes int64
}

// receiveUpload streams the multipart field "file" of r to a temporary file
// inside the session workspace, then validates it (pptx name, ZIP magic,
// zip/pixel-bomb guards). On failure it has already written the HTTP error
// and returns ok=false; on success the caller owns (and must move or delete)
// the temporary file.
func (s *server) receiveUpload(w http.ResponseWriter, r *http.Request, sess *Session) (receivedFile, bool) {
	var rf receivedFile

	// Cap the whole body: the file plus a little multipart overhead.
	r.Body = http.MaxBytesReader(w, r.Body, s.lim.maxUploadBytes+1<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "expected a multipart upload")
		return rf, false
	}

	// Find the "file" part (other parts are ignored).
	var part *multipart.Part
	for {
		p, perr := mr.NextPart()
		if perr == io.EOF {
			break
		}
		if perr != nil {
			writeUploadError(w, perr, s.lim.maxUploadBytes)
			return rf, false
		}
		if p.FormName() == "file" {
			part = p
			break
		}
	}
	if part == nil {
		writeError(w, http.StatusBadRequest, "bad_request", "no file in the upload")
		return rf, false
	}

	rf.name = sanitizeFileName(part.FileName())
	if rf.name == "" || !hasPptxName(rf.name) {
		writeError(w, http.StatusUnprocessableEntity, "not_pptx", "only .pptx files can be compressed")
		return rf, false
	}

	// Stream to disk (never buffer a 500 MB deck in RAM).
	tmp, err := os.CreateTemp(sess.workDir, "incoming-*.pptx")
	if err != nil {
		log.Printf("upload temp file: %v", err)
		writeError(w, http.StatusInternalServerError, "server_error", "could not store the upload")
		return rf, false
	}
	rf.path = tmp.Name()
	// Copy at most one byte more than the cap, so "too large" is detectable
	// even when the multipart overhead allowance above let the body through.
	n, cerr := io.Copy(tmp, io.LimitReader(part, s.lim.maxUploadBytes+1))
	if err := tmp.Close(); cerr == nil {
		cerr = err
	}
	if cerr == nil && n > s.lim.maxUploadBytes {
		cerr = &http.MaxBytesError{Limit: s.lim.maxUploadBytes}
	}
	if cerr != nil {
		removeFile(rf.path)
		writeUploadError(w, cerr, s.lim.maxUploadBytes)
		return rf, false
	}
	rf.bytes = n

	// Validate before anything else trusts the file.
	if err := checkPptxFile(rf.path, s.lim); err != nil {
		removeFile(rf.path)
		if errors.Is(err, errInput) {
			writeError(w, http.StatusUnprocessableEntity, "invalid_pptx", strings.TrimPrefix(err.Error(), errInput.Error()+": "))
		} else {
			log.Printf("check upload: %v", err)
			writeError(w, http.StatusInternalServerError, "server_error", "could not read the upload")
		}
		return rf, false
	}
	return rf, true
}

// writeUploadError maps a body-read error to 413 (too large) or 400.
// maxBytes is the per-file cap quoted in the message.
func writeUploadError(w http.ResponseWriter, err error, maxBytes int64) {
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large",
			"the file is larger than the "+strconv.FormatInt(maxBytes>>20, 10)+" MB upload limit")
		return
	}
	writeError(w, http.StatusBadRequest, "bad_request", "upload interrupted: "+err.Error())
}

// =============================================================================
// Single-file mode
// =============================================================================

// handleUpload stores one .pptx for single-file mode and replaces any earlier
// one. Response: {fileId, name, bytes}.
func (s *server) handleUpload(w http.ResponseWriter, r *http.Request, sess *Session) {
	if isRunning(sess) {
		writeError(w, http.StatusConflict, "busy", "a compression is running; cancel it or wait")
		return
	}
	rf, ok := s.receiveUpload(w, r, sess)
	if !ok {
		return
	}

	id := newID()[:24]
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.closed { // the session expired while we were receiving
		removeFile(rf.path)
		writeError(w, http.StatusGone, "session_expired", "the session expired; please upload the file again")
		return
	}
	if sess.running { // a job started while we were receiving
		removeFile(rf.path)
		writeError(w, http.StatusConflict, "busy", "a compression is running; cancel it or wait")
		return
	}
	sess.resetSingleLocked() // drop the previous deck, analysis and output
	dir := filepath.Join(sess.singleDir(), id)
	final := filepath.Join(dir, rf.name)
	if err := os.MkdirAll(dir, 0o700); err != nil || os.Rename(rf.path, final) != nil {
		removeFile(rf.path)
		writeError(w, http.StatusInternalServerError, "server_error", "could not store the upload")
		return
	}
	sess.single = &upload{id: id, name: rf.name, path: final, bytes: rf.bytes}
	writeJSON(w, http.StatusOK, map[string]any{"fileId": id, "name": rf.name, "bytes": rf.bytes})
}

// currentUpload returns the session's single-file upload when it matches
// fileID; otherwise it writes 410 (the browser re-uploads and retries).
func currentUpload(w http.ResponseWriter, sess *Session, fileID string) (upload, bool) {
	sess.mu.Lock()
	up := sess.single
	sess.mu.Unlock()
	if up == nil || up.id != fileID {
		writeError(w, http.StatusGone, "upload_missing", "the uploaded file is no longer on the server; please upload it again")
		return upload{}, false
	}
	return *up, true
}

// handleAnalyze is AnalyzePptx: POST {fileId} -> AnalysisResult. Like
// upstream, a deck the engine cannot read is reported in result.error (HTTP
// 200) so the frontend logic is unchanged.
func (s *server) handleAnalyze(w http.ResponseWriter, r *http.Request, sess *Session) {
	var req struct {
		FileID string `json:"fileId"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	up, ok := currentUpload(w, sess, req.FileID)
	if !ok {
		return
	}

	// Analysis decodes every image, so it shares the job slots.
	ctx, cancel := context.WithTimeout(r.Context(), analyzeWait)
	defer cancel()
	if err := acquireSlot(ctx); err != nil {
		writeError(w, http.StatusServiceUnavailable, "busy", "the server is busy; please try again in a minute")
		return
	}
	// The opened package (the whole deck in RAM) is dropped at once: keeping
	// it per session would let a few users exhaust the server's memory.
	// Thumbnails read their one part from the uploaded file instead.
	res, p := analyzePackage(up.path)
	releaseSlot()
	ok = p != nil // analysed successfully (p itself is not kept)

	// Report the display name, never the server path (also inside errors).
	res.Path = up.name
	res.Error = strings.ReplaceAll(res.Error, up.path, up.name)

	sess.mu.Lock()
	if sess.single != nil && sess.single.id == up.id {
		sess.analyzedID = "" // previews only for a successfully analysed deck
		if ok {
			sess.analyzedID = up.id
		}
	}
	sess.mu.Unlock()
	writeJSON(w, http.StatusOK, res)
}

// handlePreview is GetImagePreview: GET ?part=ppt/media/x.png -> base64
// string (JSON-encoded), "" when unavailable: the same contract as upstream.
// Previews exist only for the deck the session last analysed successfully.
func (s *server) handlePreview(w http.ResponseWriter, r *http.Request, sess *Session) {
	part := r.URL.Query().Get("part")
	var path string
	sess.mu.Lock()
	if sess.single != nil && sess.analyzedID == sess.single.id {
		path = sess.single.path
	}
	sess.mu.Unlock()
	if path == "" {
		writeJSON(w, http.StatusOK, "")
		return
	}
	writeJSON(w, http.StatusOK, previewFromFile(r.Context(), path, part))
}

// handleCompressStart is StartCompression: POST {fileId, options}.
func (s *server) handleCompressStart(w http.ResponseWriter, r *http.Request, sess *Session) {
	var req struct {
		FileID  string             `json:"fileId"`
		Options CompressionOptions `json:"options"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	up, ok := currentUpload(w, sess, req.FileID)
	if !ok {
		return
	}
	req.Options.ReplaceOriginal = false // never in the web edition

	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.running {
		writeError(w, http.StatusConflict, "busy", "a compression is already running")
		return
	}
	// Remove the previous output before writing a new one.
	if sess.singleOutput != "" {
		removeFile(sess.singleOutput)
		sess.singleOutput = ""
	}
	ctx, cancel := context.WithCancel(context.Background())
	sess.cancel = cancel
	sess.running = true
	sess.singleProg = ProgressResult{State: "queued"}
	go runSingleJob(ctx, sess, up.path, req.Options)
	writeRunning(w, "Compression started")
}

// handleCompressProgress is GetProgress.
func (s *server) handleCompressProgress(w http.ResponseWriter, r *http.Request, sess *Session) {
	writeJSON(w, http.StatusOK, sess.snapshotSingle())
}

// handleCancel is CancelCompression: cancels whichever job (single or batch)
// is running, like upstream.
func (s *server) handleCancel(w http.ResponseWriter, r *http.Request, sess *Session) {
	sess.cancelJob()
	writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})
}

// handleCompressDownload replaces OpenOutputFolder: it sends the verified
// "<name>_compressed.pptx" as an attachment.
func (s *server) handleCompressDownload(w http.ResponseWriter, r *http.Request, sess *Session) {
	sess.mu.Lock()
	out := sess.singleOutput
	sess.mu.Unlock()
	serveDownload(w, r, out,
		"application/vnd.openxmlformats-officedocument.presentationml.presentation")
}

// serveDownload streams the file at p as an attachment named after its base
// name, or answers 404 when there is nothing to download.
func serveDownload(w http.ResponseWriter, r *http.Request, p, contentType string) {
	if p == "" {
		writeError(w, http.StatusNotFound, "no_result", "there is no result to download yet")
		return
	}
	f, err := os.Open(p)
	if err != nil {
		writeError(w, http.StatusNotFound, "no_result", "the result is no longer on the server")
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "server_error", "could not read the result")
		return
	}
	// FormatMediaType encodes non-ASCII names per RFC 2231 (filename*=).
	w.Header().Set("Content-Disposition",
		mime.FormatMediaType("attachment", map[string]string{"filename": filepath.Base(p)}))
	w.Header().Set("Content-Type", contentType)
	// ServeContent handles HEAD and Range requests (resumable downloads).
	http.ServeContent(w, r, "", fi.ModTime(), f)
}

// isRunning reports whether the session has a job in progress.
func isRunning(sess *Session) bool {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.running
}

// =============================================================================
// Folder (batch) mode
// =============================================================================

// folderScanRequest is the browser's description of the folder it picked:
// names and sizes only (the decks are uploaded later, at Compress time).
type folderScanRequest struct {
	Folder    string `json:"folder"`
	Recursive bool   `json:"recursive"`
	Files     []struct {
		Path  string `json:"path"` // relative to the chosen folder, "/"-separated
		Bytes int64  `json:"bytes"`
	} `json:"files"`
}

// handleFolderScan is ScanFolder: it filters the browser's file list with
// upstream's own rules (isBatchCandidate, top level only unless recursive,
// soft warning above batchWarnThreshold) and returns a FolderScanResult with
// folder-relative paths. It also forgets uploads that no longer belong to
// the selection (a different folder, or a file that changed size).
func (s *server) handleFolderScan(w http.ResponseWriter, r *http.Request, sess *Session) {
	var req folderScanRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	folder := sanitizeFileName(req.Folder)

	res := FolderScanResult{
		Folder:    folder,
		Recursive: req.Recursive,
		Limit:     batchWarnThreshold,
		Files:     []FolderFileInfo{},
	}
	keep := map[string]int64{}
	for _, f := range req.Files {
		rel, err := sanitizeRelPath(f.Path)
		if err != nil || !isBatchCandidate(rel) {
			continue // upstream's scan silently skips what it cannot use
		}
		if !req.Recursive && strings.Contains(rel, "/") {
			continue
		}
		res.Files = append(res.Files, FolderFileInfo{Path: rel, Bytes: f.Bytes})
		res.TotalBytes += f.Bytes
		keep[rel] = f.Bytes
	}
	slices.SortFunc(res.Files, func(a, b FolderFileInfo) int { return strings.Compare(a.Path, b.Path) })
	res.Count = len(res.Files)
	res.OverLimit = res.Count > batchWarnThreshold
	if s.lim.maxBatchFiles > 0 && res.Count > s.lim.maxBatchFiles {
		res.Error = "this folder has " + strconv.Itoa(res.Count) + " PowerPoint files; the web edition compresses at most " +
			strconv.Itoa(s.lim.maxBatchFiles) + " per run (pick a smaller folder)"
	}

	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.running {
		writeError(w, http.StatusConflict, "busy", "a compression is running; cancel it or wait")
		return
	}
	if sess.batchFolder != folder {
		sess.resetBatchLocked()
		sess.batchFolder = folder
	} else {
		// Same folder (e.g. "Include subfolders" toggled): keep the decks
		// already uploaded that are still selected with the same size.
		for rel, size := range sess.batchUploads {
			if want, ok := keep[rel]; !ok || want != size {
				if p, err := joinInside(sess.batchSrcDir(), rel); err == nil {
					removeFile(p)
				}
				delete(sess.batchUploads, rel)
			}
		}
	}
	writeJSON(w, http.StatusOK, res)
}

// handleFolderUpload stores one deck of the selected folder.
// POST /api/folder/upload?path=<relative path>, multipart field "file".
func (s *server) handleFolderUpload(w http.ResponseWriter, r *http.Request, sess *Session) {
	rel, err := sanitizeRelPath(r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_path", strings.TrimPrefix(err.Error(), errInput.Error()+": "))
		return
	}
	if !isBatchCandidate(rel) {
		writeError(w, http.StatusUnprocessableEntity, "not_pptx", "only .pptx files can be compressed")
		return
	}
	// Check once before receiving (cheap refusal), and again under the lock
	// before storing: the body can take minutes, during which another tab
	// may rescan a different folder or upload other decks.
	sess.mu.Lock()
	gen := sess.batchGen
	refused := s.refuseFolderUploadLocked(w, sess, rel)
	sess.mu.Unlock()
	if refused {
		return
	}

	rf, ok := s.receiveUpload(w, r, sess)
	if !ok {
		return
	}
	dest, err := joinInside(sess.batchSrcDir(), rel)
	if err != nil {
		removeFile(rf.path)
		writeError(w, http.StatusBadRequest, "bad_path", "invalid file path")
		return
	}

	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.batchGen != gen { // the folder was rescanned meanwhile
		removeFile(rf.path)
		writeError(w, http.StatusConflict, "not_scanned", "the folder selection changed; scan it again")
		return
	}
	if s.refuseFolderUploadLocked(w, sess, rel) {
		removeFile(rf.path)
		return
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil || os.Rename(rf.path, dest) != nil {
		removeFile(rf.path)
		writeError(w, http.StatusInternalServerError, "server_error", "could not store the upload")
		return
	}
	sess.batchUploads[rel] = rf.bytes
	writeJSON(w, http.StatusOK, map[string]any{"path": rel, "bytes": rf.bytes})
}

// refuseFolderUploadLocked writes the error and returns true when a folder
// upload of rel cannot be stored now: the session expired, a job is running,
// no folder was scanned, or the run already holds MAX_BATCH_FILES decks.
// Caller holds sess.mu.
func (s *server) refuseFolderUploadLocked(w http.ResponseWriter, sess *Session, rel string) bool {
	_, already := sess.batchUploads[rel]
	switch {
	case sess.closed:
		writeError(w, http.StatusGone, "session_expired", "the session expired; please pick the folder again")
	case sess.running:
		writeError(w, http.StatusConflict, "busy", "a compression is running; cancel it or wait")
	case sess.batchFolder == "":
		writeError(w, http.StatusConflict, "not_scanned", "scan the folder first")
	case s.lim.maxBatchFiles > 0 && !already && len(sess.batchUploads) >= s.lim.maxBatchFiles:
		writeError(w, http.StatusUnprocessableEntity, "too_many_files", "too many files for one run")
	default:
		return false
	}
	return true
}

// handleFolderStart is StartBatchCompression: POST {recursive, outputMode,
// options, files}. files lists the decks to process (relative paths); when
// one of them is not on the server (session expired, upload failed) the
// answer is 409 with code "upload_missing" and the list, so the browser can
// upload those and retry.
func (s *server) handleFolderStart(w http.ResponseWriter, r *http.Request, sess *Session) {
	var req struct {
		Recursive  bool               `json:"recursive"`
		OutputMode string             `json:"outputMode"`
		Options    CompressionOptions `json:"options"`
		Files      []string           `json:"files"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.OutputMode != "copy" && req.OutputMode != "archive" {
		writeError(w, http.StatusBadRequest, "bad_mode",
			"output mode must be \"copy\" or \"archive\" (replacing originals is not available on the web)")
		return
	}
	req.Options.ReplaceOriginal = false

	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.running {
		writeError(w, http.StatusConflict, "busy", "a compression is already running")
		return
	}
	if sess.batchFolder == "" {
		writeError(w, http.StatusConflict, "not_scanned", "scan the folder first")
		return
	}

	// The authoritative list: the requested decks (or every uploaded one),
	// filtered with upstream's rules, in sorted order.
	var files []string
	if len(req.Files) == 0 {
		files = sess.batchFileListLocked(req.Recursive)
	} else {
		var missing []string
		seen := map[string]bool{}
		for _, f := range req.Files {
			rel, err := sanitizeRelPath(f)
			if err != nil || !isBatchCandidate(rel) || seen[rel] {
				continue
			}
			if !req.Recursive && strings.Contains(rel, "/") {
				continue
			}
			seen[rel] = true
			if _, ok := sess.batchUploads[rel]; !ok {
				missing = append(missing, rel)
				continue
			}
			files = append(files, rel)
		}
		if len(missing) > 0 {
			writeJSON(w, http.StatusConflict, apiError{
				Error:   "some files are no longer on the server; uploading them again",
				Code:    "upload_missing",
				Missing: missing,
			})
			return
		}
		slices.Sort(files)
	}
	if len(files) == 0 {
		writeError(w, http.StatusBadRequest, "no_files", "there are no uploaded PowerPoint files to compress")
		return
	}

	// Remove the previous result before producing a new one.
	if sess.batchOutput != "" {
		removeFile(sess.batchOutput)
		sess.batchOutput = ""
	}
	zipName := batchZipName(sess.batchFolder, req.OutputMode, time.Now())
	job := batchJob{
		srcRoot:    sess.batchSrcDir(),
		files:      files,
		outputMode: req.OutputMode,
		opts:       req.Options,
		zipPath:    filepath.Join(sess.batchOutDir(), zipName),
	}
	ctx, cancel := context.WithCancel(context.Background())
	sess.cancel = cancel
	sess.running = true
	sess.batchProg = BatchProgressResult{State: "queued", OutputMode: req.OutputMode, TotalCount: len(files)}
	go runBatchJob(ctx, sess, job)
	writeRunning(w, "Batch compression started")
}

// handleFolderProgress is GetBatchProgress.
func (s *server) handleFolderProgress(w http.ResponseWriter, r *http.Request, sess *Session) {
	writeJSON(w, http.StatusOK, sess.snapshotBatch())
}

// handleFolderDownload sends the batch result .zip.
func (s *server) handleFolderDownload(w http.ResponseWriter, r *http.Request, sess *Session) {
	sess.mu.Lock()
	out := sess.batchOutput
	sess.mu.Unlock()
	serveDownload(w, r, out, "application/zip")
}
