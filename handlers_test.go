// =============================================================================
// handlers_test.go — End-to-end tests of the HTTP API (net/http/httptest).
// =============================================================================

package main

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testLimits are generous enough for the synthetic decks.
func testLimits() limits {
	return limits{
		maxUploadBytes:       20 << 20,
		maxUncompressedBytes: 64 << 20,
		maxZipEntries:        1000,
		maxImagePixels:       50_000_000,
		maxBatchFiles:        10,
	}
}

// startServer runs the real routes on an httptest server.
func startServer(t *testing.T, lim limits) (*httptest.Server, *server) {
	t.Helper()
	srv, err := newServer(config{lim: lim, sessionTTL: time.Hour, workDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.routes())
	t.Cleanup(func() { ts.Close(); srv.store.closeAll() })
	return ts, srv
}

// browser is an HTTP client with its own cookie jar (one browser = one session).
type browser struct {
	t    *testing.T
	base string
	c    *http.Client
}

func newBrowser(t *testing.T, ts *httptest.Server) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: t, base: ts.URL, c: &http.Client{Jar: jar}}
}

// do sends a request and returns status and body.
func (b *browser) do(method, path string, body io.Reader, ctype string, hdr ...string) (int, []byte, http.Header) {
	b.t.Helper()
	req, err := http.NewRequest(method, b.base+path, body)
	if err != nil {
		b.t.Fatal(err)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := b.c.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data, resp.Header
}

// postJSON sends v as JSON and decodes the answer into out (if non-nil).
func (b *browser) postJSON(path string, v, out any) int {
	b.t.Helper()
	raw, _ := json.Marshal(v)
	code, body, _ := b.do("POST", path, bytes.NewReader(raw), "application/json")
	if out != nil {
		_ = json.Unmarshal(body, out)
	}
	return code
}

// getJSON GETs path and decodes the answer into out.
func (b *browser) getJSON(path string, out any) int {
	b.t.Helper()
	code, body, _ := b.do("GET", path, nil, "")
	_ = json.Unmarshal(body, out)
	return code
}

// upload sends data as the multipart field "file" named name.
func (b *browser) upload(path, name string, data []byte) (int, []byte) {
	b.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", name)
	_, _ = fw.Write(data)
	_ = mw.Close()
	code, body, _ := b.do("POST", path, &buf, mw.FormDataContentType())
	return code, body
}

// testDeck returns the bytes of a small deck with one compressible photo.
func testDeck(t *testing.T) []byte {
	t.Helper()
	p := buildDeck(t, []mediaSpec{
		{name: "ppt/media/image1.png", data: photoPNG(t, 600, 400), referenced: true},
	})
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// waitSingle polls /api/compress/progress until a terminal state.
func (b *browser) waitSingle() ProgressResult {
	b.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		var p ProgressResult
		b.getJSON("/api/compress/progress", &p)
		if p.State == "done" || p.State == "cancelled" || p.State == "error" {
			return p
		}
		time.Sleep(50 * time.Millisecond)
	}
	b.t.Fatal("single job did not finish")
	return ProgressResult{}
}

// waitBatch polls /api/folder/progress until a terminal state.
func (b *browser) waitBatch() BatchProgressResult {
	b.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		var p BatchProgressResult
		b.getJSON("/api/folder/progress", &p)
		if p.State == "done" || p.State == "cancelled" || p.State == "error" {
			return p
		}
		time.Sleep(50 * time.Millisecond)
	}
	b.t.Fatal("batch job did not finish")
	return BatchProgressResult{}
}

// uploadResp is the JSON answer of POST /api/upload.
type uploadResp struct {
	FileID string `json:"fileId"`
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
}

func TestHealthz(t *testing.T) {
	ts, _ := startServer(t, testLimits())
	code, body, _ := newBrowser(t, ts).do("GET", "/healthz", nil, "")
	if code != 200 || string(body) != "ok" {
		t.Errorf("healthz = %d %q", code, body)
	}
}

func TestStaticFilesAndHeaders(t *testing.T) {
	ts, _ := startServer(t, testLimits())
	b := newBrowser(t, ts)
	code, body, hdr := b.do("GET", "/", nil, "")
	if code != 200 || !strings.Contains(string(body), "PPTX Compressor") {
		t.Fatalf("index = %d", code)
	}
	if hdr.Get("Content-Security-Policy") == "" || hdr.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("security headers missing")
	}
	if code, _, _ := b.do("GET", "/css/base.css", nil, ""); code != 200 {
		t.Errorf("/css/base.css = %d (fs.Sub prefix stripping)", code)
	}
	if code, _, _ := b.do("GET", "/api/nope", nil, ""); code != 404 {
		t.Errorf("unknown API = %d, want 404", code)
	}
}

func TestSingleFileFlow(t *testing.T) {
	ts, _ := startServer(t, testLimits())
	b := newBrowser(t, ts)

	// Upload.
	code, body := b.upload("/api/upload", "Quarterly review.pptx", testDeck(t))
	if code != 200 {
		t.Fatalf("upload = %d %s", code, body)
	}
	var up uploadResp
	_ = json.Unmarshal(body, &up)
	if up.FileID == "" || up.Name != "Quarterly review.pptx" || up.Bytes == 0 {
		t.Fatalf("upload response = %+v", up)
	}

	// Analyze: upstream AnalysisResult, path = display name.
	var res AnalysisResult
	if code := b.postJSON("/api/analyze", map[string]string{"fileId": up.FileID}, &res); code != 200 {
		t.Fatalf("analyze = %d", code)
	}
	if res.Error != "" || res.Path != "Quarterly review.pptx" || len(res.Media) != 1 {
		t.Fatalf("analysis = %+v", res)
	}

	// Preview: a base64 string, like GetImagePreview.
	var b64 string
	b.getJSON("/api/preview?part="+url.QueryEscape("ppt/media/image1.png"), &b64)
	if len(b64) < 100 {
		t.Errorf("preview too short: %d chars", len(b64))
	}

	// Start (ReplaceOriginal is ignored), poll, download.
	opts := CompressionOptions{Preset: "balanced", MinSizeKB: 1, ConvertOpaquePng: true, ReplaceOriginal: true}
	var started map[string]string
	if code := b.postJSON("/api/compress/start", map[string]any{"fileId": up.FileID, "options": opts}, &started); code != 200 || started["status"] != "running" {
		t.Fatalf("start = %d %v", code, started)
	}
	p := b.waitSingle()
	if p.State != "done" {
		t.Fatalf("state = %q %v", p.State, p.Errors)
	}
	if p.OutputPath != "Quarterly review_compressed.pptx" {
		t.Errorf("outputPath = %q (must be the file name only)", p.OutputPath)
	}
	if p.FileBytesAfter >= p.FileBytesBefore {
		t.Errorf("no saving: %d -> %d", p.FileBytesBefore, p.FileBytesAfter)
	}

	code, data, hdr := b.do("GET", "/api/compress/download", nil, "")
	if code != 200 {
		t.Fatalf("download = %d", code)
	}
	_, params, err := mime.ParseMediaType(hdr.Get("Content-Disposition"))
	if err != nil || params["filename"] != "Quarterly review_compressed.pptx" {
		t.Errorf("Content-Disposition = %q", hdr.Get("Content-Disposition"))
	}
	if int64(len(data)) != p.FileBytesAfter {
		t.Errorf("downloaded %d bytes, report says %d", len(data), p.FileBytesAfter)
	}
	// The download is a valid package whose relationships all resolve.
	out := filepath.Join(t.TempDir(), "out.pptx")
	_ = os.WriteFile(out, data, 0o644)
	pk, err := OpenPptx(out)
	if err != nil {
		t.Fatalf("downloaded file does not open: %v", err)
	}
	if err := pk.VerifyRelationships(); err != nil {
		t.Errorf("relationships broken: %v", err)
	}
}

func TestCancelQueuedJob(t *testing.T) {
	ts, _ := startServer(t, testLimits())
	b := newBrowser(t, ts)
	_, body := b.upload("/api/upload", "d.pptx", testDeck(t))
	var up uploadResp
	_ = json.Unmarshal(body, &up)

	// Occupy every slot so the job stays queued, then cancel it.
	old := jobSlots
	setJobSlots(1)
	defer func() { jobSlots = old }()
	_ = acquireSlot(t.Context())
	defer releaseSlot()

	b.postJSON("/api/compress/start", map[string]any{"fileId": up.FileID, "options": CompressionOptions{}}, nil)
	var p ProgressResult
	b.getJSON("/api/compress/progress", &p)
	if p.State != "queued" {
		t.Errorf("state = %q, want queued", p.State)
	}
	// A second start while one is pending is refused.
	if code := b.postJSON("/api/compress/start", map[string]any{"fileId": up.FileID}, nil); code != http.StatusConflict {
		t.Errorf("second start = %d, want 409", code)
	}
	b.postJSON("/api/cancel", map[string]any{}, nil)
	if p := b.waitSingle(); p.State != "cancelled" {
		t.Errorf("after cancel state = %q", p.State)
	}
	if code, _, _ := b.do("GET", "/api/compress/download", nil, ""); code != 404 {
		t.Errorf("download after cancel = %d, want 404", code)
	}
}

func TestSessionsAreIsolated(t *testing.T) {
	ts, srv := startServer(t, testLimits())
	alice, bob := newBrowser(t, ts), newBrowser(t, ts)

	_, body := alice.upload("/api/upload", "alice.pptx", testDeck(t))
	var up uploadResp
	_ = json.Unmarshal(body, &up)
	alice.postJSON("/api/analyze", map[string]string{"fileId": up.FileID}, nil)
	alice.postJSON("/api/compress/start", map[string]any{"fileId": up.FileID, "options": CompressionOptions{MinSizeKB: 1}}, nil)
	if p := alice.waitSingle(); p.State != "done" {
		t.Fatalf("alice state = %q", p.State)
	}

	// Bob cannot use Alice's file id, see her progress, previews or output.
	var res apiError
	if code := bob.postJSON("/api/analyze", map[string]string{"fileId": up.FileID}, &res); code != http.StatusGone || res.Code != "upload_missing" {
		t.Errorf("bob analyze alice's file = %d %+v", code, res)
	}
	var p ProgressResult
	bob.getJSON("/api/compress/progress", &p)
	if p.State != "idle" {
		t.Errorf("bob sees state %q", p.State)
	}
	if code, _, _ := bob.do("GET", "/api/compress/download", nil, ""); code != 404 {
		t.Errorf("bob download = %d, want 404", code)
	}
	if srv.store.count() != 2 {
		t.Errorf("sessions = %d, want 2", srv.store.count())
	}
}

func TestUploadRejections(t *testing.T) {
	lim := testLimits()
	lim.maxUploadBytes = 64 << 10
	lim.maxUncompressedBytes = 4 << 20
	lim.maxImagePixels = 10_000_000
	ts, _ := startServer(t, lim)
	b := newBrowser(t, ts)

	// Too large -> 413.
	big := append([]byte("PK\x03\x04"), make([]byte, 200<<10)...)
	if code, _ := b.upload("/api/upload", "big.pptx", big); code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversize = %d, want 413", code)
	}
	// Wrong extension / not a zip -> 422.
	if code, _ := b.upload("/api/upload", "notes.txt", []byte("hello")); code != http.StatusUnprocessableEntity {
		t.Errorf("non-pptx name = %d, want 422", code)
	}
	if code, _ := b.upload("/api/upload", "fake.pptx", []byte("not a zip at all")); code != http.StatusUnprocessableEntity {
		t.Errorf("non-zip = %d, want 422", code)
	}
	// Zip bomb: 32 MB of zeros deflates to a few KB.
	if code, body := b.upload("/api/upload", "bomb.pptx", zipBomb(t, 32<<20)); code != http.StatusUnprocessableEntity {
		t.Errorf("zip bomb = %d %s, want 422", code, body)
	}
	// Pixel bomb: a PNG header declaring 20000x20000 pixels.
	if code, body := b.upload("/api/upload", "pixels.pptx", pixelBombDeck(t)); code != http.StatusUnprocessableEntity ||
		!strings.Contains(string(body), "megapixels") {
		t.Errorf("pixel bomb = %d %s, want 422", code, body)
	}
}

// zipBomb returns a small zip whose single entry inflates to n bytes.
func zipBomb(t *testing.T, n int) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("ppt/media/blob.bin")
	_, _ = w.Write(make([]byte, n))
	_ = zw.Close()
	return buf.Bytes()
}

// pixelBombDeck returns a deck holding a PNG whose IHDR claims 20000x20000.
func pixelBombDeck(t *testing.T) []byte {
	var img bytes.Buffer
	_ = png.Encode(&img, image.NewGray(image.Rect(0, 0, 1, 1)))
	b := img.Bytes()
	// IHDR data starts at offset 16 (8 signature + 4 length + 4 type).
	binary.BigEndian.PutUint32(b[16:], 20000)
	binary.BigEndian.PutUint32(b[20:], 20000)
	binary.BigEndian.PutUint32(b[29:], crc32.ChecksumIEEE(b[12:29]))
	p := buildDeck(t, []mediaSpec{{name: "ppt/media/image1.png", data: b, referenced: true}})
	data, _ := os.ReadFile(p)
	return data
}

func TestCrossOriginPostRefused(t *testing.T) {
	ts, _ := startServer(t, testLimits())
	b := newBrowser(t, ts)
	code, _, _ := b.do("POST", "/api/cancel", strings.NewReader("{}"), "application/json", "Origin", "https://evil.example")
	if code != http.StatusForbidden {
		t.Errorf("cross-origin POST = %d, want 403", code)
	}
	code, _, _ = b.do("POST", "/api/cancel", strings.NewReader("{}"), "application/json", "Origin", ts.URL)
	if code != 200 {
		t.Errorf("same-origin POST = %d, want 200", code)
	}
}

func TestFolderPathTraversalRejected(t *testing.T) {
	ts, _ := startServer(t, testLimits())
	b := newBrowser(t, ts)
	b.postJSON("/api/folder/scan", map[string]any{"folder": "Decks", "files": []any{}}, nil)
	deck := testDeck(t)
	for _, p := range []string{"../x.pptx", "a/../../x.pptx", "/etc/x.pptx", "C:/x.pptx", `a\..\x.pptx`, "a//x.pptx", "./x.pptx", ""} {
		code, _ := b.upload("/api/folder/upload?path="+url.QueryEscape(p), "x.pptx", deck)
		if code != http.StatusBadRequest {
			t.Errorf("path %q = %d, want 400", p, code)
		}
	}
}

func TestFolderScanFiltersLikeUpstream(t *testing.T) {
	ts, _ := startServer(t, testLimits())
	b := newBrowser(t, ts)
	files := []map[string]any{
		{"path": "b.pptx", "bytes": 10},
		{"path": "a.pptx", "bytes": 20},
		{"path": "a_compressed.pptx", "bytes": 5}, // our own output
		{"path": "~$a.pptx", "bytes": 1},          // PowerPoint lock file
		{"path": "notes.docx", "bytes": 7},
		{"path": "sub/c.PPTX", "bytes": 30},
		{"path": "../evil.pptx", "bytes": 1},
	}
	var flat FolderScanResult
	b.postJSON("/api/folder/scan", map[string]any{"folder": "Decks", "recursive": false, "files": files}, &flat)
	if flat.Count != 2 || flat.Files[0].Path != "a.pptx" || flat.Files[1].Path != "b.pptx" || flat.TotalBytes != 30 {
		t.Errorf("non-recursive scan = %+v", flat)
	}
	var deep FolderScanResult
	b.postJSON("/api/folder/scan", map[string]any{"folder": "Decks", "recursive": true, "files": files}, &deep)
	if deep.Count != 3 || deep.Folder != "Decks" || deep.Limit != batchWarnThreshold {
		t.Errorf("recursive scan = %+v", deep)
	}
}

// runFolder scans, uploads both decks and runs a batch in outputMode,
// returning the final progress and the downloaded zip's entry names.
func runFolder(t *testing.T, b *browser, outputMode string) (BatchProgressResult, map[string]bool, string) {
	t.Helper()
	deck := testDeck(t)
	files := []map[string]any{
		{"path": "a.pptx", "bytes": len(deck)},
		{"path": "sub/b.pptx", "bytes": len(deck)},
	}
	var scan FolderScanResult
	b.postJSON("/api/folder/scan", map[string]any{"folder": "Decks", "recursive": true, "files": files}, &scan)
	if scan.Count != 2 {
		t.Fatalf("scan = %+v", scan)
	}
	for _, f := range scan.Files {
		if code, body := b.upload("/api/folder/upload?path="+url.QueryEscape(f.Path), filepath.Base(f.Path), deck); code != 200 {
			t.Fatalf("upload %s = %d %s", f.Path, code, body)
		}
	}
	req := map[string]any{
		"recursive": true, "outputMode": outputMode,
		"options": CompressionOptions{MinSizeKB: 1, ConvertOpaquePng: true},
		"files":   []string{"a.pptx", "sub/b.pptx"},
	}
	if code := b.postJSON("/api/folder/start", req, nil); code != 200 {
		t.Fatalf("start = %d", code)
	}
	p := b.waitBatch()
	if p.State != "done" {
		t.Fatalf("batch state = %q %v", p.State, p.Errors)
	}
	code, data, hdr := b.do("GET", "/api/folder/download", nil, "")
	if code != 200 {
		t.Fatalf("download = %d", code)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("zip: %v", err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	_, params, _ := mime.ParseMediaType(hdr.Get("Content-Disposition"))
	return p, names, params["filename"]
}

func TestFolderCopyMode(t *testing.T) {
	ts, _ := startServer(t, testLimits())
	b := newBrowser(t, ts)
	p, names, fname := runFolder(t, b, "copy")
	if !names["a_compressed.pptx"] || !names["sub/b_compressed.pptx"] || len(names) != 2 {
		t.Errorf("copy zip entries = %v", names)
	}
	if fname != "Decks_compressed.zip" || p.OutputPath != fname {
		t.Errorf("zip name = %q, outputPath = %q", fname, p.OutputPath)
	}
	for _, r := range p.Results {
		if r.State != "done" || (r.Path != "a.pptx" && r.Path != "sub/b.pptx") {
			t.Errorf("result row = %+v", r)
		}
	}
	// Run again (different mode) without re-uploading: the decks are kept.
	_, names, fname = runFolder(t, b, "archive")
	if !names["a.pptx"] || !names["sub/b.pptx"] || len(names) != 2 {
		t.Errorf("archive zip entries = %v", names)
	}
	if !strings.HasPrefix(fname, "compressed_pptx_") {
		t.Errorf("archive zip name = %q", fname)
	}
}

func TestFolderStartChecks(t *testing.T) {
	ts, _ := startServer(t, testLimits())
	b := newBrowser(t, ts)
	var e apiError
	if code := b.postJSON("/api/folder/start", map[string]any{"outputMode": "replace"}, &e); code != 400 || e.Code != "bad_mode" {
		t.Errorf("replace mode = %d %+v, want 400 bad_mode", code, e)
	}
	b.postJSON("/api/folder/scan", map[string]any{"folder": "Decks", "files": []map[string]any{{"path": "a.pptx", "bytes": 1}}}, nil)
	e = apiError{}
	code := b.postJSON("/api/folder/start", map[string]any{"outputMode": "copy", "files": []string{"a.pptx"}}, &e)
	if code != http.StatusConflict || e.Code != "upload_missing" || len(e.Missing) != 1 || e.Missing[0] != "a.pptx" {
		t.Errorf("start without uploads = %d %+v", code, e)
	}
}

func TestExpansionWithinLimitNoOverflow(t *testing.T) {
	const limit = 2 << 30 // 2 GiB
	cases := []struct {
		name  string
		sizes []uint64
		want  bool
	}{
		{"empty", nil, true},
		{"under", []uint64{1 << 30, 1 << 30}, true},
		{"exactly at limit", []uint64{limit}, true},
		{"one byte over", []uint64{limit, 1}, false},
		// A plain running total would wrap: 1000 + (2^64-500) = 500.
		{"wraparound", []uint64{1000, ^uint64(0) - 499}, false},
		{"max entry", []uint64{^uint64(0)}, false},
	}
	for _, c := range cases {
		if got := expansionWithinLimit(c.sizes, limit); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// GET calls without a session are answered from an empty session and create
// nothing: no session in the store and no workspace directory.
func TestGetWithoutSessionCreatesNothing(t *testing.T) {
	ts, srv := startServer(t, testLimits())
	b := newBrowser(t, ts)

	var p ProgressResult
	if code := b.getJSON("/api/compress/progress", &p); code != 200 || p.State != "idle" {
		t.Errorf("progress = %d %q, want 200 idle", code, p.State)
	}
	var bp BatchProgressResult
	if code := b.getJSON("/api/folder/progress", &bp); code != 200 || bp.State != "idle" {
		t.Errorf("folder progress = %d %q, want 200 idle", code, bp.State)
	}
	var b64 string
	if code := b.getJSON("/api/preview?part=ppt/media/image1.png", &b64); code != 200 || b64 != "" {
		t.Errorf("preview = %d %q, want 200 \"\"", code, b64)
	}
	if code, _, _ := b.do("GET", "/api/compress/download", nil, ""); code != http.StatusNotFound {
		t.Errorf("download = %d, want 404", code)
	}
	if n := srv.store.count(); n != 0 {
		t.Errorf("sessions = %d, want 0", n)
	}
	if dirs, _ := filepath.Glob(filepath.Join(srv.store.baseDir, "s-*")); len(dirs) != 0 {
		t.Errorf("workspaces created: %v", dirs)
	}
}

// Previews are served only for ppt/media/ parts of an analysed deck.
func TestPreviewRestrictions(t *testing.T) {
	ts, _ := startServer(t, testLimits())
	b := newBrowser(t, ts)
	code, body := b.upload("/api/upload", "Deck.pptx", testDeck(t))
	if code != 200 {
		t.Fatalf("upload = %d %s", code, body)
	}
	var up uploadResp
	_ = json.Unmarshal(body, &up)

	preview := func(part string) string {
		var s string
		b.getJSON("/api/preview?part="+url.QueryEscape(part), &s)
		return s
	}
	if s := preview("ppt/media/image1.png"); s != "" {
		t.Errorf("preview before analyze = %d chars, want none", len(s))
	}
	b.postJSON("/api/analyze", map[string]string{"fileId": up.FileID}, nil)
	if s := preview("ppt/media/image1.png"); len(s) < 100 {
		t.Errorf("media preview = %d chars, want a thumbnail", len(s))
	}
	for _, part := range []string{"ppt/presentation.xml", "[Content_Types].xml", "../ppt/media/image1.png"} {
		if s := preview(part); s != "" {
			t.Errorf("preview(%q) = %d chars, want none", part, len(s))
		}
	}
}

// A session the sweeper closed refuses new uploads instead of recreating its
// deleted workspace.
func TestClosedSessionRefusesUploads(t *testing.T) {
	ts, srv := startServer(t, testLimits())
	b := newBrowser(t, ts)
	if code, body := b.upload("/api/upload", "Deck.pptx", testDeck(t)); code != 200 {
		t.Fatalf("upload = %d %s", code, body)
	}
	// Mark the (only) session closed but leave it reachable, as if the
	// sweeper ran while this request was in flight.
	srv.store.mu.Lock()
	var sess *Session
	for _, s := range srv.store.sessions {
		sess = s
	}
	srv.store.mu.Unlock()
	sess.mu.Lock()
	sess.closed = true
	sess.mu.Unlock()

	if code, _ := b.upload("/api/upload", "Deck.pptx", testDeck(t)); code != http.StatusGone {
		t.Errorf("upload into closed session = %d, want 410", code)
	}
	var scan FolderScanResult
	b.postJSON("/api/folder/scan", map[string]any{"folder": "F", "files": []map[string]any{{"path": "a.pptx", "bytes": 1}}}, &scan)
	if code, _ := b.upload("/api/folder/upload?path=a.pptx", "a.pptx", testDeck(t)); code != http.StatusGone {
		t.Errorf("folder upload into closed session = %d, want 410", code)
	}
}

// Error messages lose their server paths before reaching the browser.
func TestScrubServerPaths(t *testing.T) {
	ws := filepath.Join(string(filepath.Separator)+"w", "s-123")
	s := &Session{workDir: ws}
	cases := map[string]string{
		`open pptx "` + filepath.Join(ws, "single", "abcdef", "Deck.pptx") + `": EOF`:           `open pptx "Deck.pptx": EOF`,
		`create output "` + filepath.Join(ws, "batch", "src", "sub", "a_compressed.pptx") + `"`: `create output "sub` + string(filepath.Separator) + `a_compressed.pptx"`,
		"finalize archive: " + filepath.Join(ws, "batch", "out", "x.zip"):                       "finalize archive: x.zip",
		"no path here": "no path here",
	}
	for in, want := range cases {
		if got := s.scrub(in); got != want {
			t.Errorf("scrub(%q) = %q, want %q", in, got, want)
		}
	}
	// snapshotBatch scrubs per-file errors too.
	s.batchProg.Results = []BatchFileResult{{Path: "a.pptx", State: "error", Error: "open " + filepath.Join(ws, "batch", "src", "a.pptx")}}
	if got := s.snapshotBatch().Results[0].Error; got != "open a.pptx" {
		t.Errorf("batch row error = %q", got)
	}
}
