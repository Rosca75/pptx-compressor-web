// =============================================================================
// session.go — Per-browser sessions: identity, workspace, job state.
// =============================================================================
//
// The desktop app keeps ONE user's state in package globals (types.go:
// jobProgress, batchProgress, jobCancel) and in the Wails-bound App struct
// (the cached analysis). A web server has many users at once, so the web
// edition keeps that same state per browser, in a *Session:
//
//   - A session is identified by a random id stored in an HttpOnly cookie
//     (pptxc_sid). No login: the app is hosted inside the firm's own tenant.
//   - Each session owns a private temp directory (its "workspace") holding the
//     uploaded decks and the compressed outputs waiting to be downloaded.
//   - Sessions live in memory only. A sweeper goroutine deletes any session
//     that has been idle longer than the TTL: it cancels its job and removes
//     its workspace. A server restart therefore drops every session (users
//     simply upload again), which is why the app runs as ONE instance.
//
// The upstream globals still exist (they are in the verbatim types.go) but the
// web code never touches them: webjobs.go writes progress into the session.
// =============================================================================

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// sessionCookieName is the cookie that carries the session id.
const sessionCookieName = "pptxc_sid"

// upload describes one .pptx the browser uploaded in single-file mode.
type upload struct {
	id    string // random id the browser echoes back (fileId)
	name  string // display name, e.g. "Quarterly review.pptx"
	path  string // absolute path of the stored copy inside the workspace
	bytes int64  // size of the stored copy
}

// Session is the server-side state of one browser. Every field below the
// mutex is guarded by mu: HTTP handlers and the background job goroutine both
// read and write it.
type Session struct {
	id      string // the cookie value (secret: never logged)
	workDir string // private workspace directory (random name, not the id)

	mu       sync.Mutex
	lastSeen time.Time // last request time, drives idle expiry
	closed   bool      // set when the session is swept or the server stops: nothing may be stored any more

	// ---- single-file mode ----------------------------------------------
	single       *upload        // the currently selected deck (nil before upload)
	analyzedID   string         // upload id whose analysis succeeded (thumbnails are served for it only)
	singleProg   ProgressResult // what GET /api/compress/progress returns
	singleOutput string         // absolute path of the verified output (when done)

	// ---- folder (batch) mode -------------------------------------------
	batchFolder  string              // display name of the chosen folder
	batchUploads map[string]int64    // relative path -> size of each uploaded deck
	batchGen     int                 // bumped on every batch reset, so an upload that started before a reset is refused
	batchProg    BatchProgressResult // what GET /api/folder/progress returns
	batchOutput  string              // absolute path of the result .zip (when done)

	// ---- the running job (single or batch; only one at a time) ----------
	running bool               // true from Start until the job goroutine exits
	cancel  context.CancelFunc // cancels the running job; nil when idle
}

// singleDir is where single-file uploads live. Each upload gets its own
// sub-folder, so the engine's "<name>_compressed.pptx" output (written next to
// the source) can never collide with another upload.
func (s *Session) singleDir() string { return filepath.Join(s.workDir, "single") }

// batchSrcDir is the root of the uploaded folder tree in batch mode. Uploaded
// decks keep their path relative to the folder the user picked, so the
// upstream archive layout (paths relative to the scanned folder) is preserved.
func (s *Session) batchSrcDir() string { return filepath.Join(s.workDir, "batch", "src") }

// batchOutDir holds the .zip produced by a batch run.
func (s *Session) batchOutDir() string { return filepath.Join(s.workDir, "batch", "out") }

// touch records activity so the sweeper does not expire an active session.
func (s *Session) touch() {
	s.mu.Lock()
	s.lastSeen = time.Now()
	s.mu.Unlock()
}

// cancelJob cancels the running job, if any. Safe to call at any time.
func (s *Session) cancelJob() {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
}

// snapshotSingle returns a copy of the single-file progress that is safe to
// JSON-encode outside the lock (slices are cloned so the job goroutine can keep
// appending to the originals).
func (s *Session) snapshotSingle() ProgressResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.singleProg
	p.Results = slices.Clone(p.Results)
	p.Errors = s.scrubAll(p.Errors)
	if p.State == "" {
		p.State = "idle"
	}
	return p
}

// snapshotBatch is snapshotSingle's counterpart for batch progress.
func (s *Session) snapshotBatch() BatchProgressResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.batchProg
	p.Results = slices.Clone(p.Results)
	for i := range p.Results {
		p.Results[i].Error = s.scrub(p.Results[i].Error)
	}
	p.Errors = s.scrubAll(p.Errors)
	if p.State == "" {
		p.State = "idle"
	}
	return p
}

// scrub removes server paths from a message before it is sent to the browser
// (CLAUDE.md rule: the browser only ever sees display names or folder-relative
// paths). Engine errors quote full paths, e.g. `open pptx "<workDir>/single/
// <id>/Deck.pptx"`; after scrubbing that reads `open pptx "Deck.pptx"`, and a
// batch path reads as the deck's path relative to the folder the user picked.
func (s *Session) scrub(msg string) string {
	if s.workDir == "" || !strings.Contains(msg, s.workDir) {
		return msg // the common case: nothing to hide
	}
	sep := regexp.QuoteMeta(string(filepath.Separator))
	// Longest prefixes first: "<workDir>/single/<upload id>/",
	// "<workDir>/batch/src/", "<workDir>/batch/out/", then the bare workDir.
	re := regexp.MustCompile(regexp.QuoteMeta(s.workDir) +
		`(` + sep + `single` + sep + `[^/\\]+` + sep +
		`|` + sep + `batch` + sep + `(src|out)` + sep +
		`|` + sep + `)?`)
	return re.ReplaceAllString(msg, "")
}

// scrubAll returns a scrubbed copy of msgs (the original slice is untouched,
// so the job goroutine can keep appending to it).
func (s *Session) scrubAll(msgs []string) []string {
	if msgs == nil {
		return nil
	}
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = s.scrub(m)
	}
	return out
}

// =============================================================================
// sessionStore — the in-memory table of sessions
// =============================================================================

// sessionStore maps session ids to sessions and owns the sweeper.
type sessionStore struct {
	mu       sync.Mutex
	sessions map[string]*Session

	baseDir      string        // parent of every session workspace (WORK_DIR)
	ttl          time.Duration // idle time after which a session is deleted
	secureCookie bool          // set the cookie's Secure flag (HTTPS only)
}

// maxSessions caps how many sessions can exist at once. Each one owns a
// directory and some memory, so a script hammering the API without a cookie
// must not be able to create them without limit. A real deployment (a few
// dozen colleagues) stays far below it.
const maxSessions = 1000

// errTooManySessions is returned by getOrCreate when maxSessions is reached.
var errTooManySessions = errors.New("too many sessions")

// newSessionStore prepares baseDir (removing workspaces left behind by a
// previous run of the server) and returns an empty store.
func newSessionStore(baseDir string, ttl time.Duration, secureCookie bool) (*sessionStore, error) {
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return nil, err
	}
	// Only our own "s-*" workspaces are removed, never anything else that
	// might live in a mis-configured WORK_DIR.
	if old, err := filepath.Glob(filepath.Join(baseDir, "s-*")); err == nil {
		for _, dir := range old {
			_ = os.RemoveAll(dir)
		}
	}
	return &sessionStore{
		sessions:     map[string]*Session{},
		baseDir:      baseDir,
		ttl:          ttl,
		secureCookie: secureCookie,
	}, nil
}

// newID returns 32 random bytes as 64 hex characters (crypto/rand: the id is
// the only thing that separates one user's files from another's).
func newID() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand never fails on supported platforms; if it does, the
		// server cannot issue safe ids, so stopping is the right call.
		log.Fatalf("crypto/rand: %v", err)
	}
	return hex.EncodeToString(b)
}

// lookup returns the session named by the request's cookie, or nil. It never
// creates one: the read-only GET endpoints (progress, preview, download) use
// it so a stray request does not allocate a workspace.
func (st *sessionStore) lookup(r *http.Request) *Session {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return nil
	}
	st.mu.Lock()
	s := st.sessions[c.Value]
	st.mu.Unlock()
	if s != nil {
		s.touch()
	}
	return s
}

// getOrCreate returns the request's session, creating one (with its
// workspace) and setting the cookie on w when there is none yet.
func (st *sessionStore) getOrCreate(w http.ResponseWriter, r *http.Request) (*Session, error) {
	if s := st.lookup(r); s != nil {
		return s, nil
	}
	if st.count() >= maxSessions {
		return nil, errTooManySessions
	}
	// A private directory with a random name (independent of the secret id).
	dir, err := os.MkdirTemp(st.baseDir, "s-")
	if err != nil {
		return nil, err
	}
	s := &Session{
		id:           newID(),
		workDir:      dir,
		lastSeen:     time.Now(),
		batchUploads: map[string]int64{},
	}
	st.mu.Lock()
	st.sessions[s.id] = s
	st.mu.Unlock()

	// HttpOnly: page scripts cannot read it. SameSite=Strict: other sites
	// cannot make the browser send it (CSRF protection). Secure: HTTPS only
	// (App Service terminates TLS in front of the container).
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    s.id,
		Path:     "/",
		HttpOnly: true,
		Secure:   st.secureCookie,
		SameSite: http.SameSiteStrictMode,
	})
	return s, nil
}

// count returns how many sessions are alive (for tests and logs).
func (st *sessionStore) count() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.sessions)
}

// sweep deletes every session idle for longer than the TTL: its job is
// cancelled and its workspace removed. now is a parameter so tests can call
// it with a future time instead of waiting.
func (st *sessionStore) sweep(now time.Time) {
	var expired []*Session
	st.mu.Lock()
	for id, s := range st.sessions {
		s.mu.Lock()
		idle := now.Sub(s.lastSeen)
		if idle > st.ttl {
			// Mark it closed under its own lock: a request that fetched
			// this session just before the sweep will then refuse to
			// store files (which would recreate the deleted workspace).
			s.closed = true
			expired = append(expired, s)
			delete(st.sessions, id)
		}
		s.mu.Unlock()
	}
	st.mu.Unlock()

	// Clean up outside the store lock: RemoveAll can be slow on big decks.
	for _, s := range expired {
		s.cancelJob()
		// A cancelled job may still be closing files; removal is best-effort
		// and is retried once shortly after.
		if err := os.RemoveAll(s.workDir); err != nil {
			time.AfterFunc(10*time.Second, func() { _ = os.RemoveAll(s.workDir) })
		}
	}
}

// startSweeper runs sweep every interval until ctx is cancelled.
func (st *sessionStore) startSweeper(ctx context.Context, interval time.Duration) {
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				st.sweep(now)
			}
		}
	}()
}

// closeAll cancels every job and removes every workspace (graceful shutdown).
func (st *sessionStore) closeAll() {
	st.mu.Lock()
	all := make([]*Session, 0, len(st.sessions))
	for id, s := range st.sessions {
		all = append(all, s)
		delete(st.sessions, id)
	}
	st.mu.Unlock()
	for _, s := range all {
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		s.cancelJob()
		_ = os.RemoveAll(s.workDir)
	}
}

// =============================================================================
// Workspace helpers
// =============================================================================

// resetSingleLocked forgets the current single-file upload, its cached
// analysis and its output, and deletes their files. Caller holds s.mu and has
// checked that no job is running.
func (s *Session) resetSingleLocked() {
	_ = os.RemoveAll(s.singleDir())
	s.single = nil
	s.analyzedID = ""
	s.singleProg = ProgressResult{}
	s.singleOutput = ""
}

// resetBatchLocked forgets every batch upload and output and deletes their
// files. Caller holds s.mu and has checked that no job is running.
func (s *Session) resetBatchLocked() {
	_ = os.RemoveAll(filepath.Join(s.workDir, "batch"))
	s.batchFolder = ""
	s.batchUploads = map[string]int64{}
	s.batchGen++
	s.batchProg = BatchProgressResult{}
	s.batchOutput = ""
}

// batchFileList returns the uploaded batch decks (relative, slash-separated
// paths) that a run should process, in the stable sorted order upstream's
// scanFolder uses. Non-recursive runs only take decks at the folder's top
// level, exactly like upstream's ScanFolder(path, false). Caller holds s.mu.
func (s *Session) batchFileListLocked(recursive bool) []string {
	var out []string
	for rel := range s.batchUploads {
		if !recursive && strings.Contains(rel, "/") {
			continue
		}
		if !isBatchCandidate(rel) {
			continue
		}
		out = append(out, rel)
	}
	slices.Sort(out)
	return out
}
