# PPTX Compressor (web edition)

A web app that shrinks PowerPoint (`.pptx`) files by intelligently
recompressing their embedded images, without touching your original file.

Open a `.pptx` in the browser, review an inventory of every image, video and
embedded font inside it with an estimated size saving, tune the options, and
download a new `<name>_compressed.pptx`. Folder mode does the same for every
deck in a folder and downloads one `.zip`.

This is the browser version of the desktop app
[`pptx-compressor`](https://github.com/Rosca75/pptx-compressor) (Wails). It
uses the same compression engine, copied verbatim (see [UPSTREAM.md](UPSTREAM.md)),
behind a small Go web server, and is hosted on Azure App Service as a Linux
container (see [docs/DEPLOY.md](docs/DEPLOY.md)).

![Analysis of a deck: file composition, the Images tab with thumbnails and proposed actions, and the Configuration panel](docs/screenshots/analysis-images.png)

---

## Screenshots

**Report after compression.** The result downloads automatically as
`<name>_compressed.pptx`; the Download button fetches it again.

![Compression report with before and after sizes per image and video](docs/screenshots/report.png)

**Videos tab.** Per-video Compress / Skip / Remove choices, with the size
estimate following the MP4 compression setting.

![Videos tab with the video compression settings open](docs/screenshots/analysis-videos.png)

**Folder mode.** Every deck of a folder (optionally with subfolders) is
compressed and downloaded as one `.zip`.

![Folder mode after a batch run, with per-file results and the batch report](docs/screenshots/folder.png)

---

## Why not just use PowerPoint's built-in compressor?

PowerPoint's **File → Compress Pictures** is a blunt instrument:

- **Fixed PPI resampling.** You pick a target PPI (96 / 150 / 220…), not an
  actual quality or pixel budget. It resamples to a print assumption, not to
  what the slide needs.
- **A mediocre encoder.** It re-saves as baseline JPEG with a fixed quality and
  no modern encoder tuning, leaving easy savings on the table.
- **No per-image control.** It is all-or-nothing (or "this picture only") with
  no way to see which images are actually heavy or to skip specific ones.
- **No transparency-aware decisions.** It won't notice that a large "transparent"
  PNG is actually fully opaque and would be far smaller as a JPEG, nor palette-
  quantize the PNGs that genuinely need transparency.

This tool analyses each image individually and applies the right treatment to
each one.

---

## Features

- **Media inventory**: every image under `ppt/media/` with its format, pixel
  dimensions, size, real transparency and where it is used, plus a
  "where are the bytes" breakdown (images / videos / fonts / other).
- **Estimated savings** before you commit, per image and in total.
- **Presets**: Light / Balanced / Aggressive, with fine-grained overrides.
- **Modern JPEG encoding** via [jpegli](https://github.com/gen2brain/jpegli) (CGo-free).
- **Transparency-aware format choices**: opaque PNGs to JPEG; palette-quantize
  PNGs that truly use transparency.
- **High-quality downscaling** (CatmullRom), optionally to each image's on-slide size.
- **Videos**: replace with a tiny placeholder, or recompress MP4 with ffmpeg.
- **Fonts**: strip the embedded font families you do not need.
- **Per-image and per-video overrides** (Compress / Skip / Remove).
- **Folder mode**: compress every deck of a folder (optionally with
  subfolders) and download one `.zip`.
- **Safe by design**: never enlarges an image and never modifies your file:
  the server works on an uploaded copy and you download the result.

## How the web edition differs from the desktop app

| Desktop | Web |
|---|---|
| Native file / folder dialogs | Browser file / folder pickers; the deck is uploaded |
| Result written next to the original; "Open folder" | Result downloaded automatically; "Download" button |
| "Replace the original file" option | Not available (the original is on your disk) |
| Folder mode writes copies / a zip into the folder | Folder mode downloads one zip (`_compressed` names, or original names for "archive") |

Uploaded files and results are kept on the server only for your session and
deleted after 30 minutes of inactivity.

---

## Run it

Prerequisites: **Go 1.25+** (required by the jpegli encoder). For MP4 video
compression, **ffmpeg** on `PATH` (optional locally; the container has it).

```bash
go run .
```

Then open <http://localhost:8080>.

With Docker:

```bash
docker build -t pptxc .
```

```bash
docker run --rm -p 8080:8080 pptxc
```

Then open <http://localhost:8080> (use `-e COOKIE_SECURE=false` if you browse
it from another machine over plain HTTP). Configuration is through
environment variables; see `main.go` or [docs/DEPLOY.md](docs/DEPLOY.md).

### Checks

```bash
go vet ./... && gofmt -l . && go test ./... && scripts/engine-check.sh
```

(`scripts/*.sh` need bash: on Windows use Git Bash.)

### Deploy

Push a `v*` tag; the **Deploy** workflow builds the image, pushes it to Azure
Container Registry and updates the App Service. See [docs/DEPLOY.md](docs/DEPLOY.md).

### Engine updates

Engine fixes are made in `pptx-compressor` first, then ported here:

```bash
scripts/engine-sync.sh ../pptx-compressor
```

See [UPSTREAM.md](UPSTREAM.md).

---

## Option reference

| Option | What it does |
|---|---|
| **Compression preset** | Light / Balanced / Aggressive; seeds defaults for the options below. |
| **JPEG quality** | Target quality (1–100) for JPEG re-encoding. |
| **Max longest edge (px)** | Downscales images whose longest edge exceeds this. `0` = no downscaling. |
| **Skip images under (KB)** | Ignores images smaller than this threshold. |
| **Convert opaque PNG → JPEG** | Re-encodes fully-opaque PNGs as JPEG (usually much smaller). |
| **Quantize transparent PNG** | Palette-quantizes PNGs that truly use transparency, keeping the alpha. |
| **Output WebP** | Emits WebP instead of JPEG/PNG. **Opt-in**: see compatibility below. |
| **Remove unused media parts** | Drops images no slide references. |
| **Fonts tab** | Tick the embedded font families to strip (viewers without them see a substitute). |
| **Per-image / per-video Compress, Skip, Remove** | Override the plan for a single image or video from its table. |
| **Output file** | "Create a new copy" downloads `<name>_compressed.pptx`; in Folder mode "Archive all into one .zip" keeps the original names inside the zip. |

### Preset defaults

Presets seed the sliders and format toggles; any control you touch afterwards
overrides the preset.

| Preset | JPEG quality | Max longest edge | Opaque PNG → JPEG | Quantize transparent PNG |
|---|---|---|---|---|
| **Light** | 90 | 2560 px | off | off |
| **Balanced** (default) | 82 | 1920 px | on | off |
| **Aggressive** | 72 | 1440 px | on | on |

---

## Compatibility note on WebP

WebP output is **off by default**. PowerPoint can only display WebP images on
**Microsoft 365 version 2402 (February 2024) and later**. Older Office
versions, and files shared with people on older builds, will show missing
images. Enable WebP only if you are certain every viewer is on a recent M365.

The default JPEG/PNG output opens in all supported versions of PowerPoint.

---

## License

MIT, see [LICENSE](LICENSE).
