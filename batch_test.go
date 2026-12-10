// =============================================================================
// batch_test.go — Tests for folder (batch) compression: scan + the three output
//                 modes (copy / replace / archive) + cancellation.
// =============================================================================

package main

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// deckInto builds a valid deck (one referenced photo PNG that compresses well)
// and copies it to destPath inside a shared scan folder, creating parent
// directories as needed. Returns destPath for convenience.
func deckInto(t *testing.T, destPath string) string {
	t.Helper()
	src := buildDeck(t, []mediaSpec{
		{name: "ppt/media/image1.png", data: photoPNG(t, 800, 600), referenced: true},
	})
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read built deck: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(destPath, data, 0o644); err != nil {
		t.Fatalf("write deck %q: %v", destPath, err)
	}
	return destPath
}

// runBatchSync runs the batch pipeline synchronously and returns the final
// progress, mirroring runSync for single-file runs.
func runBatchSync(t *testing.T, req BatchCompressionRequest) BatchProgressResult {
	t.Helper()
	jobMutex.Lock()
	batchProgress = BatchProgressResult{}
	jobMutex.Unlock()

	runBatchCompression(context.Background(), req)

	jobMutex.Lock()
	defer jobMutex.Unlock()
	return batchProgress
}

// -----------------------------------------------------------------------------
// scanFolder
// -----------------------------------------------------------------------------

func TestScanFolderSkipsAndCounts(t *testing.T) {
	root := t.TempDir()
	deckInto(t, filepath.Join(root, "a.pptx"))
	deckInto(t, filepath.Join(root, "b.pptx"))
	deckInto(t, filepath.Join(root, "sub", "c.pptx"))

	// Decoys that must never be picked up.
	deckInto(t, filepath.Join(root, "old_compressed.pptx")) // our own output
	if err := os.WriteFile(filepath.Join(root, "~$lock.pptx"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Top-level only: a.pptx + b.pptx (skip subfolder, compressed, lock, txt).
	flat := scanFolder(root, false)
	if flat.Error != "" {
		t.Fatalf("scan error: %s", flat.Error)
	}
	if flat.Count != 2 {
		t.Errorf("flat count = %d, want 2 (files=%v)", flat.Count, flat.Files)
	}
	if flat.TotalBytes <= 0 {
		t.Errorf("flat totalBytes = %d, want > 0", flat.TotalBytes)
	}
	if flat.Limit != batchWarnThreshold {
		t.Errorf("limit = %d, want %d", flat.Limit, batchWarnThreshold)
	}
	if flat.OverLimit {
		t.Errorf("overLimit should be false for 2 files")
	}

	// Recursive: also picks up sub/c.pptx.
	rec := scanFolder(root, true)
	if rec.Count != 3 {
		t.Errorf("recursive count = %d, want 3 (files=%v)", rec.Count, rec.Files)
	}
}

func TestScanFolderErrors(t *testing.T) {
	res := scanFolder(filepath.Join(t.TempDir(), "does-not-exist"), false)
	if res.Error == "" {
		t.Errorf("expected error for missing folder")
	}
}

// -----------------------------------------------------------------------------
// copy mode
// -----------------------------------------------------------------------------

func TestBatchCopyMode(t *testing.T) {
	root := t.TempDir()
	a := deckInto(t, filepath.Join(root, "a.pptx"))
	b := deckInto(t, filepath.Join(root, "b.pptx"))
	aSize, bSize := fileSize(a), fileSize(b)

	prog := runBatchSync(t, BatchCompressionRequest{
		Folder:     root,
		OutputMode: "copy",
		Options:    CompressionOptions{Preset: "balanced", MinSizeKB: 1, ConvertOpaquePng: true},
	})

	if prog.State != "done" {
		t.Fatalf("state = %q, errors = %v", prog.State, prog.Errors)
	}
	if prog.ProcessedCount != 2 || prog.TotalCount != 2 {
		t.Fatalf("processed/total = %d/%d, want 2/2", prog.ProcessedCount, prog.TotalCount)
	}
	for _, r := range prog.Results {
		if r.State != "done" {
			t.Errorf("%s: state = %q, err = %s", r.Path, r.State, r.Error)
		}
	}
	// Copies exist alongside the originals, and the originals are untouched.
	for _, src := range []string{a, b} {
		out := compressedOutputPath(src)
		if _, err := os.Stat(out); err != nil {
			t.Errorf("expected copy %q: %v", out, err)
		}
	}
	if fileSize(a) != aSize || fileSize(b) != bSize {
		t.Errorf("originals were modified in copy mode")
	}
	if prog.BytesBefore <= 0 || prog.BytesAfter <= 0 {
		t.Errorf("aggregate bytes not recorded: before=%d after=%d", prog.BytesBefore, prog.BytesAfter)
	}
	if prog.OutputPath != root {
		t.Errorf("outputPath = %q, want folder %q", prog.OutputPath, root)
	}
}

// -----------------------------------------------------------------------------
// replace mode
// -----------------------------------------------------------------------------

func TestBatchReplaceMode(t *testing.T) {
	root := t.TempDir()
	a := deckInto(t, filepath.Join(root, "a.pptx"))
	before := fileSize(a)

	prog := runBatchSync(t, BatchCompressionRequest{
		Folder:     root,
		OutputMode: "replace",
		Options:    CompressionOptions{Preset: "balanced", MinSizeKB: 1, ConvertOpaquePng: true},
	})

	if prog.State != "done" {
		t.Fatalf("state = %q, errors = %v", prog.State, prog.Errors)
	}
	// The original was replaced in place and shrank; no _compressed copy left.
	if _, err := os.Stat(compressedOutputPath(a)); err == nil {
		t.Errorf("replace mode should not leave a _compressed copy")
	}
	if fileSize(a) >= before {
		t.Errorf("replaced file did not shrink: %d -> %d", before, fileSize(a))
	}
	if prog.Results[0].OutputPath != a {
		t.Errorf("output path = %q, want original %q", prog.Results[0].OutputPath, a)
	}
}

// -----------------------------------------------------------------------------
// archive mode
// -----------------------------------------------------------------------------

func TestBatchArchiveMode(t *testing.T) {
	root := t.TempDir()
	a := deckInto(t, filepath.Join(root, "a.pptx"))
	b := deckInto(t, filepath.Join(root, "sub", "b.pptx"))
	aSize, bSize := fileSize(a), fileSize(b)

	prog := runBatchSync(t, BatchCompressionRequest{
		Folder:     root,
		Recursive:  true,
		OutputMode: "archive",
		Options:    CompressionOptions{Preset: "balanced", MinSizeKB: 1, ConvertOpaquePng: true},
	})

	if prog.State != "done" {
		t.Fatalf("state = %q, errors = %v", prog.State, prog.Errors)
	}
	if prog.OutputPath == "" || filepath.Ext(prog.OutputPath) != ".zip" {
		t.Fatalf("archive output path = %q, want a .zip", prog.OutputPath)
	}

	// Originals are untouched and no _compressed copies were left behind.
	if fileSize(a) != aSize || fileSize(b) != bSize {
		t.Errorf("originals were modified in archive mode")
	}
	if _, err := os.Stat(compressedOutputPath(a)); err == nil {
		t.Errorf("archive mode should not leave a _compressed copy")
	}

	// The archive contains one valid .pptx per source, under folder-relative
	// names (so the subfolder deck keeps its path).
	zr, err := zip.OpenReader(prog.OutputPath)
	if err != nil {
		t.Fatalf("open archive: %v", err)
	}
	defer zr.Close()
	if len(zr.File) != 2 {
		t.Fatalf("archive has %d entries, want 2", len(zr.File))
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	if !names["a.pptx"] || !names["sub/b.pptx"] {
		t.Errorf("archive entry names = %v, want a.pptx and sub/b.pptx", names)
	}
}

// -----------------------------------------------------------------------------
// cancellation
// -----------------------------------------------------------------------------

func TestBatchCancelBeforeStart(t *testing.T) {
	root := t.TempDir()
	a := deckInto(t, filepath.Join(root, "a.pptx"))

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel up front: the loop should stop before touching any file

	jobMutex.Lock()
	batchProgress = BatchProgressResult{}
	jobMutex.Unlock()

	runBatchCompression(ctx, BatchCompressionRequest{
		Folder:     root,
		OutputMode: "copy",
		Options:    CompressionOptions{Preset: "balanced", MinSizeKB: 1},
	})

	jobMutex.Lock()
	prog := batchProgress
	jobMutex.Unlock()

	if prog.State != "cancelled" {
		t.Fatalf("state = %q, want cancelled", prog.State)
	}
	// Nothing should have been produced.
	if _, err := os.Stat(compressedOutputPath(a)); err == nil {
		t.Errorf("cancelled batch should not produce a copy")
	}
}
