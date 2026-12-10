// =============================================================================
// analyzer.go — Media inventory and savings estimation (read-only analysis).
// =============================================================================
//
// The analyzer inspects a .pptx WITHOUT modifying it and produces the
// AnalysisResult that backs the UI table (see types.go). For every part under
// ppt/media/ it records the observed facts (format, dimensions, real alpha,
// reference count) and a proposed plan with an ESTIMATED post-compression size.
//
// The estimate is intentionally a fast heuristic — it does not actually encode
// each image (that would make analysis as slow as compression). The UI labels
// these numbers as estimates; the true sizes come from the compression run.
//
// Preset resolution (Light / Balanced / Aggressive) also lives here so both the
// analyzer's default estimate and the compression pipeline share one source of
// truth for the quality/max-edge/format defaults.
// =============================================================================

package main

import (
	"encoding/xml"
	"os"
	"sort"
	"strconv"
	"strings"
)

// fileSize returns the size on disk of path, or 0 if it cannot be stat'd.
func fileSize(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// hasEmbeddedFonts reports whether the package embeds fonts. PowerPoint stores
// embedded fonts as ppt/fonts/*.fntdata parts.
func hasEmbeddedFonts(p *PptxFile) bool {
	for _, e := range p.Entries {
		if strings.HasPrefix(e.name, "ppt/fonts/") && strings.HasSuffix(e.name, ".fntdata") {
			return true
		}
	}
	return false
}

// -----------------------------------------------------------------------------
// Embedded-font inventory
// -----------------------------------------------------------------------------
//
// The structs below mirror just the <p:embeddedFontLst> portion of
// ppt/presentation.xml. encoding/xml matches on the LOCAL element/attribute
// name, so the "p:" and "r:" namespace prefixes in the real file are irrelevant
// — a field tagged `xml:"typeface,attr"` still matches `typeface="..."`, and
// `xml:"id,attr"` matches `r:id="..."`.

// embeddedFontList captures the ordered list of embedded font families.
type embeddedFontList struct {
	Fonts []embeddedFontEntry `xml:"embeddedFontLst>embeddedFont"`
}

// embeddedFontEntry is one <p:embeddedFont> — a family plus up to four weight
// variants, each pointing at a font part via its relationship id.
type embeddedFontEntry struct {
	Face       fontFace `xml:"font"`
	Regular    *fontRel `xml:"regular"`
	Bold       *fontRel `xml:"bold"`
	Italic     *fontRel `xml:"italic"`
	BoldItalic *fontRel `xml:"boldItalic"`
}

// fontFace carries the family name from <p:font typeface="..."/>.
type fontFace struct {
	Typeface string `xml:"typeface,attr"`
}

// fontRel is one weight element (<p:regular>, <p:bold>, ...) whose r:id points
// at a ppt/fonts/*.fntdata part listed in presentation.xml.rels.
type fontRel struct {
	ID string `xml:"id,attr"`
}

// embeddedFonts inventories the fonts embedded in the deck as one FontInfo per
// font family, largest first. It reads the <p:embeddedFontLst> from
// ppt/presentation.xml, resolves each weight's relationship id through
// ppt/_rels/presentation.xml.rels to a ppt/fonts/*.fntdata part, and sums the
// stored part sizes. Returns nil when the deck embeds no fonts. Read-only.
func embeddedFonts(p *PptxFile) []FontInfo {
	pres := p.entry("ppt/presentation.xml")
	rels := p.entry("ppt/_rels/presentation.xml.rels")
	if pres == nil || rels == nil {
		return nil
	}

	// Parse the embedded-font list from presentation.xml.
	var fl embeddedFontList
	if err := xml.Unmarshal(pres.data, &fl); err != nil || len(fl.Fonts) == 0 {
		return nil
	}

	// Build a relationship-id → font-part map from presentation.xml.rels,
	// keeping only relationships of the font type.
	var rf relsFile
	if err := xml.Unmarshal(rels.data, &rf); err != nil {
		return nil
	}
	base := relsBaseDir(rels.name) // "ppt"
	relTarget := make(map[string]string, len(rf.Relationships))
	for _, rel := range rf.Relationships {
		if rel.Type == fontRelType {
			relTarget[rel.Id] = resolveTarget(base, rel.Target)
		}
	}

	out := make([]FontInfo, 0, len(fl.Fonts))
	for _, ef := range fl.Fonts {
		fi := FontInfo{Typeface: ef.Face.Typeface}
		// Collect whichever of the four weights are present on this family.
		for _, w := range []*fontRel{ef.Regular, ef.Bold, ef.Italic, ef.BoldItalic} {
			if w == nil || w.ID == "" {
				continue
			}
			part, ok := relTarget[w.ID]
			if !ok {
				continue // relationship missing or not a font — skip defensively
			}
			fi.RelIDs = append(fi.RelIDs, w.ID)
			fi.PartNames = append(fi.PartNames, part)
			fi.Weights++
			if e := p.entry(part); e != nil {
				fi.Bytes += e.storedSize()
			}
		}
		// Only surface families that actually resolved to embedded parts.
		if fi.Weights > 0 {
			out = append(out, fi)
		}
	}

	// Largest family first so the biggest space hog is obvious in the UI.
	sort.Slice(out, func(i, j int) bool { return out[i].Bytes > out[j].Bytes })
	return out
}

// fileComposition splits the whole file into on-disk byte buckets — images,
// videos, fonts and everything else — so the UI can show "where are the bytes".
// Every category is measured by its stored (compressed) size, the same currency
// as the .pptx size on disk, so the four buckets reconcile to the file size
// (bar a few bytes of central-directory overhead). videoParts names the media
// parts already classified as videos by AnalyzeMedia.
func fileComposition(p *PptxFile, videoParts map[string]bool) (image, video, font, other int64) {
	for _, e := range p.Entries {
		sz := e.storedSize()
		switch {
		case strings.HasPrefix(e.name, "ppt/fonts/") && strings.HasSuffix(e.name, ".fntdata"):
			font += sz
		case strings.HasPrefix(e.name, mediaPrefix):
			if videoParts[e.name] {
				video += sz
			} else {
				image += sz
			}
		default:
			other += sz
		}
	}
	return
}

// fontPartsBytes sums the on-disk size of every ppt/fonts/*.fntdata part.
func fontPartsBytes(p *PptxFile) int64 {
	var total int64
	for _, e := range p.Entries {
		if strings.HasPrefix(e.name, "ppt/fonts/") && strings.HasSuffix(e.name, ".fntdata") {
			total += e.storedSize()
		}
	}
	return total
}

// =============================================================================
// Presets — coarse quality profiles that seed the fine-grained options
// =============================================================================

// resolveOptions fills in a complete CompressionOptions from the chosen preset,
// then lets any explicitly-set fine-grained field override the preset default.
// A zero JpegQuality / MaxEdgePx / MinSizeKB means "use the preset value"; a
// non-zero value means the user moved a slider and it wins.
//
// Preset table (from BUILD.md):
//
//	Light      quality 90 / maxEdge 2560 / no PNG→JPEG
//	Balanced   quality 82 / maxEdge 1920 / convert opaque PNG
//	Aggressive quality 72 / maxEdge 1440 / convert opaque PNG + quantize transparent
func resolveOptions(opts CompressionOptions) CompressionOptions {
	// Base defaults per preset.
	var q, edge int
	convertPng := false
	quantize := false

	switch strings.ToLower(opts.Preset) {
	case "light":
		q, edge = 90, 2560
	case "aggressive":
		q, edge = 72, 1440
		convertPng = true
		quantize = true
	case "balanced", "":
		fallthrough
	default:
		q, edge = 82, 1920
		convertPng = true
	}

	// Sliders override preset defaults only when the user actually set them.
	if opts.JpegQuality == 0 {
		opts.JpegQuality = q
	}
	if opts.MaxEdgePx == 0 {
		opts.MaxEdgePx = edge
	}
	// A preset also seeds the format toggles, but only when the request did not
	// set them. Because Go zero-values booleans to false we cannot tell "unset"
	// from "explicitly false"; the frontend always sends explicit booleans, so
	// here we treat the preset as the default ONLY when the preset implies a
	// stronger setting than what arrived. To keep behaviour predictable we OR in
	// the preset's implied toggles.
	opts.ConvertOpaquePng = opts.ConvertOpaquePng || convertPng
	opts.QuantizeTransparentPng = opts.QuantizeTransparentPng || quantize

	// A sane floor for the skip threshold if none provided.
	if opts.MinSizeKB == 0 {
		opts.MinSizeKB = 10
	}

	// Default the resize-to-display-size DPI to a balanced 150 when unset. Note
	// ResizeToDisplaySize itself is NOT seeded by any preset — it is strictly
	// opt-in, off unless the user ticks it.
	if opts.DisplayTargetDpi == 0 {
		opts.DisplayTargetDpi = 150
	}
	return opts
}

// defaultAnalysisOptions is the option set the analyzer uses to estimate savings
// when no explicit options are supplied (AnalyzePptx takes only a path). It
// mirrors the Balanced preset, the app's default.
func defaultAnalysisOptions() CompressionOptions {
	return resolveOptions(CompressionOptions{Preset: "balanced"})
}

// =============================================================================
// AnalyzeMedia — inventory every media part
// =============================================================================

// AnalyzeMedia inspects each ppt/media/* part of an opened package and returns
// one MediaInfo per part, in archive order. It reads bytes only — the package
// is never modified. opts drives the proposed-action estimate.
//
// Per part it determines:
//   - Format from magic bytes (not the extension).
//   - Pixel dimensions via DecodeConfig for raster formats.
//   - Real alpha by sampling the decoded alpha channel (raster with alpha only).
//   - Reference count from the rels index (0 = orphan).
//   - A proposed action + estimated size from a dry-run of the decision logic.
func AnalyzeMedia(p *PptxFile, opts CompressionOptions) []MediaInfo {
	opts = resolveOptions(opts)

	var out []MediaInfo
	for _, name := range p.MediaParts() {
		e := p.entry(name)
		if e == nil {
			continue
		}

		info := MediaInfo{
			PartName: name,
			Bytes:    int64(len(e.data)),
			RefCount: p.RefCount(name),
			// Carry the stale-checksum flag through to the UI and the decision
			// logic, which forces such a part to "skip".
			CrcMismatch: e.crcMismatch,
		}

		// Determine where the image is ACTUALLY placed (not merely referenced by
		// a stale relationship). This drives the "used on a slide?" column.
		place := p.MediaPlacement(name)
		info.UsedOnSlide = place.UsedOnSlide
		info.Usage = usageLabel(info.RefCount, place)

		format := detectFormat(e.data)
		info.Format = format

		// Classify videos (bytes first, extension as fallback) so the video
		// options (remove / ffmpeg compression) know their targets, and mark
		// MP4s — the only kind the ffmpeg re-encode accepts.
		info.IsVideo = isVideoPart(name, e.data)
		info.IsMp4 = info.IsVideo && isMP4Data(e.data)

		// Dimensions and alpha only make sense for rasters we can decode.
		if isRasterFormat(format) {
			if cfg, err := decodeConfig(e.data); err == nil {
				info.Width = cfg.Width
				info.Height = cfg.Height
			}
			// How large is this image actually shown on the slide? Drives the
			// optional resize-to-display-size cap (0 when unknown).
			info.DisplayMaxEdgeEmu = p.DisplayEdgeEmu(name)
			// Alpha requires a full decode; only PNG/WebP/GIF/BMP/TIFF can carry
			// it, and even then we sample actual pixels (see codec.go).
			if format == fmtPNG || format == fmtWebP || format == fmtBMP || format == fmtTIFF {
				if img, _, err := decodeImage(e.data); err == nil {
					info.HasAlpha = imageHasAlpha(img)
				}
			}
		}

		// Proposed action + estimate.
		info.ProposedAction, info.EstimatedBytes = estimateAction(info, opts)

		// Videos also get one estimate per possible video handling, so the
		// Videos tab can follow the panel's video settings (which the user may
		// change after analysis) without asking the backend again.
		if info.IsVideo {
			info.VideoEstimates = videoEstimates(info, opts)
		}
		out = append(out, info)
	}
	return out
}

// usageLabel turns a reference count plus a placement result into the short
// label shown in the analysis table's "Usage" column.
//
//   - Placed on real slides    -> the deck page number(s), e.g. "slide 3" or
//     "slides 2, 5" (plus any non-slide locations, e.g. "slide 3, master").
//   - Placed only off-slide    -> the sorted location list, e.g. "layout".
//   - Referenced but placed
//     nowhere (stale rels)     -> "unused (stale ref)" — present but invisible.
//   - Not referenced at all    -> "unused" — a true orphan.
func usageLabel(refCount int, place PlacementInfo) string {
	var parts []string

	// Slides come first, spelled out as deck page numbers.
	if n := len(place.SlideNumbers); n > 0 {
		nums := make([]string, n)
		for i, page := range place.SlideNumbers {
			nums[i] = strconv.Itoa(page)
		}
		word := "slide "
		if n > 1 {
			word = "slides "
		}
		parts = append(parts, word+strings.Join(nums, ", "))
	} else if place.UsedOnSlide {
		// Placed on a slide whose page number could not be determined.
		parts = append(parts, "slide")
	}

	// Then any non-slide locations (layout, master, notes, ...).
	parts = append(parts, place.Locations...)

	if len(parts) > 0 {
		return strings.Join(parts, ", ")
	}
	if refCount == 0 {
		return "unused"
	}
	return "unused (stale ref)"
}

// isUnusedUsage reports whether a usage label produced by usageLabel means the
// image is placed nowhere (a true orphan or a stale reference). Used for the
// summary "unused" count and the UI's warning styling.
func isUnusedUsage(usage string) bool {
	return strings.HasPrefix(usage, "unused")
}

// =============================================================================
// estimateAction — fast dry-run of the decision matrix for the UI
// =============================================================================

// estimateAction predicts what the pipeline will do to a part and roughly how
// many bytes will remain, WITHOUT encoding anything. It mirrors the decision
// matrix in codec.go (DecideAction) closely enough to give the user a useful
// preview; the authoritative numbers come from the real run.
//
// Heuristics used:
//   - JPEG output ≈ 0.8 bytes/pixel at quality 85 / 4:2:0, scaled linearly by
//     the chosen quality relative to 85 (BUILD.md).
//   - PNG re-encode ≈ 90% of original; quantized transparent PNG ≈ 45%.
//   - Downscaling reduces the pixel count by the square of the edge ratio.
//   - The never-larger guarantee is reflected: an estimate is capped at the
//     original size, and if it would not shrink we report "kept".
func estimateAction(m MediaInfo, opts CompressionOptions) (string, int64) {
	// Per-image override wins outright. The same map carries the per-video
	// choices from the Videos tab; this mirrors DecideAction in codec.go.
	if ov, ok := opts.PerImageOverrides[m.PartName]; ok {
		switch strings.ToLower(ov) {
		case "skip":
			return actSkip, m.Bytes
		case "remove":
			if m.IsVideo {
				// A removed video becomes the ~2 KB placeholder MP4 (not zero
				// bytes). transformPart keeps the original when the placeholder
				// would not be smaller, so the estimate says "skip" then too.
				ph := int64(len(placeholderMP4()))
				if ph >= m.Bytes {
					return actSkip, m.Bytes
				}
				return actRemoveVideo, ph
			}
			return actRemove, 0
		}
	}

	// A part whose stored ZIP checksum is stale is always copied through
	// unchanged (see DecideAction), so the estimate must say "skip" as well.
	if m.CrcMismatch {
		return actSkip, m.Bytes
	}

	// Below the minimum size we never touch the image.
	if m.Bytes < int64(opts.MinSizeKB)*1024 {
		return actSkip, m.Bytes
	}

	// Videos have their own two options and never enter the image paths.
	if m.IsVideo {
		if opts.RemoveVideos {
			// Replaced by the ~2 KB placeholder MP4.
			return actRemoveVideo, int64(len(placeholderMP4()))
		}
		if lv, ok := videoLevelFor(opts.VideoCompression); ok && m.IsMp4 {
			// Rough ratio per level; real numbers come from the actual encode.
			est := int64(float64(m.Bytes) * lv.estFactor)
			if est > 0 && est < m.Bytes {
				return actCompressVideo, est
			}
		}
		return actSkip, m.Bytes
	}

	// Vectors, media and animated GIFs are always skipped.
	switch m.Format {
	case fmtEMF, fmtWMF, fmtSVG, fmtMedia, fmtUnknown:
		return actSkip, m.Bytes
	}

	// Effective pixel count after any downscale.
	pixels := int64(m.Width) * int64(m.Height)
	if pixels <= 0 {
		// Could not read dimensions — assume no gain rather than over-promise.
		return actSkip, m.Bytes
	}
	pixels = downscaledPixels(m.Width, m.Height, effectiveMaxEdge(m, opts))

	// Decide the target encoding path.
	action := actSkip
	var est int64

	switch m.Format {
	case fmtJPEG:
		action = actRecompressJPEG
		est = estJPEGBytes(pixels, opts.JpegQuality)

	case fmtGIF:
		// Single-frame GIF is treated as a PNG-style path; multi-frame handled
		// upstream (isAnimatedGIF) — here we just estimate a modest gain.
		action = actRecompressPng
		est = int64(float64(m.Bytes) * 0.9)

	case fmtPNG, fmtBMP, fmtTIFF, fmtWebP:
		if !m.HasAlpha && opts.ConvertOpaquePng {
			action = actPngToJpeg
			est = estJPEGBytes(pixels, opts.JpegQuality)
		} else if m.HasAlpha && opts.QuantizeTransparentPng {
			action = actQuantizePng
			est = int64(float64(m.Bytes) * 0.45)
		} else {
			action = actRecompressPng
			est = int64(float64(m.Bytes) * 0.9)
		}
	}

	if opts.UseWebp && isRasterFormat(m.Format) {
		action = actWebp
		// WebP is typically ~25-30% smaller than JPEG at similar quality.
		est = int64(float64(estJPEGBytes(pixels, opts.JpegQuality)) * 0.72)
	}

	// Never-larger guarantee, reflected in the estimate.
	if est <= 0 || est >= m.Bytes {
		return actKept, m.Bytes
	}
	return action, est
}

// videoEstimates predicts the size of one video part under each handling the
// UI can choose, by re-running estimateAction with that handling switched on.
// The result fills MediaInfo.VideoEstimates (see types.go for the keys). A key
// is left out when that handling would leave the video unchanged, e.g. a
// compression level on a non-MP4 video, or a video below the minimum size, so
// the frontend can show "skip"/"kept" for it instead.
func videoEstimates(m MediaInfo, opts CompressionOptions) map[string]int64 {
	out := map[string]int64{}

	// Per-video "Remove" from the Videos tab (the override path, which ignores
	// the minimum size just like the image overrides do).
	o := opts
	o.PerImageOverrides = map[string]string{m.PartName: "remove"}
	if act, est := estimateAction(m, o); act == actRemoveVideo {
		out["remove"] = est
	}

	// The panel's "Remove videos" checkbox (the global path).
	o = opts
	o.PerImageOverrides = nil
	o.RemoveVideos = true
	if act, est := estimateAction(m, o); act == actRemoveVideo {
		out["removeAll"] = est
	}

	// Each MP4 compression level offered by the panel. Ranging over a Go map
	// visits keys in random order, which is fine: every level is independent.
	for name := range videoLevels {
		o = opts
		o.PerImageOverrides = nil
		o.RemoveVideos = false
		o.VideoCompression = name
		if act, est := estimateAction(m, o); act == actCompressVideo {
			out[name] = est
		}
	}
	return out
}

// downscaledPixels returns the pixel count after capping the longest edge at
// maxEdge (0 = no cap). Never upscales.
func downscaledPixels(w, h, maxEdge int) int64 {
	if maxEdge <= 0 {
		return int64(w) * int64(h)
	}
	longest := w
	if h > longest {
		longest = h
	}
	if longest <= maxEdge {
		return int64(w) * int64(h)
	}
	ratio := float64(maxEdge) / float64(longest)
	nw := int(float64(w) * ratio)
	nh := int(float64(h) * ratio)
	return int64(nw) * int64(nh)
}

// estJPEGBytes estimates JPEG output size: ~0.8 bytes/pixel at quality 85,
// scaled linearly by quality. Clamped to a small floor so tiny images do not
// estimate zero.
func estJPEGBytes(pixels int64, quality int) int64 {
	if quality <= 0 {
		quality = 85
	}
	bpp := 0.8 * (float64(quality) / 85.0)
	est := int64(float64(pixels) * bpp)
	if est < 1024 {
		est = 1024
	}
	return est
}
