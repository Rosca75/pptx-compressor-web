// =============================================================================
// webjobs.go — Session-scoped compression drivers (no package globals).
// =============================================================================
//
// Upstream has two drivers that report progress through package globals:
//   - runCompression      (compressor.go) -> jobProgress
//   - runBatchCompression (batch.go)      -> batchProgress
// Both stay in the verbatim copy (their tests still run), but a web server
// cannot share one global between users. The two functions below mirror
// those drivers step by step, writing into a *Session instead. The heavy
// lifting is still done by the verbatim, global-free engine functions:
// compressFileCore, compressOneForBatch, archiveEntryName and addFileToZip.
//
// Concurrency: every job first takes a slot from jobSlots, a counting
// semaphore sized by MAX_CONCURRENT_JOBS. While it waits the job reports the
// state "queued" (the frontend shows the progress bar at 0%). Decks and their
// decoded images live in RAM, so this cap is what bounds memory use.
// =============================================================================

package main

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"time"
)

// jobSlots is a counting semaphore: sending takes a slot, receiving frees it.
// main() replaces it with one sized from MAX_CONCURRENT_JOBS before serving.
var jobSlots = make(chan struct{}, 2)

// setJobSlots resizes the semaphore. Only call it before any job runs.
func setJobSlots(n int) {
	if n < 1 {
		n = 1
	}
	jobSlots = make(chan struct{}, n)
}

// acquireSlot blocks until a job slot is free or ctx is cancelled.
func acquireSlot(ctx context.Context) error {
	select {
	case jobSlots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// releaseSlot frees a slot taken by acquireSlot.
func releaseSlot() { <-jobSlots }

// finishJob marks the session idle again. Every job goroutine defers it.
func (s *Session) finishJob() {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel() // release the context's resources
	}
	s.cancel = nil
	s.running = false
	s.mu.Unlock()
}

// =============================================================================
// runSingleJob — mirror of upstream runCompression
// =============================================================================

// runSingleJob compresses one uploaded deck (srcPath, inside the session's
// workspace) and records progress in s.singleProg. It runs on its own
// goroutine; ctx cancellation stops it between images (and kills ffmpeg).
//
// Differences from upstream runCompression, all forced by the web context:
//   - progress goes to the session, not to the jobProgress global;
//   - ReplaceOriginal is always false (the "original" is our own upload copy:
//     the deliverable is a download);
//   - OutputPath reports the file NAME only, never a server path.
func runSingleJob(ctx context.Context, s *Session, srcPath string, reqOpts CompressionOptions) {
	defer s.finishJob()

	// Wait for a free slot ("queued" was set by the Start handler).
	if err := acquireSlot(ctx); err != nil {
		s.mu.Lock()
		s.singleProg.State = "cancelled"
		s.mu.Unlock()
		return
	}
	defer releaseSlot()

	s.mu.Lock()
	s.singleProg.State = "running"
	s.mu.Unlock()

	// Same option handling as upstream, plus the web rule: never replace.
	opts := resolveOptions(reqOpts)
	opts.ReplaceOriginal = false

	// "<name>_compressed.pptx" next to the uploaded copy (inside the
	// upload's private folder), as upstream does next to the original.
	stagingPath := compressedOutputPath(srcPath)

	// onStart seeds the progress once the media count is known (same as
	// upstream, including the stale-checksum warnings).
	onStart := func(total int, warnings []string) {
		s.mu.Lock()
		s.singleProg = ProgressResult{
			State:      "running",
			TotalCount: total,
			Results:    make([]ImageResult, 0, total),
			Errors:     warnings,
		}
		s.mu.Unlock()
	}

	// onPart records one processed media part (same fields as upstream).
	onPart := func(r workResult, after int64) {
		s.mu.Lock()
		s.singleProg.ProcessedCount++
		s.singleProg.CurrentFile = r.oldName
		s.singleProg.BytesBefore += r.before
		s.singleProg.BytesAfter += after
		s.singleProg.Results = append(s.singleProg.Results, ImageResult{
			PartName:    r.oldName,
			Action:      r.action,
			BeforeBytes: r.before,
			AfterBytes:  after,
		})
		if r.err != nil {
			s.singleProg.Errors = append(s.singleProg.Errors, r.err.Error())
		}
		s.mu.Unlock()
	}

	oc, err := compressFileCore(ctx, srcPath, opts, stagingPath, onStart, onPart)

	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err != nil:
		s.singleProg.State = "error"
		s.singleProg.Errors = append(s.singleProg.Errors, err.Error())
	case oc.cancelled:
		s.singleProg.State = "cancelled"
	default:
		s.singleProg.State = "done"
		s.singleProg.OutputPath = filepath.Base(oc.outputPath)
		s.singleProg.FileBytesBefore = oc.fileBytesBefore
		s.singleProg.FileBytesAfter = oc.fileBytesAfter
		s.singleOutput = oc.outputPath
		// The report replaces the analysis view (a new Analyze re-caches
		// it), so free the in-memory copy of the deck used for thumbnails.
		s.analyzed = nil
	}
}

// =============================================================================
// runBatchJob — mirror of upstream runBatchCompression
// =============================================================================

// batchJob is everything runBatchJob needs, captured by the Start handler
// while it holds the session lock.
type batchJob struct {
	srcRoot    string             // folder the relative paths hang off (workspace)
	files      []string           // relative, slash-separated deck paths, sorted
	outputMode string             // "copy" or "archive" ("replace" is rejected)
	opts       CompressionOptions // shared options for every deck
	zipPath    string             // absolute path of the .zip to produce
}

// runBatchJob compresses every deck of job and collects the results into ONE
// .zip that the browser downloads:
//
//	"copy"    -> each entry is "<rel dir>/<name>_compressed.pptx"
//	"archive" -> each entry keeps the original relative path (upstream's
//	             archive layout, produced by compressOneForBatch itself)
//
// Progress goes into s.batchProg; every path it reports is relative to the
// folder the user picked (never a server path).
func runBatchJob(ctx context.Context, s *Session, job batchJob) {
	defer s.finishJob()

	if err := acquireSlot(ctx); err != nil {
		s.mu.Lock()
		s.batchProg.State = "cancelled"
		s.mu.Unlock()
		return
	}
	defer releaseSlot()

	// Same initial progress as upstream runBatchCompression.
	s.mu.Lock()
	s.batchProg = BatchProgressResult{
		State:      "running",
		TotalCount: len(job.files),
		OutputMode: job.outputMode,
		Results:    make([]BatchFileResult, 0, len(job.files)),
	}
	s.mu.Unlock()

	// Per-file options: upstream forces ReplaceOriginal from the output mode;
	// the web edition never replaces anything.
	opts := job.opts
	opts.ReplaceOriginal = false

	// Both web output modes produce one zip (upstream's archive mode does the
	// same, inside the scanned folder).
	if err := os.MkdirAll(filepath.Dir(job.zipPath), 0o700); err != nil {
		s.batchFatal("create archive: " + err.Error())
		return
	}
	zf, err := os.Create(job.zipPath)
	if err != nil {
		s.batchFatal("create archive: " + err.Error())
		return
	}
	zw := zip.NewWriter(zf)

	for _, rel := range job.files {
		// Stop between files if cancelled (same as upstream).
		if ctx.Err() != nil {
			break
		}
		s.mu.Lock()
		s.batchProg.CurrentFile = rel
		s.mu.Unlock()

		srcPath := filepath.Join(job.srcRoot, filepath.FromSlash(rel))
		var row BatchFileResult
		if job.outputMode == "archive" {
			// Upstream's archive path: stage in a temp file, add it to zw
			// under the original relative name, delete the temp.
			row = compressOneForBatch(ctx, srcPath, opts, "archive", zw, job.srcRoot, job.zipPath)
		} else {
			// Upstream's copy path writes "<name>_compressed.pptx" next to
			// the source; we then move that file into the zip.
			row = compressOneForBatch(ctx, srcPath, opts, "copy", nil, job.srcRoot, "")
			if row.State == "done" {
				if aerr := addFileToZip(zw, row.OutputPath, archiveEntryName(job.srcRoot, row.OutputPath)); aerr != nil {
					row.State = "error"
					row.Error = "archive: " + aerr.Error()
				}
				removeFile(row.OutputPath) // now inside the zip; free the disk
			}
		}

		// Report relative paths only: the server layout is not the user's.
		row.Path = rel
		if row.State == "done" {
			row.OutputPath = filepath.Base(job.zipPath)
		} else {
			row.OutputPath = ""
		}

		s.mu.Lock()
		s.batchProg.ProcessedCount++
		if row.State == "done" {
			s.batchProg.BytesBefore += row.BeforeBytes
			s.batchProg.BytesAfter += row.AfterBytes
		}
		s.batchProg.Results = append(s.batchProg.Results, row)
		s.mu.Unlock()
	}

	// Finalise the archive before publishing the terminal state.
	zerr := zw.Close()
	if cerr := zf.Close(); zerr == nil {
		zerr = cerr
	}

	cancelled := ctx.Err() != nil
	if cancelled || zerr != nil {
		// Never leave a half-written zip behind (same as upstream).
		removeFile(job.zipPath)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case cancelled:
		s.batchProg.State = "cancelled"
	case zerr != nil:
		s.batchProg.State = "error"
		s.batchProg.Errors = append(s.batchProg.Errors, "finalize archive: "+zerr.Error())
	default:
		s.batchProg.State = "done"
		s.batchProg.OutputPath = filepath.Base(job.zipPath)
		s.batchOutput = job.zipPath
	}
}

// batchFatal records a fatal batch failure (mirror of upstream finishBatchError).
func (s *Session) batchFatal(msg string) {
	s.mu.Lock()
	s.batchProg.State = "error"
	s.batchProg.Errors = append(s.batchProg.Errors, msg)
	s.mu.Unlock()
}

// batchZipName is the download name of a batch result. Archive mode keeps
// upstream's "compressed_pptx_<timestamp>.zip"; copy mode names the zip after
// the chosen folder so the user recognises it.
func batchZipName(folder, outputMode string, now time.Time) string {
	if outputMode == "archive" || folder == "" {
		return "compressed_pptx_" + now.Format("20060102_150405") + ".zip"
	}
	return folder + "_compressed.zip"
}
