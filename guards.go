// =============================================================================
// guards.go — Input validation and HTTP hardening for the web edition.
// =============================================================================
//
// The desktop app only ever opened files the user picked on their own disk.
// The web edition accepts uploads from a network, so it checks every input
// BEFORE the verbatim engine sees it:
//
//   - size caps on request bodies (http.MaxBytesReader);
//   - a .pptx name and the ZIP magic bytes;
//   - a zip-bomb guard: the engine's OpenPptx reads every entry fully into
//     RAM, so the sum of the entries' declared uncompressed sizes (from the
//     ZIP central directory) is capped. archive/zip refuses to inflate an
//     entry past its declared size, so that sum is binding;
//   - a pixel-bomb guard: a tiny PNG can declare 100000x100000 pixels and the
//     engine would try to allocate tens of GB to decode it, so each raster
//     media part's declared dimensions are capped (header read only);
//   - relative-path sanitising for folder uploads (no "..", no absolute
//     paths, no drive letters, and the joined path must stay inside the
//     workspace);
//   - security headers and a same-origin check on state-changing requests.
// =============================================================================

package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"image"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
)

// limits holds the configurable caps (filled from env in main.go).
type limits struct {
	maxUploadBytes       int64 // one uploaded .pptx (MAX_UPLOAD_MB)
	maxUncompressedBytes int64 // sum of a deck's entries once inflated (MAX_UNCOMPRESSED_MB)
	maxZipEntries        int   // entries in one deck (MAX_ZIP_ENTRIES)
	maxImagePixels       int64 // width*height of one raster media part (MAX_IMAGE_MPX)
	maxBatchFiles        int   // decks in one folder run (MAX_BATCH_FILES)
}

// errInput marks an error caused by the client's input (reported as 4xx).
var errInput = errors.New("invalid input")

// inputErrorf builds an errInput-wrapped error with a user-facing message.
func inputErrorf(format string, a ...any) error {
	return fmt.Errorf("%w: %s", errInput, fmt.Sprintf(format, a...))
}

// zipMagic is the signature every ZIP (and so every .pptx) starts with.
var zipMagic = []byte("PK\x03\x04")

// hasPptxName reports whether name ends in ".pptx" (any letter case).
func hasPptxName(name string) bool {
	return strings.HasSuffix(strings.ToLower(name), ".pptx")
}

// sanitizeFileName reduces a browser-supplied file name to a safe base name:
// path separators and control characters are removed and the result is
// trimmed. It returns "" when nothing usable remains.
func sanitizeFileName(name string) string {
	// Browsers send a bare name, but older ones sent "C:\fakepath\x.pptx".
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == ':' || r == '"' {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "." || name == ".." {
		return ""
	}
	// Keep names reasonably short (most file systems cap at 255 bytes).
	if len(name) > 200 {
		ext := path.Ext(name)
		name = name[:200-len(ext)] + ext
	}
	return name
}

// sanitizeRelPath validates a folder-relative path sent by the browser for a
// batch upload (e.g. "Q3/Board deck.pptx") and returns it in clean,
// slash-separated form. It rejects anything that could escape the
// workspace: empty or "." segments, "..", absolute paths, backslashes and
// drive letters.
func sanitizeRelPath(rel string) (string, error) {
	if rel == "" || len(rel) > 1024 {
		return "", inputErrorf("missing or too long file path")
	}
	if strings.ContainsAny(rel, "\\\x00") || strings.HasPrefix(rel, "/") {
		return "", inputErrorf("invalid file path %q", rel)
	}
	parts := strings.Split(rel, "/")
	for i, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", inputErrorf("invalid file path %q", rel)
		}
		if strings.ContainsRune(p, ':') { // drive letters, alternate streams
			return "", inputErrorf("invalid file path %q", rel)
		}
		for _, r := range p {
			if unicode.IsControl(r) {
				return "", inputErrorf("invalid file path %q", rel)
			}
		}
		if len(p) > 255 {
			return "", inputErrorf("file path segment too long")
		}
		parts[i] = p
	}
	return strings.Join(parts, "/"), nil
}

// joinInside joins a sanitised relative path onto root and double-checks the
// result is still inside root (defence in depth on top of sanitizeRelPath).
func joinInside(root, rel string) (string, error) {
	full := filepath.Join(root, filepath.FromSlash(rel))
	back, err := filepath.Rel(root, full)
	if err != nil || back == "." || strings.HasPrefix(back, "..") || filepath.IsAbs(back) {
		return "", inputErrorf("invalid file path %q", rel)
	}
	return full, nil
}

// checkPptxFile validates a stored upload before the engine opens it: ZIP
// magic, entry count, total declared uncompressed size, and the declared
// dimensions of every raster media part. It only reads ZIP headers and image
// headers, never whole entries.
func checkPptxFile(p string, lim limits) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()

	head := make([]byte, 4)
	if _, err := io.ReadFull(f, head); err != nil || !bytes.Equal(head, zipMagic) {
		return inputErrorf("not a PowerPoint file (.pptx is a ZIP archive)")
	}

	zr, err := zip.OpenReader(p)
	if err != nil {
		return inputErrorf("not a valid .pptx: %v", err)
	}
	defer zr.Close()

	if lim.maxZipEntries > 0 && len(zr.File) > lim.maxZipEntries {
		return inputErrorf("the file has %d parts (limit %d)", len(zr.File), lim.maxZipEntries)
	}

	// Zip-bomb guard: the engine holds every inflated entry in RAM.
	if lim.maxUncompressedBytes > 0 {
		sizes := make([]uint64, len(zr.File))
		for i, zf := range zr.File {
			sizes[i] = zf.UncompressedSize64
		}
		if !expansionWithinLimit(sizes, uint64(lim.maxUncompressedBytes)) {
			return inputErrorf("the file expands to more than %d MB once unpacked (limit)",
				lim.maxUncompressedBytes>>20)
		}
	}

	// Pixel-bomb guard: read only each raster image's header.
	if lim.maxImagePixels > 0 {
		for _, zf := range zr.File {
			if !strings.HasPrefix(zf.Name, mediaPrefix) {
				continue
			}
			if err := checkImageHeader(zf, lim.maxImagePixels); err != nil {
				return err
			}
		}
	}
	return nil
}

// expansionWithinLimit reports whether the declared entry sizes add up to at
// most limit. It never computes a sum that could overflow: a ZIP64 entry can
// declare a size near 2^64, and a plain running total would wrap around to a
// small number and slip past the cap. Instead each size is compared with the
// room still left under the limit before it is added.
func expansionWithinLimit(sizes []uint64, limit uint64) bool {
	var total uint64 // always <= limit, so limit-total cannot underflow
	for _, n := range sizes {
		if n > limit-total {
			return false
		}
		total += n
	}
	return true
}

// checkImageHeader rejects a media part whose declared pixel count is above
// maxPixels. image.DecodeConfig reads only the header (it stops as soon as it
// knows the dimensions), streaming from the ZIP entry. Non-image parts and
// undecodable headers are left to the engine, which skips what it cannot
// decode.
func checkImageHeader(zf *zip.File, maxPixels int64) error {
	rc, err := zf.Open()
	if err != nil {
		return nil // the engine reports unreadable parts itself
	}
	defer rc.Close()
	// The limit bounds the work on a malformed header (a JPEG may carry
	// several 64 KB metadata segments before its size marker).
	cfg, _, err := image.DecodeConfig(bufio.NewReader(io.LimitReader(rc, 8<<20)))
	if err != nil {
		return nil
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxPixels {
		return inputErrorf("image %s is %dx%d pixels (limit %d megapixels)",
			path.Base(zf.Name), cfg.Width, cfg.Height, maxPixels/1_000_000)
	}
	return nil
}

// =============================================================================
// HTTP hardening
// =============================================================================

// contentSecurityPolicy allows exactly what index.html loads: our own files,
// the Inter font from Google Fonts and feather-icons from unpkg (both loaded
// the same way as in the desktop app), inline style attributes (used for
// display:none toggles) and data: images (thumbnails).
const contentSecurityPolicy = "default-src 'self'; " +
	"script-src 'self' https://unpkg.com; " +
	"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; " +
	"font-src 'self' https://fonts.gstatic.com; " +
	"img-src 'self' data:; " +
	"connect-src 'self'; " +
	"object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"

// securityHeaders wraps h and adds the security headers to every response.
func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdr := w.Header()
		hdr.Set("Content-Security-Policy", contentSecurityPolicy)
		hdr.Set("X-Content-Type-Options", "nosniff")
		hdr.Set("X-Frame-Options", "DENY")
		hdr.Set("Referrer-Policy", "no-referrer")
		hdr.Set("Cross-Origin-Opener-Policy", "same-origin")
		hdr.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.ServeHTTP(w, r)
	})
}

// sameOrigin reports whether a state-changing request comes from our own
// page. Browsers send Origin on POST; when it is present it must match the
// Host the request was sent to. (The SameSite=Strict cookie already blocks
// cross-site requests; this is a second, independent check.)
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		// Non-browser clients (curl, tests) send no Origin. They also have
		// no victim's cookie to abuse, so there is nothing to protect.
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	// Behind a reverse proxy the public host name may arrive in
	// X-Forwarded-Host instead. A cross-site page cannot add that header to a
	// victim's request without a CORS preflight, which this server never
	// approves.
	if fwd := r.Header.Get("X-Forwarded-Host"); fwd != "" {
		return strings.EqualFold(u.Host, strings.TrimSpace(strings.Split(fwd, ",")[0]))
	}
	return false
}
