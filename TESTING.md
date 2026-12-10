# TESTING.md: PPTX Compressor (web edition)

Three layers:

1. **Automated tests**: `go test ./...`, run by CI on every push/PR and inside
   the Docker build (a failing test fails the image).
2. **Local browser check**: the full UI against a local server or container.
3. **Manual PowerPoint gate**: open downloaded outputs in PowerPoint on
   Windows 11: **zero repair prompts**. Run before tagging a release.

---

## 1. Automated coverage

```bash
go vet ./... && gofmt -l . && go test ./... && scripts/engine-check.sh
```

### Engine (verbatim upstream tests)

`pptx_test.go`, `codec_test.go`, `decision_test.go`, `compressor_test.go`,
`batch_test.go`, `video_test.go`, `display_test.go` are copied byte-for-byte
from `pptx-compressor` and must stay green. They cover round-trip integrity,
format-conversion atomicity (part + content types + every `.rels`), rejection
of corrupt decks, stale-CRC tolerance, the never-larger rule, alpha detection,
the decision matrix, encoders, unused-media removal, font stripping, video
detection / placeholder / ffmpeg compression, display-size resizing and the
upstream batch modes. See the upstream `TESTING.md` for the scenario table.

### Web layer

| Area | Test | What it asserts |
|---|---|---|
| Single-file driver parity | `TestRunSingleJobMatchesUpstream` | same progress, per-image rows and **identical output bytes** as upstream `runCompression` |
| Source never replaced | `TestRunSingleJobNeverReplacesSource` | `ReplaceOriginal` from a client is ignored; the upload is untouched |
| Archive parity | `TestRunBatchJobArchiveMatchesUpstream` | zip entries (original names) byte-identical to upstream archive mode |
| Copy zip | `TestRunBatchJobCopyZipsCompressedNames` | entries `a_compressed.pptx`, `sub/b_compressed.pptx` identical to upstream copies |
| Batch cancel | `TestRunBatchJobCancelledLeavesNoZip` | no partial zip |
| Job queue | `TestJobQueuesWhenSlotsAreFull` | state `"queued"` while slots are full, then runs |
| Idle expiry | `TestSweepExpiresIdleSessions` | job cancelled, workspace removed |
| HTTP single flow | `TestSingleFileFlow` | upload → analyze → preview → start → poll → download; valid package, `Content-Disposition` name |
| Cancel | `TestCancelQueuedJob` | 409 on a second start, cancel → `"cancelled"`, no download |
| Isolation | `TestSessionsAreIsolated` | another browser cannot use a file id, progress or download |
| Rejections | `TestUploadRejections` | 413 oversize, 422 non-pptx / non-zip / zip bomb / pixel bomb |
| CSRF | `TestCrossOriginPostRefused` | foreign `Origin` → 403 |
| Traversal | `TestFolderPathTraversalRejected` | `..`, absolute, drive letter, backslash, empty segments → 400 |
| Scan rules | `TestFolderScanFiltersLikeUpstream` | `_compressed`, `~$`, non-pptx skipped; recursive on/off; sorted |
| Folder flow | `TestFolderCopyMode` | copy then archive zips (entry names, zip names), re-run without re-upload |
| Folder start checks | `TestFolderStartChecks` | `replace` → 400; missing uploads → 409 `upload_missing` + list |
| Static + headers | `TestStaticFilesAndHeaders`, `TestHealthz` | `/`, `/css/base.css`, CSP/nosniff, JSON 404, `/healthz` |

`scripts/engine-check.sh` (also in CI) fails when a verbatim engine file no
longer matches the hash recorded in `UPSTREAM.md`.

---

## 2. Local browser check

```bash
docker build -t pptxc .
```

```bash
docker run --rm -p 8080:8080 pptxc
```

Open <http://localhost:8080> and check:

| # | Flow | Expected | Pass? |
|---|---|---|---|
| 1 | Single file: Open… → Analyze | Upload progress, then the composition bar and Images / Videos / Fonts tabs with thumbnails | ☐ |
| 2 | Overrides, presets, Videos tab (MP4 compression with ffmpeg), Fonts tab | Estimates update as on desktop | ☐ |
| 3 | Compress | Progress bar, report card, `<name>_compressed.pptx` downloads; **Download** button downloads it again | ☐ |
| 4 | Cancel during upload and during compression | Upload aborted / "Compression cancelled", no download | ☐ |
| 5 | Folder: Open… (browser asks to upload N files) → Scan, Include subfolders on/off | Lists match the folder (no `_compressed`, `~$`, non-pptx) | ☐ |
| 6 | Folder Compress, "Create a new copy" | "Uploading n / N", then `<folder>_compressed.zip` with `<path>/<name>_compressed.pptx` | ☐ |
| 7 | Folder Compress again, "Archive all into one .zip" | No re-upload; `compressed_pptx_<timestamp>.zip` with original names | ☐ |
| 8 | Corrupt / non-pptx / password-protected file | Clean error toast, no crash | ☐ |

Visual check: apart from the differences listed in `CLAUDE.md` §5 the UI must
look exactly like the desktop app.

---

## 3. Manual PowerPoint gate (Windows 11, before each release tag)

Open each **downloaded** output in PowerPoint:

| # | Deck | Expected result | Pass? |
|---|---|---|---|
| 1 | Photo-heavy deck | Large % saved; every slide renders identically; **no repair prompt** | ☐ |
| 2 | Transparent-logo deck | Logos keep transparency; no repair prompt | ☐ |
| 3 | Deck with unused media ("remove unused" on) | File shrinks; all slides intact | ☐ |
| 4 | Deck with embedded fonts (some families ticked in the Fonts tab) | Opens; substitute fonts shown | ☐ |
| 5 | Deck with EMF + animated GIF | Both untouched | ☐ |
| 6 | Deck with an MP4 (compressed, and removed) | Plays (compressed) / shows its poster frame (removed); no repair prompt | ☐ |
| 7 | Already-optimized deck | Mostly "kept"; output ≤ input | ☐ |
| 8 | ~200 MB deck on the Azure deployment | Upload finishes within App Service's ~230 s request limit; completes; opens | ☐ |
| 9 | Folder zip (both modes) | Every deck inside opens without a repair prompt | ☐ |

**Release gate:** every produced file must open in PowerPoint with **zero
repair prompts**.

## README screenshots

`docs/screenshots/*.png` are captured with Playwright (Chromium, 1280x800
viewport, deviceScaleFactor 2) from a local server, with a single deck and a
small folder of decks. Capture them again whenever the visible UI changes,
and keep the same four views: Images tab with the Configuration panel, Videos
tab, compression report, Folder mode after a batch run.
