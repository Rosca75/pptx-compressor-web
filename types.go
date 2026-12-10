// =============================================================================
// types.go — Shared types and global state for the pptx-compressor backend.
// =============================================================================
//
// These types define the API contract between the Go backend and the JS
// frontend. Wails serialises them to/from JavaScript objects using the
// `json:` struct tags below, so the field names on the JS side match the tags
// here (camelCase). Fixing these types on day one keeps the Go ↔ JS bridge
// stable while the business logic is filled in later.
//
// The domain in one sentence: a .pptx is a ZIP archive; its images live under
// ppt/media/; we analyse them, recompress the ones that shrink, and rewrite a
// new .pptx next to the original.
// =============================================================================

package main

import (
	"context"
	"sync"
)

// =============================================================================
// Global background-job state (StartX / GetProgress / Cancel polling model)
// =============================================================================
//
// Long-running compression runs in a background goroutine. The frontend polls
// GetProgress() on a timer to read progress and, when finished, the results.
// All access to the shared progress value goes through jobMutex.

var (
	// jobMutex guards jobProgress and jobCancel below.
	jobMutex sync.Mutex

	// jobProgress holds the current state of the running (or last) compression.
	// GetProgress() returns a copy of this under the mutex.
	jobProgress ProgressResult

	// jobCancel cancels the currently running compression goroutine.
	// nil when no job is running. Shared by the single-file and batch drivers
	// (only one job runs at a time), so CancelCompression cancels either.
	jobCancel context.CancelFunc

	// batchProgress holds the current state of the running (or last) BATCH
	// compression (folder mode). GetBatchProgress() returns a copy of this under
	// jobMutex, exactly like jobProgress does for single-file runs.
	batchProgress BatchProgressResult
)

// =============================================================================
// MediaInfo — one row of the analysis table (a single image part)
// =============================================================================

// MediaInfo describes a single media part found under ppt/media/ inside the
// .pptx. One MediaInfo is produced per embedded image during analysis, and it
// carries both the observed facts (format, size, alpha) and the proposed plan
// (what we intend to do and how many bytes we expect to save).
type MediaInfo struct {
	// PartName is the ZIP path of the media part, e.g. "ppt/media/image3.png".
	PartName string `json:"partName"`

	// Format is the detected image format: "jpeg", "png", "gif", "emf", "wmf",
	// "svg", "webp", "tiff", etc. Vectors (emf/wmf/svg) and animated GIFs are
	// always skipped — see the domain rules in CLAUDE.md.
	Format string `json:"format"`

	// Width and Height are the pixel dimensions of the decoded image.
	// Zero for parts we cannot decode (e.g. vectors).
	Width  int `json:"width"`
	Height int `json:"height"`

	// DisplayMaxEdgeEmu is the longest edge, in EMU (English Metric Units,
	// 914400 per inch), of the LARGEST box this image is displayed in across
	// every slide/layout/master it is placed on. It is the on-slide "how big
	// does this picture actually appear" measurement that powers the optional
	// "resize to on-slide size" feature: a huge photo shown in a tiny frame
	// needs far fewer pixels than it carries. Zero means the display size could
	// not be determined (the image is unplaced, sits only inside a grouped
	// shape, or has no explicit extent) — in that case resizing falls back to
	// the global MaxEdgePx cap. Filled in by AnalyzeMedia from
	// PptxFile.DisplayEdgeEmu.
	DisplayMaxEdgeEmu int64 `json:"displayMaxEdgeEmu"`

	// Bytes is the current size of the part inside the ZIP (uncompressed image
	// bytes, i.e. the stored file length).
	Bytes int64 `json:"bytes"`

	// HasAlpha is true only when the image actually uses transparency. This
	// must be determined by sampling the full alpha channel, not by trusting
	// the format/metadata — an "RGBA" PNG can be fully opaque.
	HasAlpha bool `json:"hasAlpha"`

	// RefCount is how many times this part is referenced across slide, layout
	// and master .rels files. Zero means the part is unused and may be removed
	// (when the "remove unused media" option is enabled).
	RefCount int `json:"refCount"`

	// UsedOnSlide is true only when this image is ACTUALLY placed on at least
	// one real slide — i.e. some ppt/slides/slideN.xml body references the
	// relationship that targets this part. A part can have RefCount > 0 yet be
	// UsedOnSlide == false: PowerPoint often leaves behind a stale relationship
	// (or an image used only on a layout/master), so the picture is present in
	// the file but invisible on every slide. This is the "present but unused"
	// case the reference count alone cannot see.
	UsedOnSlide bool `json:"usedOnSlide"`

	// Usage is a short human-readable label describing where the image is
	// actually placed. When the image sits on real slides the label names the
	// deck pages, e.g. "slide 3" or "slides 2, 5"; otherwise it names the
	// non-slide location ("layout", "master", ...), or "unused" /
	// "unused (stale ref)" when it is placed nowhere. Filled in by the
	// analyzer (see AnalyzeMedia / usageLabel).
	Usage string `json:"usage"`

	// IsVideo is true when the part's bytes (or, as a fallback, its extension)
	// identify it as a video file. Videos are never handled by the image
	// pipeline; they are only touched by the video options (remove / compress).
	IsVideo bool `json:"isVideo"`

	// IsMp4 is true for MP4-family videos — the only kind the ffmpeg-based
	// video compression can re-encode. False for e.g. WMV or AVI.
	IsMp4 bool `json:"isMp4"`

	// CrcMismatch is true when this part's stored ZIP checksum did not match its
	// bytes (see zipEntry.crcMismatch in pptx.go). The bytes are complete — only
	// the archive's checksum is stale — but because we cannot prove the pixel
	// data is undamaged, such a part is always left exactly as-is: the decision
	// logic forces "skip" and the original bytes are copied to the output, where
	// they get a freshly computed (correct) checksum.
	CrcMismatch bool `json:"crcMismatch"`

	// ProposedAction is the plan for this part, e.g. "recompress-jpeg",
	// "png->jpeg", "quantize", "downscale", "skip", "remove". Filled in by the
	// analyzer based on the active CompressionOptions.
	ProposedAction string `json:"proposedAction"`

	// EstimatedBytes is the predicted size after the proposed action. Used to
	// show estimated savings before the user commits to compression.
	EstimatedBytes int64 `json:"estimatedBytes"`

	// VideoEstimates is filled for video parts only (nil, and omitted from the
	// JSON, for images). It maps each video handling the UI can pick to the
	// predicted size afterwards, so the Videos tab can update its "Proposed
	// action" / "Est. size" columns when the user changes the Configuration
	// panel's video settings, without re-analysing. Keys:
	//   "remove"     the per-video Remove choice (placeholder MP4)
	//   "removeAll"  the panel's "Remove videos" checkbox (placeholder MP4)
	//   "light", "balanced", "aggressive", "extreme"
	//                the panel's MP4 compression levels
	// A key is absent when that handling would leave the video unchanged.
	VideoEstimates map[string]int64 `json:"videoEstimates,omitempty"`
}

// =============================================================================
// FontInfo — one embedded font family in the Fonts tab
// =============================================================================

// FontInfo describes a single embedded font family (e.g. "Arial Unicode MS")
// and the space it occupies inside the .pptx. PowerPoint can embed several
// weight/style variants of the same family (regular, bold, italic, bold-italic),
// each as its own ppt/fonts/fontN.fntdata part; FontInfo groups them so the UI
// shows one row per family with the combined size. Embedded fonts are stored
// uncompressed and are essentially incompressible, so the only way to reclaim
// their space is to remove them — the Fonts tab lets the user pick which
// families to strip (recipients then see a substitute font).
type FontInfo struct {
	// Typeface is the font family name as declared in <p:embeddedFont>, e.g.
	// "Arial Unicode MS". This is the identity the user selects to strip and the
	// key the strip step matches on.
	Typeface string `json:"typeface"`

	// Bytes is the combined size of every embedded weight of this family.
	Bytes int64 `json:"bytes"`

	// Weights is how many weight/style variants are embedded (1–4).
	Weights int `json:"weights"`

	// PartNames lists the ppt/fonts/fontN.fntdata parts backing this family.
	PartNames []string `json:"partNames"`

	// RelIDs lists the relationship ids in ppt/_rels/presentation.xml.rels that
	// point at this family's parts (one per weight).
	RelIDs []string `json:"relIds"`
}

// =============================================================================
// AnalysisResult — the full inventory returned by AnalyzePptx
// =============================================================================

// AnalysisResult is the result of inspecting a .pptx without modifying it.
// It backs the analysis table and the "estimated savings" summary.
type AnalysisResult struct {
	// Path is the absolute path of the analysed .pptx.
	Path string `json:"path"`

	// Media is one entry per part under ppt/media/, in a stable order.
	Media []MediaInfo `json:"media"`

	// FileBytes is the size on disk of the whole .pptx (all parts + zip overhead).
	FileBytes int64 `json:"fileBytes"`

	// TotalBytes is the summed current size of all media parts.
	TotalBytes int64 `json:"totalBytes"`

	// EstimatedBytes is the summed predicted size of all media parts after
	// compression (the estimate; the real numbers come from the run).
	EstimatedBytes int64 `json:"estimatedBytes"`

	// UnusedCount is how many media parts have a reference count of zero.
	UnusedCount int `json:"unusedCount"`

	// VideoCount is how many media parts are videos. The frontend only shows
	// the video options (remove / compress) when this is non-zero.
	VideoCount int `json:"videoCount"`

	// FfmpegAvailable is true when an ffmpeg executable was found (next to the
	// app or on PATH). Video COMPRESSION requires it; video REMOVAL does not.
	FfmpegAvailable bool `json:"ffmpegAvailable"`

	// HasEmbeddedFonts is true when the deck embeds fonts (ppt/fonts/*.fntdata),
	// which the "strip fonts" option can remove.
	HasEmbeddedFonts bool `json:"hasEmbeddedFonts"`

	// Fonts is one entry per embedded font family, largest first. It backs the
	// Fonts tab, where the user ticks which families to strip. Empty when the
	// deck embeds no fonts.
	Fonts []FontInfo `json:"fonts"`

	// The four *Bytes fields below are the whole-file composition breakdown that
	// powers the "where are the bytes" summary and the per-tab size badges. They
	// partition FileBytes so the user can instantly see what dominates the file
	// (in the reported case, ~87% fonts). ImageBytes + VideoBytes together equal
	// TotalBytes (all ppt/media/ parts); OtherBytes is everything not counted by
	// the other three (XML, thumbnails, embedded objects) plus zip overhead.
	ImageBytes int64 `json:"imageBytes"`
	VideoBytes int64 `json:"videoBytes"`
	FontBytes  int64 `json:"fontBytes"`
	OtherBytes int64 `json:"otherBytes"`

	// Error is a human-readable message if analysis failed; empty on success.
	Error string `json:"error"`

	// Warnings holds non-fatal notices about the package — currently one line per
	// part whose stored ZIP checksum was stale (see PptxFile.crcWarnings). Unlike
	// Error, which means nothing could be analysed, Warnings accompanies a
	// perfectly usable result: the frontend still renders the full table and
	// shows these above it. Empty for a healthy deck.
	Warnings []string `json:"warnings"`
}

// =============================================================================
// CompressionOptions — user-chosen settings for a compression run
// =============================================================================

// CompressionOptions captures every knob the user can set in the options
// panel. It is embedded in CompressionRequest and read once at job start.
type CompressionOptions struct {
	// Preset is a coarse quality profile: "light", "balanced" or "aggressive".
	// It seeds sensible defaults for the finer-grained fields below.
	Preset string `json:"preset"`

	// JpegQuality is the target JPEG quality (1–100) for jpegli encoding.
	JpegQuality int `json:"jpegQuality"`

	// MaxEdgePx caps the longest edge in pixels; larger images are downscaled
	// with CatmullRom. Zero means "do not downscale".
	MaxEdgePx int `json:"maxEdgePx"`

	// ResizeToDisplaySize enables the "smart resize by usage" feature: each
	// image is downscaled to the pixels it actually needs at the size it is
	// displayed on the slide (see MediaInfo.DisplayMaxEdgeEmu), converted to
	// pixels at DisplayTargetDpi. It combines with MaxEdgePx by taking the
	// SMALLER cap, never enlarges anything, and falls back to MaxEdgePx when an
	// image's on-slide size is unknown. Opt-in — off by default.
	ResizeToDisplaySize bool `json:"resizeToDisplaySize"`

	// DisplayTargetDpi is the target rendering resolution (dots per inch) used
	// to turn an image's physical on-slide size into a needed pixel count when
	// ResizeToDisplaySize is on. Higher = crisper but larger: 300 (large/heavy
	// zoom), 220 (print), 150 (balanced — the default), 96 (screen only). Zero
	// resolves to 150 in resolveOptions.
	DisplayTargetDpi int `json:"displayTargetDpi"`

	// MinSizeKB skips any image smaller than this threshold (in KB), since tiny
	// images rarely benefit from recompression.
	MinSizeKB int `json:"minSizeKB"`

	// ConvertOpaquePng converts fully-opaque PNGs to JPEG (usually much smaller).
	ConvertOpaquePng bool `json:"convertOpaquePng"`

	// QuantizeTransparentPng applies median-cut palette quantization to PNGs
	// that actually use transparency, keeping the alpha channel intact.
	QuantizeTransparentPng bool `json:"quantizeTransparentPng"`

	// UseWebp emits WebP output. Opt-in only: PowerPoint reads WebP solely on
	// Microsoft 365 version 2402 and later, so this stays off by default.
	UseWebp bool `json:"useWebp"`

	// RemoveUnusedMedia drops media parts with a reference count of zero.
	RemoveUnusedMedia bool `json:"removeUnusedMedia"`

	// StripEmbeddedFonts removes ALL embedded font parts. It is the coarse
	// "strip everything" switch (kept for backward compatibility and used by the
	// Fonts tab's "select all"). For selective removal the frontend instead sends
	// RemoveFontTypefaces; the strip step runs when either is set.
	StripEmbeddedFonts bool `json:"stripEmbeddedFonts"`

	// RemoveFontTypefaces lists the specific embedded font families (by typeface
	// name, e.g. "Arial Unicode MS") to strip. This is what the per-font Fonts
	// tab populates so the user can drop a huge fallback font while keeping small
	// brand fonts. Empty means "strip none" unless StripEmbeddedFonts is set.
	RemoveFontTypefaces []string `json:"removeFontTypefaces"`

	// RemoveVideos replaces every embedded video's bytes with a tiny (~2 KB)
	// placeholder MP4. The part, its relationships and its content type stay
	// in place so the package cannot break — only the bytes shrink (the slide
	// keeps showing the video's poster frame). Off by default.
	RemoveVideos bool `json:"removeVideos"`

	// VideoCompression selects the ffmpeg re-encode level for MP4 videos:
	// "" or "none" (off), "light", "balanced", "aggressive" or "extreme".
	// Requires an ffmpeg executable at runtime; ignored when RemoveVideos is
	// set (removal always wins).
	VideoCompression string `json:"videoCompression"`

	// ReplaceOriginal overwrites the source .pptx with the compressed result
	// instead of writing a separate <name>_compressed.pptx alongside it. The
	// replacement happens only AFTER the new file is fully written and passes
	// the relationship safety check, so a failed or invalid run never damages
	// the original. Off by default — the safe behaviour is a new copy.
	ReplaceOriginal bool `json:"replaceOriginal"`

	// PerImageOverrides maps a part name (e.g. "ppt/media/image3.png") to an
	// explicit action that overrides the global plan for that single image,
	// e.g. "skip" or "remove". Video parts use the same map (per-video choices
	// from the Videos tab): "skip" keeps the video as-is even when RemoveVideos
	// is on, and "remove" swaps it for the placeholder MP4 (actRemoveVideo).
	PerImageOverrides map[string]string `json:"perImageOverrides"`
}

// =============================================================================
// CompressionRequest — the payload for StartCompression
// =============================================================================

// CompressionRequest is what the frontend sends to StartCompression: which
// file to compress and with which options.
type CompressionRequest struct {
	// Path is the absolute path of the source .pptx (never modified).
	Path string `json:"path"`

	// Options is the full set of user-chosen settings for this run.
	Options CompressionOptions `json:"options"`
}

// =============================================================================
// ImageResult — one row of the final compression report
// =============================================================================

// ImageResult records what actually happened to a single media part during a
// compression run. The frontend renders one report row per ImageResult.
type ImageResult struct {
	// PartName is the media part processed (original name).
	PartName string `json:"partName"`

	// Action is the act* label of what was done (e.g. "png->jpeg", "kept").
	Action string `json:"action"`

	// BeforeBytes / AfterBytes are the part's size before and after. When the
	// part was kept unchanged the two are equal.
	BeforeBytes int64 `json:"beforeBytes"`
	AfterBytes  int64 `json:"afterBytes"`
}

// =============================================================================
// ProgressResult — the value returned by GetProgress
// =============================================================================

// ProgressResult is the polled status of a compression job. The frontend reads
// it every ~500ms to drive the progress bar and, on completion, the report.
type ProgressResult struct {
	// State is the lifecycle phase: "idle", "running", "done", "cancelled" or
	// "error".
	State string `json:"state"`

	// ProcessedCount and TotalCount drive the progress bar (images done / total).
	ProcessedCount int `json:"processedCount"`
	TotalCount     int `json:"totalCount"`

	// CurrentFile is the part name currently being processed (for display).
	CurrentFile string `json:"currentFile"`

	// BytesBefore and BytesAfter are the running totals for the before/after
	// report. BytesAfter is meaningful once State is "done".
	BytesBefore int64 `json:"bytesBefore"`
	BytesAfter  int64 `json:"bytesAfter"`

	// OutputPath is the path of the written <name>_compressed.pptx, set when
	// State becomes "done".
	OutputPath string `json:"outputPath"`

	// FileBytesBefore / FileBytesAfter are the whole-file sizes on disk (source
	// vs. output), set when State becomes "done". These drive the report card's
	// headline "X MB → Y MB" figure, which includes non-media parts and zip
	// overhead, unlike the per-media BytesBefore/BytesAfter running totals.
	FileBytesBefore int64 `json:"fileBytesBefore"`
	FileBytesAfter  int64 `json:"fileBytesAfter"`

	// Results is one row per processed media part, accumulated as the run
	// proceeds and complete when State is "done". Doubles as the per-file log.
	Results []ImageResult `json:"results"`

	// Errors collects per-image or fatal error messages encountered during the
	// run. A non-empty list does not necessarily mean the whole job failed.
	Errors []string `json:"errors"`
}

// =============================================================================
// Batch (folder) compression types
// =============================================================================
//
// The batch feature applies one set of CompressionOptions to every .pptx in a
// chosen folder. The frontend first calls ScanFolder to preview how many decks
// were found and their combined size, then StartBatchCompression to run them.
// GetBatchProgress is polled just like GetProgress, but reports at file-level
// granularity across the whole batch.

// FolderFileInfo is one .pptx discovered by a folder scan.
type FolderFileInfo struct {
	// Path is the absolute path of the .pptx.
	Path string `json:"path"`

	// Bytes is its size on disk.
	Bytes int64 `json:"bytes"`
}

// FolderScanResult is the read-only preview returned by ScanFolder. It powers
// the "N PowerPoint files · X MB" summary and the over-limit warning shown
// before the user commits to a batch run.
type FolderScanResult struct {
	// Folder is the scanned directory (absolute).
	Folder string `json:"folder"`

	// Recursive echoes whether subfolders were included in this scan.
	Recursive bool `json:"recursive"`

	// Files is one entry per discovered .pptx, in a stable (sorted) order.
	// Files already ending in "_compressed.pptx" are skipped so re-scanning a
	// folder after a copy-mode run does not recompress prior outputs.
	Files []FolderFileInfo `json:"files"`

	// Count is len(Files); TotalBytes is the summed size of every discovered
	// deck. Both are surfaced in the pre-run summary.
	Count      int   `json:"count"`
	TotalBytes int64 `json:"totalBytes"`

	// OverLimit is true when Count exceeds Limit. There is no hard cap — this is
	// purely a soft warning the frontend shows so the user can confirm or cancel
	// before compressing a very large folder.
	OverLimit bool `json:"overLimit"`

	// Limit is the soft warning threshold (currently 200) so the UI can phrase
	// the warning without hard-coding the number.
	Limit int `json:"limit"`

	// Error is a human-readable message if the scan failed; empty on success.
	Error string `json:"error"`
}

// BatchCompressionRequest is what the frontend sends to StartBatchCompression.
type BatchCompressionRequest struct {
	// Folder is the directory to scan for .pptx files (absolute).
	Folder string `json:"folder"`

	// Recursive includes subfolders when true.
	Recursive bool `json:"recursive"`

	// OutputMode selects how each compressed deck is written:
	//   "replace" — overwrite each original in place (after verification);
	//   "copy"    — write "<name>_compressed.pptx" next to each original;
	//   "archive" — collect every compressed deck into a single .zip placed in
	//               the scanned folder; the originals are left untouched.
	OutputMode string `json:"outputMode"`

	// Options is the full set of user-chosen compression settings, applied
	// identically to every file in the batch. Its ReplaceOriginal field is
	// ignored — OutputMode drives the output behaviour instead.
	Options CompressionOptions `json:"options"`
}

// BatchFileResult records the outcome of one deck within a batch run. The
// frontend renders one row per file in the batch report.
type BatchFileResult struct {
	// Path is the source .pptx this row describes.
	Path string `json:"path"`

	// State is "done" (compressed, output written), "skipped" (nothing to gain
	// or cancelled before it ran) or "error" (this file failed; the batch
	// continued with the next one).
	State string `json:"state"`

	// BeforeBytes / AfterBytes are the whole-file sizes on disk before and after.
	BeforeBytes int64 `json:"beforeBytes"`
	AfterBytes  int64 `json:"afterBytes"`

	// OutputPath is where this file's compressed result was written (the copy,
	// the replaced original, or the staged file added to the archive). Empty for
	// skipped/errored files.
	OutputPath string `json:"outputPath"`

	// Error is this file's failure message, if any.
	Error string `json:"error"`
}

// BatchProgressResult is the polled status of a batch job. The frontend reads it
// every ~500ms to drive an overall progress bar (files done / total) and, on
// completion, the batch report.
type BatchProgressResult struct {
	// State is the lifecycle phase: "idle", "running", "done", "cancelled" or
	// "error".
	State string `json:"state"`

	// ProcessedCount and TotalCount drive the progress bar (files done / total).
	ProcessedCount int `json:"processedCount"`
	TotalCount     int `json:"totalCount"`

	// CurrentFile is the deck currently being processed (for display).
	CurrentFile string `json:"currentFile"`

	// BytesBefore and BytesAfter are the running whole-file totals across every
	// processed deck, so the UI can show aggregate savings.
	BytesBefore int64 `json:"bytesBefore"`
	BytesAfter  int64 `json:"bytesAfter"`

	// OutputMode echoes the request's mode so the report can phrase itself.
	OutputMode string `json:"outputMode"`

	// OutputPath is set when State becomes "done": for "archive" mode it is the
	// produced .zip; for "copy"/"replace" it is the scanned folder (so the UI
	// can offer an "open folder" button).
	OutputPath string `json:"outputPath"`

	// Results is one row per processed deck, accumulated as the batch proceeds
	// and complete when State is "done".
	Results []BatchFileResult `json:"results"`

	// Errors collects fatal batch-level messages (per-file errors live on the
	// individual BatchFileResult rows).
	Errors []string `json:"errors"`
}
