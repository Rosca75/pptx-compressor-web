// =============================================================================
// webjobs_test.go — Parity of the session-scoped drivers with upstream's.
// =============================================================================
//
// webjobs.go mirrors upstream runCompression / runBatchCompression without
// globals. These tests run BOTH on identical copies of the same synthetic
// decks (built with the verbatim upstream test helpers buildDeck / deckInto)
// and check the web driver reports the same progress and produces the same
// bytes.
// =============================================================================

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

// newTestSession returns a session with its own temporary workspace.
func newTestSession(t *testing.T) *Session {
	t.Helper()
	return &Session{
		id:           newID(),
		workDir:      t.TempDir(),
		lastSeen:     time.Now(),
		batchUploads: map[string]int64{},
	}
}

// copyFile copies src to dst (creating parent folders).
func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// zipContents returns entry name -> bytes for the zip at p.
func zipContents(t *testing.T, p string) map[string][]byte {
	t.Helper()
	zr, err := zip.OpenReader(p)
	if err != nil {
		t.Fatalf("open zip %s: %v", p, err)
	}
	defer zr.Close()
	out := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		out[f.Name] = b
	}
	return out
}

// sortedResults orders per-image rows by part name (the worker pool finishes
// images in any order, upstream and web alike).
func sortedResults(r []ImageResult) []ImageResult {
	out := append([]ImageResult(nil), r...)
	sort.Slice(out, func(i, j int) bool { return out[i].PartName < out[j].PartName })
	return out
}

func TestRunSingleJobMatchesUpstream(t *testing.T) {
	deck := buildDeck(t, []mediaSpec{
		{name: "ppt/media/image1.png", data: photoPNG(t, 800, 600), referenced: true},
		{name: "ppt/media/image2.png", data: photoPNG(t, 300, 200), referenced: true},
		{name: "ppt/media/image3.png", data: photoPNG(t, 200, 200), referenced: false},
	})
	opts := CompressionOptions{Preset: "balanced", MinSizeKB: 1, ConvertOpaquePng: true, RemoveUnusedMedia: true}

	// Upstream driver on one copy...
	upDir := t.TempDir()
	upSrc := filepath.Join(upDir, "deck.pptx")
	copyFile(t, deck, upSrc)
	want := runSync(t, upSrc, opts)
	if want.State != "done" {
		t.Fatalf("upstream state = %q (%v)", want.State, want.Errors)
	}

	// ...web driver on another.
	s := newTestSession(t)
	webSrc := filepath.Join(s.workDir, "single", "id1", "deck.pptx")
	copyFile(t, deck, webSrc)
	s.running = true
	runSingleJob(context.Background(), s, webSrc, opts)
	got := s.snapshotSingle()

	if got.State != "done" {
		t.Fatalf("web state = %q (%v)", got.State, got.Errors)
	}
	if got.OutputPath != "deck_compressed.pptx" {
		t.Errorf("OutputPath = %q, want the file name only", got.OutputPath)
	}
	if got.TotalCount != want.TotalCount || got.ProcessedCount != want.ProcessedCount ||
		got.BytesBefore != want.BytesBefore || got.BytesAfter != want.BytesAfter ||
		got.FileBytesBefore != want.FileBytesBefore || got.FileBytesAfter != want.FileBytesAfter {
		t.Errorf("progress differs:\n web %+v\n upstream %+v", got, want)
	}
	gr, wr := sortedResults(got.Results), sortedResults(want.Results)
	if len(gr) != len(wr) {
		t.Fatalf("results: %d rows, upstream %d", len(gr), len(wr))
	}
	for i := range gr {
		if gr[i] != wr[i] {
			t.Errorf("result %d: web %+v, upstream %+v", i, gr[i], wr[i])
		}
	}

	// Same bytes out, and the session knows where the output is.
	wantBytes, _ := os.ReadFile(compressedOutputPath(upSrc))
	gotBytes, err := os.ReadFile(s.singleOutput)
	if err != nil {
		t.Fatalf("web output: %v", err)
	}
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Errorf("web output differs from upstream output (%d vs %d bytes)", len(gotBytes), len(wantBytes))
	}
	if s.running || s.cancel != nil {
		t.Error("finishJob did not mark the session idle")
	}
}

func TestRunSingleJobNeverReplacesSource(t *testing.T) {
	deck := buildDeck(t, []mediaSpec{
		{name: "ppt/media/image1.png", data: photoPNG(t, 400, 300), referenced: true},
	})
	s := newTestSession(t)
	src := filepath.Join(s.workDir, "single", "id1", "deck.pptx")
	copyFile(t, deck, src)
	before, _ := os.ReadFile(src)

	// Even if a client sends ReplaceOriginal, the upload copy stays intact.
	runSingleJob(context.Background(), s, src, CompressionOptions{MinSizeKB: 1, ReplaceOriginal: true})
	if st := s.snapshotSingle().State; st != "done" {
		t.Fatalf("state = %q", st)
	}
	after, _ := os.ReadFile(src)
	if !bytes.Equal(before, after) {
		t.Error("source upload was modified")
	}
	if filepath.Base(s.singleOutput) != "deck_compressed.pptx" {
		t.Errorf("output = %q", s.singleOutput)
	}
}

// batchFixture builds a.pptx and sub/b.pptx under root.
func batchFixture(t *testing.T, root string) {
	t.Helper()
	deckInto(t, filepath.Join(root, "a.pptx"))
	deckInto(t, filepath.Join(root, "sub", "b.pptx"))
}

func TestRunBatchJobArchiveMatchesUpstream(t *testing.T) {
	opts := CompressionOptions{Preset: "balanced", MinSizeKB: 1, ConvertOpaquePng: true}

	upRoot := t.TempDir()
	batchFixture(t, upRoot)
	want := runBatchSync(t, BatchCompressionRequest{Folder: upRoot, Recursive: true, OutputMode: "archive", Options: opts})
	if want.State != "done" {
		t.Fatalf("upstream state = %q", want.State)
	}

	s := newTestSession(t)
	// Same decks, byte for byte, in the session workspace.
	copyFile(t, filepath.Join(upRoot, "a.pptx"), filepath.Join(s.batchSrcDir(), "a.pptx"))
	copyFile(t, filepath.Join(upRoot, "sub", "b.pptx"), filepath.Join(s.batchSrcDir(), "sub", "b.pptx"))
	zipPath := filepath.Join(s.batchOutDir(), "out.zip")
	runBatchJob(context.Background(), s, batchJob{
		srcRoot: s.batchSrcDir(), files: []string{"a.pptx", "sub/b.pptx"},
		outputMode: "archive", opts: opts, zipPath: zipPath,
	})
	got := s.snapshotBatch()
	if got.State != "done" {
		t.Fatalf("web state = %q (%v)", got.State, got.Errors)
	}
	if got.OutputPath != "out.zip" || s.batchOutput != zipPath {
		t.Errorf("OutputPath = %q, batchOutput = %q", got.OutputPath, s.batchOutput)
	}
	if got.BytesBefore != want.BytesBefore || got.BytesAfter != want.BytesAfter ||
		got.ProcessedCount != want.ProcessedCount || got.TotalCount != want.TotalCount {
		t.Errorf("progress differs:\n web %+v\n upstream %+v", got, want)
	}
	for _, r := range got.Results {
		if filepath.IsAbs(r.Path) || r.Path == "" {
			t.Errorf("result path %q should be folder-relative", r.Path)
		}
	}

	// Archive layout = original relative names, same bytes as upstream.
	gz, wz := zipContents(t, zipPath), zipContents(t, want.OutputPath)
	if len(gz) != 2 || len(gz) != len(wz) {
		t.Fatalf("entries: web %d, upstream %d", len(gz), len(wz))
	}
	for name, b := range wz {
		if !bytes.Equal(gz[name], b) {
			t.Errorf("entry %q differs from upstream", name)
		}
	}
}

func TestRunBatchJobCopyZipsCompressedNames(t *testing.T) {
	opts := CompressionOptions{Preset: "balanced", MinSizeKB: 1, ConvertOpaquePng: true}

	upRoot := t.TempDir()
	batchFixture(t, upRoot)
	want := runBatchSync(t, BatchCompressionRequest{Folder: upRoot, Recursive: true, OutputMode: "copy", Options: opts})
	if want.State != "done" {
		t.Fatalf("upstream state = %q", want.State)
	}

	s := newTestSession(t)
	copyFile(t, filepath.Join(upRoot, "a.pptx"), filepath.Join(s.batchSrcDir(), "a.pptx"))
	copyFile(t, filepath.Join(upRoot, "sub", "b.pptx"), filepath.Join(s.batchSrcDir(), "sub", "b.pptx"))
	zipPath := filepath.Join(s.batchOutDir(), "Decks_compressed.zip")
	runBatchJob(context.Background(), s, batchJob{
		srcRoot: s.batchSrcDir(), files: []string{"a.pptx", "sub/b.pptx"},
		outputMode: "copy", opts: opts, zipPath: zipPath,
	})
	got := s.snapshotBatch()
	if got.State != "done" {
		t.Fatalf("web state = %q (%v)", got.State, got.Errors)
	}

	// Copy layout = "<rel dir>/<name>_compressed.pptx", same bytes as the
	// copies upstream leaves next to each original.
	gz := zipContents(t, zipPath)
	wantEntries := map[string]string{
		"a_compressed.pptx":     filepath.Join(upRoot, "a_compressed.pptx"),
		"sub/b_compressed.pptx": filepath.Join(upRoot, "sub", "b_compressed.pptx"),
	}
	if len(gz) != len(wantEntries) {
		t.Fatalf("zip entries = %v", keysOf(gz))
	}
	for entry, upPath := range wantEntries {
		up, err := os.ReadFile(upPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(gz[entry], up) {
			t.Errorf("entry %q differs from upstream copy", entry)
		}
	}
	// The intermediate _compressed files were moved into the zip.
	if _, err := os.Stat(filepath.Join(s.batchSrcDir(), "a_compressed.pptx")); err == nil {
		t.Error("intermediate copy left in the workspace")
	}
}

func TestRunBatchJobCancelledLeavesNoZip(t *testing.T) {
	s := newTestSession(t)
	deckInto(t, filepath.Join(s.batchSrcDir(), "a.pptx"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	zipPath := filepath.Join(s.batchOutDir(), "x.zip")
	runBatchJob(ctx, s, batchJob{srcRoot: s.batchSrcDir(), files: []string{"a.pptx"}, outputMode: "copy", zipPath: zipPath})
	if st := s.snapshotBatch().State; st != "cancelled" {
		t.Errorf("state = %q, want cancelled", st)
	}
	if _, err := os.Stat(zipPath); err == nil {
		t.Error("a cancelled batch left a zip behind")
	}
}

func TestJobQueuesWhenSlotsAreFull(t *testing.T) {
	// One slot, already taken: the job must report "queued" until it frees.
	old := jobSlots
	setJobSlots(1)
	defer func() { jobSlots = old }()
	if err := acquireSlot(context.Background()); err != nil {
		t.Fatal(err)
	}

	deck := buildDeck(t, []mediaSpec{{name: "ppt/media/image1.png", data: photoPNG(t, 200, 200), referenced: true}})
	s := newTestSession(t)
	src := filepath.Join(s.workDir, "single", "id", "d.pptx")
	copyFile(t, deck, src)
	s.singleProg = ProgressResult{State: "queued"}
	s.running = true
	done := make(chan struct{})
	go func() { runSingleJob(context.Background(), s, src, CompressionOptions{MinSizeKB: 1}); close(done) }()

	time.Sleep(100 * time.Millisecond)
	if st := s.snapshotSingle().State; st != "queued" {
		t.Errorf("state while waiting = %q, want queued", st)
	}
	releaseSlot()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("job did not finish after the slot was freed")
	}
	if st := s.snapshotSingle().State; st != "done" {
		t.Errorf("final state = %q", st)
	}
}

func TestSweepExpiresIdleSessions(t *testing.T) {
	st, err := newSessionStore(t.TempDir(), time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := os.MkdirTemp(st.baseDir, "s-")
	cancelled := false
	s := &Session{id: "x", workDir: dir, lastSeen: time.Now(), cancel: func() { cancelled = true }}
	st.sessions[s.id] = s

	st.sweep(time.Now()) // not idle yet
	if st.count() != 1 {
		t.Fatal("active session was swept")
	}
	st.sweep(time.Now().Add(2 * time.Minute))
	if st.count() != 0 {
		t.Error("idle session was not swept")
	}
	if !cancelled {
		t.Error("idle session's job was not cancelled")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("idle session's workspace was not removed")
	}
}

func TestBatchZipName(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if got := batchZipName("Decks", "copy", now); got != "Decks_compressed.zip" {
		t.Errorf("copy name = %q", got)
	}
	if got := batchZipName("Decks", "archive", now); got != "compressed_pptx_20260102_030405.zip" {
		t.Errorf("archive name = %q", got)
	}
}
