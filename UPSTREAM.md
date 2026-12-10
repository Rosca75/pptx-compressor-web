# UPSTREAM.md: relationship with the desktop repository

This repository is the **web edition** of PPTX Compressor. Its compression
engine is copied from the desktop repository **`Rosca75/pptx-compressor`**
(Wails v2 app), which keeps being maintained. The desktop repo is a
**read-only source** for this one: nothing in this repository's tooling ever
commits, pushes, branches or opens pull requests there.

Upstream SHA: `1a97cb2ef43a3ef52ea02f7625e2bd0860483faf`

## How files were copied

Every copied file was written with `git -C <upstream> show <sha>:<path>`, so its
bytes (line endings included) are exactly upstream's.

| Category | Files | Rule |
|---|---|---|
| **Verbatim engine** | `pptx.go`, `analyzer.go`, `codec.go`, `compressor.go`, `batch.go`, `resize.go`, `types.go`, `video.go`, `video_windows.go`, `video_other.go` | Never edited here. Hash-checked in CI. |
| **Verbatim engine tests** | `pptx_test.go`, `codec_test.go`, `decision_test.go`, `compressor_test.go`, `batch_test.go`, `video_test.go`, `display_test.go` | Never edited here. Hash-checked in CI. Must stay green. |
| **Frontend, copied then adapted** | `static/**` | CSS and most JS modules untouched; `index.html`, `api.js`, `state.js`, `analyze.js`, `compress.js`, `batch.js`, `report.js`, `options.js`, `components.js` adapted for upload/download (`favicon.png` added). |
| **Copied, then rewritten** | `CLAUDE.md`, `README.md`, `TESTING.md`, `.gitignore` | Web-specific content. |
| **Copied unchanged** | `.gitattributes`, `LICENSE`, `go.sum` (then tidied) | |
| **Renamed** | `build/appicon.png` → `static/favicon.png` | |
| **Not copied** | `main.go`, `app.go`, `wails.json`, `build/`, `.github/workflows/release.yml` | Wails-only. |

## Hand-ported logic

`app.go` imports Wails, so its method bodies are reproduced (not copied) in web
files. When upstream changes one of these, port it by hand:

| Upstream (`app.go`) | Web repo |
|---|---|
| `AnalyzePptx` | `analysis.go` → `analyzePackage` (used by `Session.Analyze` and the `App` shim in `compat.go`) |
| `GetImagePreview` | `analysis.go` → `previewFromFile` (reads the one part from the uploaded file; no in-memory cache) |
| `StartCompression` / `GetProgress` / `CancelCompression` | `session.go` + `webjobs.go` (`runSingleJob`) |
| `StartBatchCompression` / `GetBatchProgress` | `session.go` + `webjobs.go` (`runBatchJob`) |
| `ScanFolder` | `handlers.go` (`handleFolderScan`, filters with upstream `isBatchCandidate`) |
| `runCompression` / `runBatchCompression` (`compressor.go` / `batch.go`) | Stay in the verbatim copy; `webjobs.go` mirrors their loops without globals |

`compat.go` defines a state-less `App` with only `AnalyzePptx`, because the
verbatim `compressor_test.go` calls `(&App{}).AnalyzePptx(path)`.

## Porting procedure

1. Update the upstream checkout (read-only use): `git -C ../pptx-compressor fetch origin main`.
2. Run `scripts/engine-sync.sh ../pptx-compressor [sha]`. It applies the upstream
   diff of the verbatim files, rewrites the SHA and hash block below, and lists
   the changes in `app.go`, `main.go`, `go.mod` and `static/` that need a hand port.
3. Hand-port those changes (see the table above); for `static/`, diff the
   upstream files against the adapted ones and keep the web-only edits.
4. `go vet ./... && gofmt -l . && go test ./... && scripts/engine-check.sh`.
5. Commit as "Sync engine with pptx-compressor@<short-sha>".

Never fix an engine bug here first: fix it upstream, then sync.

## Verbatim file hashes (SHA-256)

`scripts/engine-check.sh` compares these with the files on disk (CI runs it).
The list of files is `scripts/engine-files.txt`.

<!-- engine-hashes:begin -->
```text
1c0e90e178d3b2985fd6fedbe032e4193d091241ab217ce5271167ade53289dd  pptx.go
d8890a60907051ace2551d7c92411d3a5a436ea9eca84a56919d491648936d6c  analyzer.go
b29d20cd1a2bec3587ebc6716dcf3e11dc2339f018ca151bbc09647aa2fe96a1  codec.go
049809fbfec1e720b2482f447090552f03a11631e932c40b3181e7136c88131d  compressor.go
5eebf0b2f0ed06f9897b7d811668d23c446870382a5e978d38e56db0e9513166  batch.go
d5351730eaff4f555f218a3d1620a2e0c9ea775dcc0bf035b352d415b58a6b6a  resize.go
61910cd274f53fce9d7e1d43ba217f687ef108d983aaecb1214d58ba67b3e320  types.go
1df3eddcf881c7bbcde050ea4fae7b1f7d79166938359d68b63ebf38fe958cf7  video.go
1bd783a30a9045563b706d142c34d63d688f43a9f3ec6dc5a3c26035657a206b  video_windows.go
228bc74e780cab772e024dea41018221dd2cfb4be959f1d496fdd2fbde741525  video_other.go
1377ac40b651b089e03bfc0d3c215b29950e7158f430e85a6575da117253a822  pptx_test.go
902f8533409347fc621d8ed72f49dedbef10b4ac5ce4773d15f96e03fa9717ab  codec_test.go
c2b12541902ccaa9a1c9862579aabd90ef67acb8211ffe0ac4342a9129b70c40  decision_test.go
cfcd2c5573a99a44ee0ab82606b918cdab2f46c69d56be192ba161b9a2d2814d  compressor_test.go
8b9fcfe1a1a8ff7883d4c5dbe774e1f589def268a2dcc49e1d13409701760f49  batch_test.go
6db46633bb20ab72c5bc0216531667d626678bee20b5cee8497aa749a3f78c71  video_test.go
d36ca1bad62a182eec7ebb0d75c9bcbc0d53bff3b7e496f138516f73ccdd2e72  display_test.go
```
<!-- engine-hashes:end -->
