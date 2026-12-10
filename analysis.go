// =============================================================================
// analysis.go — Read-only analysis of one .pptx (web edition).
// =============================================================================
//
// This file reproduces the body of upstream App.AnalyzePptx (app.go in the
// desktop repo pptx-compressor) as a plain function, so both the web session
// layer and the small App compatibility shim (compat.go) can share it.
//
// Upstream app.go is the reference for this logic; it is NOT copied verbatim
// because app.go imports Wails. When upstream changes AnalyzePptx, port the
// change here by hand (see UPSTREAM.md, "Hand-ported logic").
// =============================================================================

package main

import (
	"archive/zip"
	"context"
	"io"
	"strings"
)

// analyzePackage opens the .pptx at path without modifying it, inventories its
// media, fonts and composition, and returns the AnalysisResult the frontend
// renders. It also returns the opened package, which is nil when analysis
// failed (the error text is then in AnalysisResult.Error, exactly as upstream
// reports it). The web handler only uses it as a success flag and drops it.
func analyzePackage(path string) (AnalysisResult, *PptxFile) {
	// Open the archive (a .pptx is a ZIP) fully into memory and validate it.
	p, err := OpenPptx(path)
	if err != nil {
		return AnalysisResult{Path: path, Media: []MediaInfo{}, Error: err.Error()}, nil
	}
	// Build the relationship graph so reference counts and placements work.
	if err := p.BuildRelsIndex(); err != nil {
		return AnalysisResult{Path: path, Media: []MediaInfo{}, Error: err.Error()}, nil
	}

	// Estimate with the default (Balanced) options, as the desktop app does.
	opts := defaultAnalysisOptions()
	media := AnalyzeMedia(p, opts)

	// Aggregate media totals for the summary row, and note which parts are
	// videos so the composition can separate them from images.
	var totalMedia, totalEst int64
	var unused, videos int
	videoParts := map[string]bool{}
	for _, m := range media {
		totalMedia += m.Bytes
		totalEst += m.EstimatedBytes
		// "Unused" means the image is placed nowhere (orphan or stale ref).
		if isUnusedUsage(m.Usage) {
			unused++
		}
		if m.IsVideo {
			videos++
			videoParts[m.PartName] = true
		}
	}

	// Embedded-font inventory (one row per family) and the on-disk composition
	// split (image + video + font + other reconciles to the file size).
	fonts := embeddedFonts(p)
	imageBytes, videoBytes, fontBytes, otherBytes := fileComposition(p, videoParts)

	return AnalysisResult{
		Path:             path,
		Media:            media,
		FileBytes:        fileSize(path),
		TotalBytes:       totalMedia,
		EstimatedBytes:   totalEst,
		UnusedCount:      unused,
		VideoCount:       videos,
		FfmpegAvailable:  ffmpegAvailable(),
		HasEmbeddedFonts: len(fonts) > 0,
		Fonts:            fonts,
		ImageBytes:       imageBytes,
		VideoBytes:       videoBytes,
		FontBytes:        fontBytes,
		OtherBytes:       otherBytes,
		// Non-fatal notices (parts with a stale ZIP checksum); the result is
		// still complete and the frontend shows these above the table.
		Warnings: p.crcWarnings(),
	}, p
}

// previewSlots bounds how many thumbnails are decoded at once across all
// sessions. Decoding a large photo needs width*height*4 bytes of RAM, and the
// browser asks for several thumbnails in parallel, so without a bound a few
// users scrolling big decks could exhaust memory.
var previewSlots = make(chan struct{}, 4)

// previewFromFile returns a base64 JPEG thumbnail (no data: prefix) of the
// raster media part partName inside the .pptx at path, or "" when there is
// nothing to show. It reproduces upstream App.GetImagePreview, except that it
// reads the one requested part from disk instead of keeping the whole deck in
// memory (on a shared server that cache would grow with every user).
//
// Only parts under ppt/media/ are served: those are the only parts the upload
// guard checked for oversized images (MAX_IMAGE_MPX), and the only ones the
// Images tab shows.
func previewFromFile(ctx context.Context, path, partName string) string {
	if !strings.HasPrefix(partName, mediaPrefix) {
		return ""
	}
	// Wait for a decode slot (or give up if the browser went away).
	select {
	case previewSlots <- struct{}{}:
		defer func() { <-previewSlots }()
	case <-ctx.Done():
		return ""
	}

	zr, err := zip.OpenReader(path)
	if err != nil {
		return ""
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != partName {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return ""
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			// Includes zip.ErrChecksum: never decode bytes whose checksum
			// did not match (same caution as upstream and the compression
			// path; the frontend already skips these parts).
			return ""
		}
		if !isRasterFormat(detectFormat(data)) {
			return "" // only raster parts have previews
		}
		b64, err := thumbnailBase64(data, 160)
		if err != nil {
			return ""
		}
		return b64
	}
	return ""
}
