// =============================================================================
// batch.go — Folder (batch) compression: scan a directory and compress every
//            .pptx in it with one shared set of options.
// =============================================================================
//
// This is the folder-mode counterpart to the single-file pipeline. The flow is:
//
//   1. ScanFolder  — read-only preview: how many decks, combined size, and a
//                    soft over-limit warning (see batchWarnThreshold).
//   2. StartBatchCompression — launch runBatchCompression on a goroutine.
//   3. GetBatchProgress — polled by the frontend for file-level progress.
//
// runBatchCompression reuses compressFileCore (in compressor.go) once per file,
// so every golden rule (never enlarge, verify before replace, never damage the
// source) is enforced per deck exactly as in single-file mode. The three output
// modes only change WHERE each verified result lands:
//
//   "replace" — overwrite each original in place (core does the safe rename);
//   "copy"    — leave "<name>_compressed.pptx" next to each original;
//   "archive" — stage each result in a temp file, add it to one .zip in the
//               scanned folder, then delete the temp; originals untouched.
// =============================================================================

package main

import (
	"archive/zip"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// batchWarnThreshold is the soft file-count limit. There is no hard cap: above
// this the scan sets OverLimit so the frontend can warn and let the user confirm
// or cancel before compressing a very large folder.
const batchWarnThreshold = 200

// =============================================================================
// scanFolder — read-only inventory of the .pptx files in a folder
// =============================================================================

// scanFolder walks folder (top-level only, or recursively) and returns every
// compressible .pptx it finds, together with the combined size and the soft
// over-limit flag. It never modifies anything.
func scanFolder(folder string, recursive bool) FolderScanResult {
	res := FolderScanResult{
		Folder:    folder,
		Recursive: recursive,
		Limit:     batchWarnThreshold,
		Files:     []FolderFileInfo{},
	}

	info, err := os.Stat(folder)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if !info.IsDir() {
		res.Error = "not a folder: " + folder
		return res
	}

	// add records one discovered deck into the result.
	add := func(path string, size int64) {
		res.Files = append(res.Files, FolderFileInfo{Path: path, Bytes: size})
		res.TotalBytes += size
	}

	if recursive {
		// WalkDir visits every entry under folder; we ignore per-entry errors
		// (an unreadable subfolder should not sink the whole scan).
		_ = filepath.WalkDir(folder, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() || !isBatchCandidate(path) {
				return nil
			}
			if fi, ierr := d.Info(); ierr == nil {
				add(path, fi.Size())
			}
			return nil
		})
	} else {
		entries, rerr := os.ReadDir(folder)
		if rerr != nil {
			res.Error = rerr.Error()
			return res
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			full := filepath.Join(folder, e.Name())
			if !isBatchCandidate(full) {
				continue
			}
			if fi, ierr := e.Info(); ierr == nil {
				add(full, fi.Size())
			}
		}
	}

	// Stable, path-sorted order so the preview and the run agree.
	sort.Slice(res.Files, func(i, j int) bool { return res.Files[i].Path < res.Files[j].Path })
	res.Count = len(res.Files)
	res.OverLimit = res.Count > batchWarnThreshold
	return res
}

// isBatchCandidate reports whether path is a .pptx we should compress. It skips
// non-.pptx files, our own "_compressed.pptx" outputs (so re-scanning a folder
// after a copy-mode run does not recompress prior results), and PowerPoint's
// "~$" lock/temporary files.
func isBatchCandidate(path string) bool {
	lower := strings.ToLower(path)
	if !strings.HasSuffix(lower, ".pptx") {
		return false
	}
	if strings.HasSuffix(lower, "_compressed.pptx") {
		return false
	}
	if strings.HasPrefix(filepath.Base(path), "~$") {
		return false
	}
	return true
}

// =============================================================================
// runBatchCompression — the whole batch job
// =============================================================================

// runBatchCompression compresses every .pptx in req.Folder with req.Options and
// records the outcome in the shared batchProgress. It runs on its own goroutine
// (spawned by StartBatchCompression); ctx cancellation stops it between files.
func runBatchCompression(ctx context.Context, req BatchCompressionRequest) {
	// Re-scan at run time so the authoritative file list reflects the folder as
	// it is now, not whatever the preview captured earlier.
	scan := scanFolder(req.Folder, req.Recursive)
	if scan.Error != "" {
		finishBatchError("scan: " + scan.Error)
		return
	}

	jobMutex.Lock()
	batchProgress = BatchProgressResult{
		State:      "running",
		TotalCount: scan.Count,
		OutputMode: req.OutputMode,
		Results:    make([]BatchFileResult, 0, scan.Count),
	}
	jobMutex.Unlock()

	// Per-file options are the shared options with ReplaceOriginal forced to
	// match the batch output mode (the request's own ReplaceOriginal is ignored).
	opts := req.Options
	opts.ReplaceOriginal = req.OutputMode == "replace"

	// Archive mode writes all results into one .zip in the scanned folder.
	var (
		zw          *zip.Writer
		zf          *os.File
		archivePath string
	)
	if req.OutputMode == "archive" {
		archivePath = filepath.Join(req.Folder,
			"compressed_pptx_"+time.Now().Format("20060102_150405")+".zip")
		f, cerr := os.Create(archivePath)
		if cerr != nil {
			finishBatchError("create archive: " + cerr.Error())
			return
		}
		zf = f
		zw = zip.NewWriter(f)
	}

	for _, fi := range scan.Files {
		// Stop between files if cancelled.
		if ctx.Err() != nil {
			break
		}

		jobMutex.Lock()
		batchProgress.CurrentFile = fi.Path
		jobMutex.Unlock()

		row := compressOneForBatch(ctx, fi.Path, opts, req.OutputMode, zw, req.Folder, archivePath)

		jobMutex.Lock()
		batchProgress.ProcessedCount++
		if row.State == "done" {
			batchProgress.BytesBefore += row.BeforeBytes
			batchProgress.BytesAfter += row.AfterBytes
		}
		batchProgress.Results = append(batchProgress.Results, row)
		jobMutex.Unlock()
	}

	// Finalise the archive (if any) before publishing the terminal state.
	if zw != nil {
		_ = zw.Close()
	}
	if zf != nil {
		_ = zf.Close()
	}

	cancelled := ctx.Err() != nil

	jobMutex.Lock()
	if cancelled {
		batchProgress.State = "cancelled"
	} else {
		batchProgress.State = "done"
		if req.OutputMode == "archive" {
			batchProgress.OutputPath = archivePath
		} else {
			batchProgress.OutputPath = req.Folder
		}
	}
	jobMutex.Unlock()

	// Discard a partial archive on cancellation so we never leave a half-written
	// .zip behind.
	if cancelled && req.OutputMode == "archive" && archivePath != "" {
		removeFile(archivePath)
	}
}

// compressOneForBatch compresses a single deck for the batch and returns its
// report row. For "archive" mode the verified output is staged in a temp file,
// appended to the shared zip writer, then deleted; for "copy"/"replace" the core
// leaves the result in place.
func compressOneForBatch(
	ctx context.Context,
	srcPath string,
	opts CompressionOptions,
	outputMode string,
	zw *zip.Writer,
	folder string,
	archivePath string,
) BatchFileResult {
	row := BatchFileResult{Path: srcPath}

	// Choose where the verified output is written. Archive mode uses a unique
	// temp path (the real deliverable is the zip); the other modes use the
	// "<name>_compressed.pptx" staging path the core already knows.
	var stagingPath string
	if outputMode == "archive" {
		stagingPath = filepath.Join(os.TempDir(),
			"pptxc_"+strconv.FormatInt(time.Now().UnixNano(), 10)+".pptx")
	} else {
		stagingPath = compressedOutputPath(srcPath)
	}

	// nil callbacks: the batch tracks progress at file granularity, so we do not
	// need the core's per-image notifications.
	oc, err := compressFileCore(ctx, srcPath, opts, stagingPath, nil, nil)
	switch {
	case err != nil:
		row.State = "error"
		row.Error = err.Error()
		return row
	case oc.cancelled:
		// Cancelled before an output was written — nothing to clean up.
		row.State = "skipped"
		return row
	}

	row.State = "done"
	row.BeforeBytes = oc.fileBytesBefore
	row.AfterBytes = oc.fileBytesAfter

	if outputMode == "archive" {
		if aerr := addFileToZip(zw, oc.outputPath, archiveEntryName(folder, srcPath)); aerr != nil {
			row.State = "error"
			row.Error = "archive: " + aerr.Error()
		}
		removeFile(oc.outputPath) // temp staging no longer needed
		row.OutputPath = archivePath
	} else {
		row.OutputPath = oc.outputPath
	}
	return row
}

// =============================================================================
// Archive helpers
// =============================================================================

// archiveEntryName is the path a source deck should occupy inside the archive.
// It preserves the file's location relative to the scanned folder (so decks in
// subfolders keep their structure and cannot collide), using forward slashes as
// zip requires.
func archiveEntryName(folder, srcPath string) string {
	rel, err := filepath.Rel(folder, srcPath)
	if err != nil {
		rel = filepath.Base(srcPath)
	}
	return filepath.ToSlash(rel)
}

// addFileToZip copies the bytes at srcPath into the archive under entryName.
// The entry is STORED (not re-deflated): a .pptx is already a compressed zip, so
// re-compressing it wastes CPU for no real gain.
func addFileToZip(zw *zip.Writer, srcPath, entryName string) error {
	data, err := os.ReadFile(srcPath)
	if err != nil {
		return err
	}
	hdr := &zip.FileHeader{Name: entryName, Method: zip.Store}
	hdr.Modified = time.Now()
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

// finishBatchError records a fatal batch failure in the shared progress.
func finishBatchError(msg string) {
	jobMutex.Lock()
	batchProgress.State = "error"
	batchProgress.Errors = append(batchProgress.Errors, msg)
	jobMutex.Unlock()
}
