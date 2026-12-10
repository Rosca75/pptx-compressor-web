# DEPLOY.md: Hosting requirements (for the platform team)

PPTX Compressor (web edition) runs as **one Linux container** on **Azure App
Service (Web App for Containers)**, with its image in **Azure Container
Registry (ACR)**. All Azure resources are created outside this repository; the
repository holds the `Dockerfile`, the deploy workflow
(`.github/workflows/deploy.yml`) and this document.

## 1. What the app is

- A Go HTTP server (standard library only) serving a static frontend and a
  JSON/upload API on port **8080**. Health probe: `GET /healthz` → `200 ok`.
- Users upload `.pptx` files, the server compresses their images (and, with
  ffmpeg, MP4 videos) and the browser downloads the result.
- No database, no external calls at runtime. The browser loads the Inter font
  from Google Fonts and feather-icons from unpkg.com (as the desktop app does).
- No app-level authentication: the app relies on being hosted inside the
  firm's tenant. If it must be restricted to signed-in staff, enable App
  Service Authentication (Easy Auth, Microsoft Entra ID) on the Web App; no
  code change is needed.
- **State is in memory and on local disk** (per-browser sessions, uploads and
  results in `/tmp/pptxc`, deleted after 30 idle minutes). Consequences:
  - run **exactly one instance** (no scale-out; scale **up** instead);
  - **ARR affinity on** (harmless with one instance, required if a second
    instance is ever added during a slot swap);
  - a restart or redeploy drops in-flight jobs; users upload again.

## 2. Azure resources to create

| Resource | Settings |
|---|---|
| **Azure Container Registry** | Basic SKU is enough. Admin user **disabled**. |
| **App Service plan** | Linux. Premium v3 recommended (P1v3: 2 vCPU / 8 GB; P2v3 for many concurrent users or 300 MB+ decks). |
| **Web App for Containers** | Linux, Docker single container, image `<acr>.azurecr.io/pptx-compressor-web:latest` (the workflow sets the exact tag). |
| **Managed identity** on the Web App | System-assigned; role **AcrPull** on the registry. Set `acrUseManagedIdentityCreds = true` (Deployment Center → Registry settings → "Managed identity"). |
| **Identity for GitHub Actions** | An Entra app registration (or user-assigned managed identity) with a **federated credential** for GitHub OIDC (see section 5). Roles: **AcrPush** on the registry, **Website Contributor** on the Web App (and **Reader** on its resource group for the smoke test's `az webapp show`). |

### Web App configuration

| Setting | Value | Why |
|---|---|---|
| `WEBSITES_PORT` | `8080` | The container listens on 8080. |
| `WEBSITES_ENABLE_APP_SERVICE_STORAGE` | `false` | Uploads live on the container's local disk, never on the shared `/home` mount. |
| Always On | **On** | Keeps sessions alive between requests. |
| Health check path | `/healthz` | App Service probe. |
| ARR affinity | **On** | See section 1. |
| HTTPS Only | **On** | The session cookie is `Secure`. |
| Minimum TLS | 1.2 | |
| Scale-out | **1 instance** | In-memory sessions. |
| FTP / SCM basic auth | Off | Not used. |

### Optional app settings (all have defaults)

| Variable | Default | Meaning |
|---|---|---|
| `MAX_UPLOAD_MB` | `500` | Largest accepted `.pptx`. |
| `MAX_UNCOMPRESSED_MB` | `2048` | Largest deck once unpacked in RAM (zip-bomb guard). |
| `MAX_ZIP_ENTRIES` | `20000` | Most parts in one deck. |
| `MAX_IMAGE_MPX` | `150` | Largest single image, in megapixels (decoding a 150 MP image needs about 600 MB of RAM). |
| `MAX_BATCH_FILES` | `500` | Most decks in one folder run. |
| `MAX_CONCURRENT_JOBS` | `2` | Analyses/compressions running at once; others wait ("queued"). |
| `SESSION_TTL_MIN` | `30` | Idle minutes before a session and its files are deleted. |
| `WORK_DIR` | `/tmp/pptxc` | Where uploads and results are stored. |
| `COOKIE_SECURE` | `true` | Set `false` only for plain-HTTP local testing. |

## 3. Sizing

- **Memory**: a deck is held fully in RAM while it is analysed or compressed,
  plus the decoded images being re-encoded. Plan roughly **2–3× the largest
  deck per concurrent job**, plus about 200 MB for the process. With the
  defaults (2 jobs, 500 MB decks) that is up to ~3.5 GB: P1v3 (8 GB) fits.
  Lower `MAX_CONCURRENT_JOBS` or `MAX_UPLOAD_MB` on smaller plans. Nothing
  stays in RAM between requests: an analysed deck is released once the
  analysis is returned, and thumbnails (at most 4 decoded at a time) are read
  from the uploaded file on disk.
- **Disk**: each session stores its uploads and its results under
  `/tmp/pptxc` (local container storage, not `/home`). A folder run stores the
  whole folder plus the result zip. Check the plan's local disk quota against
  `MAX_UPLOAD_MB × MAX_BATCH_FILES` for the expected usage, or lower
  `MAX_BATCH_FILES`.
- **CPU**: image re-encoding uses every core of the instance for one job.
- **Image size**: ~800 MB (ffmpeg and its libraries); the first pull after a
  new plan takes a minute.

## 4. Request limits to be aware of

- App Service's front end ends a request after **~230 seconds**. An upload
  must finish within that time: 500 MB needs ≥ ~20 Mbit/s from the user. If
  large uploads time out in practice, chunked uploads are the follow-up
  (verification step 5 of `docs/WEB_MIGRATION_PLAN.md`).
- Compression itself runs in the background and is polled, so long jobs are
  not affected by that limit.

## 5. GitHub Actions setup (OIDC, no stored secret)

1. Federated credential on the identity from section 2:
   - Issuer `https://token.actions.githubusercontent.com`
   - Subject `repo:Rosca75/pptx-compressor-web:environment:production`
     (the deploy job runs in the GitHub environment `production`)
   - Audience `api://AzureADTokenExchange`
2. Repository **secrets**: `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`,
   `AZURE_SUBSCRIPTION_ID` (identifiers, not passwords).
3. Repository **variables**: `ACR_NAME` (registry name without
   `.azurecr.io`), `WEBAPP_NAME`, `RESOURCE_GROUP`, optionally `IMAGE_NAME`
   (default `pptx-compressor-web`).
4. Optionally add required reviewers on the `production` environment.

## 6. First deployment

1. Create the resources and settings above.
2. Push a version tag from `main`:
   ```bash
   git tag v1.0.0
   ```
   ```bash
   git push origin v1.0.0
   ```
3. The **Deploy** workflow builds the image (running the test suite), pushes
   `:<tag>` and `:latest` to ACR, points the Web App at `:<tag>` and waits for
   `/healthz`.
4. Open `https://<webapp>.azurewebsites.net`, compress a 200 MB+ deck, and
   open the downloaded file in PowerPoint (no repair prompt).

## 7. Rollback

Actions → **Deploy** → **Run workflow** → in "Use workflow from" pick the
previous tag (e.g. `v1.0.0`). The image for that tag is rebuilt from the
tagged source and deployed. (Faster alternative: in the Portal's Deployment
Center, set the image tag back to the previous `vX.Y.Z`; it is still in ACR.)

## 8. Operations

- Logs: the app logs to stdout (App Service → Log stream / Container logs).
  Session ids are never logged.
- Restart: safe at any time; users with a job in progress upload again.
- Updates: every `v*` tag deploys. Keep ACR retention for old tags so
  Deployment Center rollbacks remain possible.
