# Plan: PPTX Compressor web edition in a new repository (`pptx-compressor-web`), deployed on Azure App Service

## Context

`pptx-compressor` is a Wails v2 desktop app (Go engine + vanilla-JS UI embedded via `//go:embed all:static`).
The goal is a web application with the same UI and features, deployable on an Azure Web App.

The work happens in a **new repository, `pptx-compressor-web`** (the session's primary, writable repo). The
desktop repo **`pptx-compressor`** is attached to the same session **read-only**, and the desktop app will
**keep being maintained**. So the web repo copies the engine with as few edits as possible, and web-only code
goes into new files, so later engine fixes can be ported with a clean diff.

**Current session** (started from `pptx-compressor`): deliver this plan only, as a markdown file the owner
carries into the new session. No change to `pptx-compressor`. Implementation starts in the new session launched
from `pptx-compressor-web`.

### Decisions (all taken by the owner)

| Topic | Decision |
|---|---|
| Repositories | New `pptx-compressor-web` (writable). `pptx-compressor` read-only source: never commit, push, branch or open PRs there. |
| Desktop app | Keeps living in `pptx-compressor`. The web repo has no Wails code. |
| Engine sharing | Engine files copied **verbatim** at a recorded upstream SHA; web code lives in new files. |
| Git history | **Fresh history**: the first commit is a snapshot taken from upstream at a recorded SHA. |
| Local file access | **Upload / download only** (every browser). |
| Hosting | Azure App Service, **Linux custom container** with ffmpeg, image in Azure Container Registry (ACR). |
| Access | No app-level authentication. The app is hosted in the firm-owned Azure tenant. |
| Folder-mode outputs | **Both kept**, each downloads a zip ("new copy" = `_compressed` names, "archive" = original names). |
| Result delivery | **Auto-download** when the job ends **+ Download button** in the report. |
| Azure resources | **Created outside the repo** (platform team / existing). Repo holds Dockerfile, deploy workflow, requirements doc. |
| Deploy trigger | **Tag `v*`** plus manual run. |

### Behaviour changes forced by "upload / download only"

Everything else (layout, tabs, tables, options, presets, overrides, progress, report, CSS) stays identical.

1. **Open…** opens the browser file picker (`<input type="file" accept=".pptx">`). The path box shows the **file name** (browsers hide full paths).
2. **Analyze** uploads the deck once; Compress reuses the uploaded copy.
3. The result is **downloaded** as `<name>_compressed.pptx` (auto, plus a **Download** button in place of **Open folder**; "Saved to:" becomes "File:").
4. **"Replace the original file"** radio and its warning are **removed**.
5. **Folder mode**: Open… uses a folder picker (`<input type="file" webkitdirectory>`, the browser asks "upload N files?"). Scan sends only names and sizes. Compress uploads decks one by one, then downloads one zip: *new copy* → `<rel path>/<name>_compressed.pptx`; *archive* → original names (today's archive layout).
6. **Include subfolders** keeps working (filtered on the browser's relative paths).

---

## Upstream source: what is copied, adapted, or left behind

Upstream snapshot: `pptx-compressor` @ `1a97cb2ef43a3ef52ea02f7625e2bd0860483faf` (current `main`; re-confirm at Phase 0
and record whatever SHA is actually used). Copy file bytes with `git -C <upstream> show <sha>:<file>` so line endings
and content are exactly upstream's, never via an editor.

| Category | Files | Treatment |
|---|---|---|
| **Engine, verbatim** (never edited in the web repo) | `pptx.go`, `analyzer.go`, `codec.go`, `compressor.go`, `batch.go`, `resize.go`, `types.go`, `video.go`, `video_windows.go`, `video_other.go` | Copied byte-for-byte |
| **Engine tests, verbatim** | `pptx_test.go`, `codec_test.go`, `decision_test.go`, `compressor_test.go`, `batch_test.go`, `video_test.go`, `display_test.go` | Copied byte-for-byte; must stay green |
| **Frontend, copied then adapted** | `static/**` | CSS untouched; `index.html` and some JS modules edited (Phase 3) |
| **Copied then rewritten** | `CLAUDE.md`, `README.md`, `TESTING.md`, `.gitignore`, `.gitattributes`, `LICENSE` | Web-specific content |
| **Not copied** | `main.go`, `app.go`, `wails.json`, `build/` (except `appicon.png` → `static/favicon.png`), `.github/workflows/release.yml` | Wails-only |

Why verbatim works without touching the engine:
- Only `main.go` and `app.go` import Wails, so the engine compiles without it.
- `compressFileCore` (`compressor.go`), `compressOneForBatch`, `archiveEntryName`, `addFileToZip`, `isBatchCandidate`, `batchWarnThreshold` (`batch.go`) are already free of global state, so the web layer calls them directly.
- The upstream globals (`jobMutex`, `jobProgress`, `batchProgress`, `jobCancel` in `types.go`) and the global-writing drivers `runCompression` / `runBatchCompression` stay in the copy (unused by the web code; still exercised by the copied tests).

**`UPSTREAM.md`** (new) records the snapshot SHA, the verbatim file list, and the porting procedure.
**`scripts/engine-sync.sh`** (new) runs, read-only against the upstream checkout:
`git -C <upstream> diff <recorded-sha> <new-sha> -- <engine files>` → `git apply` in the web repo, then the
developer updates the SHA and hashes in `UPSTREAM.md`. A CI check (`scripts/engine-check.sh`) compares each
verbatim file's SHA-256 with the hash stored in `UPSTREAM.md`, so an accidental engine edit in the web repo fails CI.

---

## Target architecture

```
Browser (static/ UI, unchanged look)
   │  fetch() JSON + multipart uploads + downloads, session cookie
   ▼
Go net/http server (stdlib only)                       ← new files only
   ├─ static files from //go:embed all:static (same fs.Sub as upstream)
   ├─ /api/* handlers → *Session methods
   ├─ session store: in-memory, cookie id, idle-TTL sweeper, temp workspace per session
   └─ verbatim engine: compressFileCore, compressOneForBatch, AnalyzeMedia, thumbnailBase64, ffmpeg …
Container: Debian slim + ffmpeg, non-root, $PORT (8080)
Azure (provisioned outside the repo): ACR → App Service Linux container ← GitHub Actions (OIDC, tag v*)
```

`go.mod`: module `pptx-compressor-web`, `go 1.25.0`, requires `gen2brain/jpegli`, `gen2brain/webp`, `golang.org/x/image`
at upstream's versions; **no Wails**. No new modules (net/http, crypto/rand, mime/multipart, archive/zip are stdlib).

### API surface

| Upstream Wails method | Web endpoint | Notes |
|---|---|---|
| `SelectPptxFile` | *(browser)* | hidden file input in `analyze.js` |
| — | `POST /api/upload` (multipart, 1 file) | saved to session workspace → `{fileId, name, bytes}` |
| `AnalyzePptx(path)` | `POST /api/analyze {fileId}` | returns upstream `AnalysisResult`; `path` = display name |
| `StartCompression(req)` | `POST /api/compress/start {fileId, options}` | `ReplaceOriginal` forced false |
| `GetProgress` | `GET /api/compress/progress` | `outputPath` = file name only |
| `CancelCompression` | `POST /api/cancel` | single or batch |
| `GetImagePreview(part)` | `GET /api/preview?part=…` | base64 string, so `table.js` is unchanged |
| `OpenOutputFolder` | `GET /api/compress/download` | `Content-Disposition: attachment; filename="<name>_compressed.pptx"` |
| `SelectFolder` | *(browser)* | `webkitdirectory` input in `batch.js` |
| `ScanFolder(path, rec)` | `POST /api/folder/scan {folder, recursive, files:[{path,bytes}]}` | filtered with upstream `isBatchCandidate` + `batchWarnThreshold` |
| — | `POST /api/folder/upload` (multipart, 1 file + relative path) | one request per deck |
| `StartBatchCompression(req)` | `POST /api/folder/start {recursive, outputMode, options}` | `copy` or `archive`; `replace` rejected |
| `GetBatchProgress` | `GET /api/folder/progress` | relative paths only |
| — | `GET /api/folder/download` | the zip |
| — | `GET /healthz` | App Service health check |

---

## Implementation phases (all in `pptx-compressor-web`)

Each phase ends with `go vet ./...`, `gofmt -l .` empty, `go test ./...` green. New Go code heavily commented (owner rule).

### Phase 0: Bootstrap the repo

1. Confirm the upstream checkout is attached and its HEAD SHA; record it.
2. Copy files per the table above with `git -C <upstream> show <sha>:<path>`; write `UPSTREAM.md` (SHA, file list, SHA-256 of each verbatim file, porting steps).
3. Add this plan as `docs/WEB_MIGRATION_PLAN.md`.
4. Temporary `main.go` that only serves `static/` so `go build` and the copied engine tests pass on Wails-free `go.mod`.
5. First commit = snapshot (fresh history), pushed on the session's development branch; PR opened in `pptx-compressor-web` only.

### Phase 1: Session layer (new files)

- **`session.go`**: `Session{id, workDir, mu, analyzed *PptxFile, uploads map[string]upload, single ProgressResult, batch BatchProgressResult, cancel context.CancelFunc, lastSeen}`; `sessionStore` with `crypto/rand` ids, cookie `pptxc_sid` (HttpOnly, Secure, SameSite=Strict), sweeper that cancels jobs and removes the workspace after `SESSION_TTL_MIN` idle.
- **`webjobs.go`**: session-scoped drivers that mirror upstream logic without globals:
  - `runSingleJob(ctx, s, srcPath, opts)`: same callbacks as upstream `runCompression`, written to `s.single`; calls `compressFileCore` with staging path `compressedOutputPath(src)` inside the workspace.
  - `runBatchJob(ctx, s, files, outputMode, opts)`: same loop as upstream `runBatchCompression`, calling `compressOneForBatch`; for *copy* it then zips the `_compressed.pptx` outputs with `addFileToZip`; *archive* uses the upstream zip path.
  - Job concurrency semaphore (`MAX_CONCURRENT_JOBS`, default 2); a waiting job reports `"queued"` (frontend shows running at 0%).
- **`webjobs_test.go`**: progress and output parity with upstream drivers on the same synthetic fixtures (reuse builders from the copied `pptx_test.go`).

### Phase 2: HTTP server (new files)

- **`main.go`** (final): embed, `fs.Sub`, mux (Go 1.22+ method patterns), env config (`PORT` 8080, `MAX_UPLOAD_MB` 500, `MAX_CONCURRENT_JOBS` 2, `SESSION_TTL_MIN` 30, `WORK_DIR` `os.TempDir()/pptxc`), timeouts, graceful SIGTERM shutdown.
- **`handlers.go`**: JSON decode → `*Session` method → JSON encode; bodies of upstream `AnalyzePptx`, `GetImagePreview` etc. reproduced on `*Session` (upstream `app.go` is the reference, not copied).
- **`guards.go`**: `http.MaxBytesReader`; ZIP magic + `.pptx` name check; **zip-bomb guard before `OpenPptx`** by summing `UncompressedSize64` from the central directory (`archive/zip` refuses entries that exceed their declared size, so the header sum is binding), caps env-configurable; relative-path sanitising for batch uploads (reject `..`, absolute, drive letters; joined path must stay inside the workspace); max batch files; security headers.
- **`handlers_test.go`** (`httptest`): upload → analyze → start → poll → download; cancel; two sessions isolated; 413 on oversize; traversal rejected; bomb rejected; copy/archive zip entry names.

### Phase 3: Frontend adaptation (`static/`)

- **`js/api.js`**: same export names where the call still exists; `fetch()` with `credentials: 'same-origin'`; add `apiUploadPptx(file, onProgress)`, `apiUploadBatchFile(file, relPath, onProgress)` (XMLHttpRequest for upload progress), `apiDownloadResult()`, `apiDownloadBatch()`; remove `apiSelectPptxFile`, `apiSelectFolder`, `apiOpenOutputFolder`.
- **`js/state.js`**: `pptxPath` → `pptxFile` + `fileId` + display name; `folderPath` → `folderFiles` + folder name.
- **`js/analyze.js`**, **`js/compress.js`** (auto-download on done), **`js/batch.js`** (folder input, scan list, sequential uploads with "Uploading n/N" on the existing progress bar, then poll, auto-download zip), **`js/report.js`** + batch report (Download button, "File:").
- **`js/options.js`** + **`index.html`**: remove Replace radio and `#replace-warning`; add two hidden inputs; reword tooltips that say "next to the original". Fonts and feather icons stay as upstream loads them.

### Phase 4: Container

- **`Dockerfile`** multi-stage: `golang:1.25-bookworm` builds `CGO_ENABLED=0 go build -trimpath -ldflags="-s -w"` and runs `go test ./...`; runtime `debian:bookworm-slim` + `ffmpeg ca-certificates`, non-root user, `EXPOSE 8080`. Upstream `ffmpegPath()` finds ffmpeg on PATH unchanged.
- **`.dockerignore`**.

### Phase 5: CI/CD and hosting requirements

- **`.github/workflows/ci.yml`**: ubuntu; `go vet`, `gofmt`, `go test ./...`, `scripts/engine-check.sh`, `docker build`.
- **`.github/workflows/deploy.yml`**: on tag `v*` and manual dispatch: `azure/login` (OIDC) → build + push `:<tag>` / `:latest` to ACR → `azure/webapps-deploy`. Secrets `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, `AZURE_SUBSCRIPTION_ID`; variables `ACR_NAME`, `WEBAPP_NAME`, `RESOURCE_GROUP`.
- **`docs/DEPLOY.md`** for the platform team: Web App for Containers (Linux) + ACR with managed identity `AcrPull`; app settings `WEBSITES_PORT=8080`, `WEBSITES_ENABLE_APP_SERVICE_STORAGE=false`, optional limits; `alwaysOn`, health check `/healthz`, ARR affinity on; one instance (in-memory sessions); memory roughly 2-3x the largest deck per concurrent job; GitHub OIDC federated credential with `AcrPush` + `Website Contributor`; first deploy and rollback (re-run on previous tag).

### Phase 6: Documentation

- **`CLAUDE.md`** for the web repo: upstream relationship and the rule **"verbatim engine files are never edited here: fix upstream in `pptx-compressor`, then port with `scripts/engine-sync.sh`"**; read-only status of the upstream repo; web architecture (HTTP + sessions, endpoint table); rule "all backend calls go through `api.js` fetch helpers to same-origin `/api/*`" (replaces "No HTTP, no fetch()"); domain rules adapted (output downloaded, batch = uploaded decks, copy/archive zips); run commands (`go run .` → `http://localhost:8080`, `docker build/run`). All other upstream coding rules (stdlib-first, no CGo, comment all Go, state in `state.js`) carried over.
- **`README.md`**, **`TESTING.md`** (manual gate: download, open in PowerPoint on Windows 11, zero repair prompts).

---

## Critical files (web repo)

New: `main.go`, `session.go`, `webjobs.go`, `handlers.go`, `guards.go`, `*_test.go` for each, `UPSTREAM.md`,
`scripts/engine-sync.sh`, `scripts/engine-check.sh`, `Dockerfile`, `.dockerignore`, `.github/workflows/{ci,deploy}.yml`,
`docs/{DEPLOY,WEB_MIGRATION_PLAN}.md`, `CLAUDE.md`, `README.md`, `TESTING.md`, `go.mod`/`go.sum`.
Adapted from upstream: `static/index.html`, `static/js/{api,state,analyze,compress,batch,report,options}.js`.
Verbatim from upstream: the 10 engine files and 7 test files listed above, all CSS, remaining JS modules.
Upstream `pptx-compressor`: **no change at all**.

## Verification

1. `go vet ./... && gofmt -l . && go test ./...`: copied upstream tests plus new web tests green; `scripts/engine-check.sh` passes.
2. `git -C <upstream> status` clean and no new branches or commits there after the session.
3. Local container: `docker build -t pptxc .`, `docker run -p 8080:8080 pptxc`, browser at `http://localhost:8080`: single-file flow (all three tabs, previews, overrides, presets, video compression with ffmpeg), folder flow (scan, subfolders on/off, copy and archive zips), cancel mid-run. Playwright screenshots compared with the desktop UI: only the listed differences.
4. PowerPoint gate on Windows 11 with downloaded outputs: zero repair prompts.
5. Azure, once the platform team's Web App exists: push a `v*` tag, workflow deploys, `/healthz` 200, browser flow with a 200 MB+ deck to check uploads against App Service's ~230 s front-end request timeout (if it fails, chunked upload as follow-up).

## Risks

- **R1: Engine drift.** Mitigated by verbatim copies, recorded SHA, hash check in CI and the sync script.
- **R2: In-memory sessions** pin the app to one instance; a restart drops in-flight jobs (users re-upload).
- **R3: Memory**: decks and decoded images live in RAM; controlled by upload caps and `MAX_CONCURRENT_JOBS`; plan size is the platform team's call.
- **R4: Large uploads** vs the front-end timeout (verification step 5).