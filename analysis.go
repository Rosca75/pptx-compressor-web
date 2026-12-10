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

// analyzePackage opens the .pptx at path without modifying it, inventories its
// media, fonts and composition, and returns the AnalysisResult the frontend
// renders. It also returns the opened package so the caller can cache it for
// thumbnail previews; the package is nil when analysis failed (the error text
// is then in AnalysisResult.Error, exactly as upstream reports it).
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

// previewFromPackage returns a base64 JPEG thumbnail (no data: prefix) of the
// raster media part partName inside p, or "" when there is nothing to show.
// It reproduces upstream App.GetImagePreview minus the Wails-bound cache.
func previewFromPackage(p *PptxFile, partName string) string {
	if p == nil {
		return ""
	}
	e := p.entry(partName)
	if e == nil || !isRasterFormat(detectFormat(e.data)) {
		return "" // only raster parts have previews
	}
	if e.crcMismatch {
		// Never decode bytes whose checksum did not match (same caution as the
		// compression path). The frontend already skips these; this is the
		// backstop.
		return ""
	}
	b64, err := thumbnailBase64(e.data, 160)
	if err != nil {
		return ""
	}
	return b64
}
