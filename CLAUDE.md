# CLAUDE.md: PPTX Compressor (web edition)

> This file is the single source of truth for Claude Code working on this project.
> Read it fully before making any change. Follow every rule without exception.

---

## 1. Project Overview

**PPTX Compressor (web edition)** shrinks PowerPoint (`.pptx`) files by
intelligently recompressing their embedded images (and, optionally, videos and
embedded fonts). It is the **browser version** of the desktop app
**`Rosca75/pptx-compressor`** (Wails v2): the same engine and the same UI,
served by a plain Go `net/http` server and hosted on **Azure App Service** as a
**Linux container** with ffmpeg.

The user picks a `.pptx` (or a folder of them) in the browser, it is uploaded,
analysed and compressed on the server, and the result is **downloaded** as
`<name>_compressed.pptx` (or one `.zip` in Folder mode). **The user's original
is never modified** (the server only ever sees an uploaded copy).

**Owner profile:**
- Running on **Windows 11**, Go installed via `winget install GoLang.Go`
- Comfortable with Python, TypeScript/JS, web frontends; **not a Go expert**
- **Go code must be heavily commented**: explain every function and non-obvious block
- Prerequisites: Go 1.25+ (jpegli minimum). ffmpeg on PATH for MP4 compression
  (optional locally; always present in the container). Docker for image builds.
- Run locally: `go run .` → <http://localhost:8080>
- Container: `docker build -t pptxc .` then
  `docker run --rm -p 8080:8080 pptxc` → <http://localhost:8080>
  (add `-e COOKIE_SECURE=false` when testing from another host over plain HTTP)

---

## 2. Relationship with the desktop repo (read this first)

The desktop repo **`pptx-compressor`** keeps being maintained. This repo copies
its engine **verbatim** at a recorded SHA (see `UPSTREAM.md`) and keeps every
web-only change in **separate files**, so later engine fixes port with a clean
diff.

- **Verbatim engine files are never edited here: fix upstream in
  `pptx-compressor`, then port with `scripts/engine-sync.sh`.** The list is
  `scripts/engine-files.txt` (10 engine files + 7 engine test files); CI runs
  `scripts/engine-check.sh`, which fails if any of them differs from the hash
  recorded in `UPSTREAM.md`.
- **The upstream repo is read-only from here.** Never commit, push, branch or
  open pull requests in `pptx-compressor` from this project's work.
- Upstream `app.go` / `main.go` import Wails and are not copied: their logic
  is hand-ported (table in `UPSTREAM.md` → "Hand-ported logic").
- `static/` was copied and then adapted; when syncing, diff upstream's
  `static/` against ours and keep the web-only edits listed in section 5.

---

## 3. Repository Structure

```
pptx-compressor-web/
├── main.go            Web server entry point: embed static/, env config, timeouts, SIGTERM shutdown, -healthcheck
├── handlers.go        HTTP API: one endpoint per upstream Wails method + uploads/downloads
├── guards.go          Upload validation (size, ZIP magic, zip/pixel-bomb), path sanitising, security headers, same-origin check
├── session.go         Per-browser sessions: cookie, workspace, progress, idle sweeper
├── webjobs.go         Session-scoped drivers (mirror upstream runCompression / runBatchCompression) + job semaphore
├── analysis.go        Hand-port of upstream App.AnalyzePptx / GetImagePreview
├── compat.go          State-less App shim so the verbatim compressor_test.go compiles
├── *_test.go (web)    handlers_test.go, webjobs_test.go
│
├── pptx.go analyzer.go codec.go compressor.go batch.go resize.go types.go
├── video.go video_windows.go video_other.go          ← VERBATIM engine (never edit)
├── pptx_test.go codec_test.go decision_test.go compressor_test.go
├── batch_test.go video_test.go display_test.go        ← VERBATIM engine tests (never edit)
│
├── UPSTREAM.md        Upstream SHA, file categories, hand-port table, porting steps, hashes
├── scripts/
│   ├── engine-files.txt   List of verbatim files
│   ├── engine-check.sh    CI: verbatim files match UPSTREAM.md hashes
│   └── engine-sync.sh     Port upstream engine changes (reads upstream checkout only)
├── Dockerfile / .dockerignore   golang:1.25-bookworm build+test → debian:bookworm-slim + ffmpeg, non-root, :8080
├── .github/workflows/
│   ├── ci.yml         vet + gofmt + test + engine-check + docker build
│   └── deploy.yml     tag v* / manual → ACR push → App Service deploy (OIDC)
├── docs/
│   ├── DEPLOY.md              Hosting requirements for the platform team
│   ├── screenshots/           README screenshots (regenerate after visible UI changes)
│   └── WEB_MIGRATION_PLAN.md  The plan this repo was built from
└── static/            Frontend (embedded via //go:embed all:static)
    ├── index.html  favicon.png
    ├── css/        base.css layout.css table.css components.css   (verbatim)
    └── js/         app.js state.js api.js helpers.js components.js analyze.js options.js
                    compress.js batch.js tabs.js table.js videos.js fonts.js report.js
```

---

## 4. Architecture: Go HTTP server + browser

```
Browser (static/ UI, same look as the desktop app)
   │  fetch() JSON + multipart uploads + downloads, session cookie pptxc_sid
   ▼
Go net/http server (stdlib only)
   ├─ static files from //go:embed all:static (fs.Sub strips "static/")
   ├─ /api/* handlers → *Session
   ├─ session store: in memory, cookie id, idle-TTL sweeper, temp workspace per session
   └─ verbatim engine: compressFileCore, compressOneForBatch, AnalyzeMedia, thumbnailBase64, ffmpeg …
```

### Sessions

- Cookie `pptxc_sid` (64 hex chars from `crypto/rand`; HttpOnly, Secure,
  SameSite=Strict). No login: the app is hosted inside the firm's tenant.
- Each session has a private workspace under `WORK_DIR` (`s-<random>`):
  `single/<fileId>/<name>.pptx` (+ `<name>_compressed.pptx`),
  `batch/src/<relative path>`, `batch/out/<zip>`.
- Sessions idle longer than `SESSION_TTL_MIN` are deleted (job cancelled,
  workspace removed). In-memory state ⇒ **exactly one instance**.
- One job (single or batch) per session at a time. Across sessions, a
  semaphore (`MAX_CONCURRENT_JOBS`) limits analyses + compressions; a waiting
  job reports state `"queued"`.
- Only POST requests create a session (at most 1000 live sessions, then 503).
  A GET without a session is answered from an empty, unstored `Session`
  (progress `"idle"`, preview `""`, download 404) and creates nothing.
- The analysed deck is **not** kept in memory: Analyze drops the opened
  package, and `GET /api/preview` reads the one requested `ppt/media/` part
  from the uploaded file (at most 4 thumbnail decodes at a time, server-wide).
- Swept sessions are marked `closed`; a request still holding one refuses to
  store files (410) instead of recreating the deleted workspace.
- Every error string leaves the server through `Session.scrub`, which strips
  workspace paths (single: display name; batch: folder-relative path).

### API (frontend call in `api.js` → endpoint)

| Upstream Wails method | `api.js` | Endpoint | Notes |
|---|---|---|---|
| `SelectPptxFile` | *(browser)* | - | hidden `#file-input` in `analyze.js` |
| - | `apiUploadPptx(file, onProgress)` | `POST /api/upload` (multipart `file`) | → `{fileId, name, bytes}`; replaces the session's previous deck |
| `AnalyzePptx(path)` | `apiAnalyzePptx(fileId)` | `POST /api/analyze {fileId}` | upstream `AnalysisResult`; `path` = display name |
| `StartCompression(req)` | `apiStartCompression({fileId, options})` | `POST /api/compress/start` | `replaceOriginal` forced false |
| `GetProgress` | `apiGetProgress()` | `GET /api/compress/progress` | `outputPath` = file name only; extra state `"queued"` |
| `CancelCompression` | `apiCancelCompression()` | `POST /api/cancel` | single or batch |
| `GetImagePreview(part)` | `apiGetImagePreview(part)` | `GET /api/preview?part=…` | JSON string (base64) |
| `OpenOutputFolder` | `apiDownloadResult()` | `GET /api/compress/download` | attachment `<name>_compressed.pptx` |
| `SelectFolder` | *(browser)* | - | hidden `#folder-input` (`webkitdirectory`) in `batch.js` |
| `ScanFolder(path, rec)` | `apiScanFolder(folder, recursive, files)` | `POST /api/folder/scan` | names + sizes only; upstream filters |
| - | `apiUploadBatchFile(file, relPath, onProgress)` | `POST /api/folder/upload?path=…` | one request per deck |
| `StartBatchCompression(req)` | `apiStartBatchCompression(req)` | `POST /api/folder/start {recursive, outputMode, options, files}` | `copy` / `archive`; `replace` → 400; 409 `upload_missing` lists decks to re-upload |
| `GetBatchProgress` | `apiGetBatchProgress()` | `GET /api/folder/progress` | relative paths only |
| - | `apiDownloadBatch()` | `GET /api/folder/download` | the zip |
| - | - | `GET /healthz` | App Service health check |

Errors are JSON `{error, code}` with a 4xx/5xx status; `api.js` throws an
`ApiError` whose `toString()` is the message. Codes the frontend acts on:
`upload_missing` (re-upload once and retry), `aborted` (user cancelled an
upload). `session_expired` (410) means the session was swept mid-request.

### Long-running work: Start / Progress / Cancel

Same polling model as upstream: Start returns at once, the frontend polls
progress every 500 ms, Cancel cancels the job's context (the pipeline stops
between images and kills ffmpeg). When the state becomes `"done"` the report
renders **and the result downloads automatically**; the report also has a
**Download** button. Each poll checks after its `await` that its timer is still
the live one, so overlapping polls never download twice. A poll that reads
`"idle"` during a run means the server lost the session (restart or expiry):
polling stops with a message.

### Configuration (env, all optional)

`PORT` 8080 · `MAX_UPLOAD_MB` 500 · `MAX_UNCOMPRESSED_MB` 2048 ·
`MAX_ZIP_ENTRIES` 20000 · `MAX_IMAGE_MPX` 150 · `MAX_BATCH_FILES` 500 ·
`MAX_CONCURRENT_JOBS` 2 · `SESSION_TTL_MIN` 30 · `WORK_DIR` `<tmp>/pptxc` ·
`COOKIE_SECURE` true. See `main.go` and `docs/DEPLOY.md`.

### Input guards (`guards.go`): run on every upload, before the engine

Body size cap (413) · `.pptx` name + ZIP magic (422) · zip-bomb guard: sum of
declared uncompressed sizes from the central directory ≤ `MAX_UNCOMPRESSED_MB`
(binding, since `archive/zip` refuses to inflate past a declared size) · entry
count cap · pixel-bomb guard: each media image's header dimensions ≤
`MAX_IMAGE_MPX` · folder paths: no `..`, `.`, empty segments, absolute paths,
backslashes or drive letters, and the joined path must stay inside the
workspace · security headers (CSP, nosniff, frame-ancestors none) · POSTs with
a foreign `Origin` are refused (403).

---

## 5. Frontend Architecture

Vanilla-JS ES modules under `static/js/`, CSS under `static/css/`,
`index.html` loads `js/app.js` via `<script type="module">`. **Zero npm
dependencies, no build step**: the corporate proxy blocks npm. Fonts (Inter
from Google Fonts) and feather icons (unpkg) load exactly as upstream.

**`api.js` is the isolation layer**: it holds every `fetch()` /
`XMLHttpRequest` to the server. No other module talks to the server directly.

### Web-only differences from the desktop UI (everything else is identical)

1. **Open…** opens the browser file picker (`#file-input`, `accept=".pptx"`);
   the path box shows the **file name**.
2. **Analyze** uploads the deck once (progress bar "Uploading …", Cancel
   aborts); Compress reuses the uploaded copy.
3. The result **downloads automatically** as `<name>_compressed.pptx`; the
   report has a **Download** button instead of **Open folder**; "Saved to:"
   reads "File:".
4. The **"Replace the original file"** radio and its warning are removed.
5. **Folder mode**: Open… uses the folder picker (`#folder-input`,
   `webkitdirectory`; the browser asks to confirm the upload of N files). Scan
   sends only names and sizes. Compress uploads decks one by one ("Uploading
   n / N", decks already uploaded for this folder are skipped), then downloads
   one zip: *new copy* → `<rel path>/<name>_compressed.pptx`
   (`<folder>_compressed.zip`); *archive* → original names
   (`compressed_pptx_<timestamp>.zip`).
6. **Include subfolders** filters on the browser's relative paths.
7. A job waiting for a server slot shows "Waiting for the server…".

Adapted modules: `index.html`, `api.js`, `state.js`, `analyze.js`,
`compress.js`, `batch.js`, `report.js`, `options.js`, `components.js`
(`showUploadProgress`). All CSS and the other JS modules are upstream's.

### Module map

```
static/js/
├── app.js        Entry point: imports modules, wires init() on DOMContentLoaded
├── state.js      Shared state object (single source of truth)
├── api.js        All server calls: fetch()/XHR to same-origin /api/* (isolation layer)
├── helpers.js    Pure formatting utilities (formatBytes, formatSavings, ...)
├── components.js showToast(), showConfirm(), showUploadProgress()
├── analyze.js    File picker + upload + Analyze flow → renderAnalysis
├── options.js    Configuration panel: edge bar, collapsible sections per tab, read values, enable/disable, video wiring
├── compress.js   StartCompression + GetProgress polling loop + Cancel + auto-download
├── batch.js      Folder mode: Single/Folder switch, folder picker, scan, uploads, batch run, report, zip download
├── tabs.js       Main area orchestrator: composition bar + Images/Videos/Fonts tabs
├── table.js      Renders the Images tab (media parts, excluding videos)
├── videos.js     Renders the Videos tab (per-video choices, bulk bar, estimates)
├── fonts.js      Renders the Fonts tab (per-family embedded-font selection)
└── report.js     Renders the before/after report card
```

### UI layout: 3 zones (unchanged from upstream)

The Main Area is split into three tabs (**Images / Videos / Fonts**) above a
file-composition breakdown (images / videos / fonts / other). Each tab header
shows that category's size and potential saving; an empty category's tab is
greyed out. The **Videos tab** mirrors the Images tab (row checkboxes, bulk
bar, per-video Compress / Skip / Remove; Compress = follow the panel, sent as
no override; Remove = placeholder MP4). The **Configuration panel** (right) is
hidden at launch and opened from the **edge bar** (`#config-edge`); its three
collapsible sections (General / Image / Video settings) follow the active tab.
General settings = output file + cleanup. Explanations live in hover
tooltips. Analyze/Compress stay hidden until a file or folder is selected. No
em dashes in user-visible text.

```
┌────────────────────────────────────────────────────────────────┐
│  Top Bar: [file name][Open…]  [Analyze][Compress][Cancel]      │
│  [━━━━━━ progress bar (upload / compression) ━━━━━━━━━━━━]     │
├─────────────────────────────────────────┬─┬────────────────────┤
│  Main Area                              │▌│  Configuration [x] │
│  Composition bar (images/videos/fonts/…)│▌│  > General settings│
│  [ Images | Videos | Fonts ] tabs       │▌│  > Image or Video  │
│  active tab's table / font list         │▌│    settings        │
│  + before/after report card [Download]  │▌│                    │
└─────────────────────────────────────────┴─┴────────────────────┘
```

---

## 6. PPTX Domain Rules (non-negotiable)

1. **A `.pptx` is a ZIP** with `[Content_Types].xml`, a `_rels` graph and
   parts; images live under `ppt/media/`.
2. **Format conversion is atomic across three edits**: rename the part, update
   `[Content_Types].xml`, rewrite **every** `.rels` that references it. (Engine
   code: upstream only.)
3. **Never enlarge**: if re-encoding is not smaller, keep the original bytes.
4. **Never modify the source.** On the web the source is the user's own file;
   the server works on an uploaded copy and the result is **downloaded** as
   `<name>_compressed.pptx`. `ReplaceOriginal` is always forced false.
5. **Always skip vectors and animated GIFs** (EMF, WMF, SVG, multi-frame GIF).
   Videos are only touched by the opt-in video options (placeholder MP4 or
   ffmpeg MP4 recompression; without ffmpeg the option is disabled). A
   per-video override wins over those options.
6. **Alpha detection samples the full alpha channel**, never metadata.
7. **WebP is opt-in** (PowerPoint reads it only on Microsoft 365 2402+).
8. **Batch mode reuses the single-file engine.** The scan filters the uploaded
   names with upstream's `isBatchCandidate` (skips `*_compressed.pptx`, `~$*`
   lock files, non-`.pptx`) and warns above 200 files (hard cap
   `MAX_BATCH_FILES`). Decks run sequentially through `compressOneForBatch`;
   a failure on one deck is recorded for that file and the batch continues.
   Web output modes: **copy** (zip of `<name>_compressed.pptx`, paths kept)
   and **archive** (zip of original names, upstream's layout). **replace**
   does not exist on the web.
9. **Uploads are untrusted**: every upload passes `guards.go` before the engine
   opens it; paths sent to the browser are display names or folder-relative
   paths, never server paths.

---

## 7. Coding Rules

1. **Read before writing.** Read a file before modifying it. Never assume its contents.
2. **Never edit a verbatim engine file** (`scripts/engine-files.txt`). Fix it
   upstream, then `scripts/engine-sync.sh`. Web behaviour goes in new files.
3. **stdlib-first.** Prefer the Go standard library (the server is
   `net/http`, `crypto/rand`, `mime/multipart`, `archive/zip`). Reach for a
   dependency only when the stdlib genuinely cannot do the job.
4. **CGo is forbidden.** The corporate build environment cannot compile CGo
   (the image builds with `CGO_ENABLED=0`). The sanctioned exception mechanism
   is CGo-free WASM libraries from `github.com/gen2brain`.
5. **New dependencies require justification** and owner sign-off. Current set:
   `jpegli`, `webp`, `golang.org/x/image` (as upstream). No Wails.
6. **All backend calls go through `api.js` fetch helpers to same-origin
   `/api/*`.** No other module calls `fetch()` or `XMLHttpRequest`.
7. **Asset paths have no `/static/` prefix.** `fs.Sub` strips it: a file at
   `static/css/base.css` loads as `/css/base.css`.
8. **`static/` is the active frontend directory.** There is no `frontend/` directory.
9. **State lives in `state.js` only.** No shared module-level state elsewhere.
   Server-side per-user state lives in `*Session` only, never in package
   globals (the upstream globals in `types.go` are for the upstream drivers).
10. **Comment all Go code.** The owner is not a Go expert. Explain every
    non-obvious construct.
11. **Test after every change.** `go vet ./... && gofmt -l . && go test ./...
    && scripts/engine-check.sh`, then `go run .` and verify in a browser at
    <http://localhost:8080>.
