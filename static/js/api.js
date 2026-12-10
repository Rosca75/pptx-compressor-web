// api.js — HTTP wrappers for every backend endpoint (web edition).
//
// This is the ONLY file that talks to the server. All other modules import
// from here — never call fetch() or XMLHttpRequest directly elsewhere.
//
// Upstream (desktop) wrapped window.go.main.App.* Wails bindings; the web
// edition calls same-origin /api/* endpoints instead. Function names are kept
// where the call still exists, and the JSON returned has exactly the fields
// the Wails bindings returned (the server reuses the upstream Go types).
// The browser sends the session cookie automatically (credentials:
// 'same-origin'), which is how the server knows whose files are whose.

/**
 * Error thrown for a non-2xx answer. toString() is the server's message so
 * existing `showToast('... failed: ' + e)` calls read naturally.
 */
export class ApiError extends Error {
  constructor(message, status, code, data) {
    super(message);
    this.status = status;   // HTTP status
    this.code = code || ''; // server's machine-readable reason, e.g. "upload_missing"
    this.data = data || {}; // full JSON body (e.g. { missing: [...] })
  }
  toString() {
    return this.message;
  }
}

/** Build an ApiError from a response status and its (maybe JSON) body text. */
function errorFrom(status, text) {
  let data = {};
  try { data = JSON.parse(text); } catch (_) { /* not JSON */ }
  const msg = data.error || (status === 413 ? 'The file is too large' : 'Server error (' + status + ')');
  return new ApiError(msg, status, data.code, data);
}

/** fetch() a JSON endpoint. body (if any) is sent as JSON. */
async function request(method, path, body) {
  const init = {
    method,
    credentials: 'same-origin',
    headers: { Accept: 'application/json' },
  };
  if (body !== undefined) {
    init.headers['Content-Type'] = 'application/json';
    init.body = JSON.stringify(body);
  }
  let resp;
  try {
    resp = await fetch(path, init);
  } catch (e) {
    throw new ApiError('Cannot reach the server', 0, 'network');
  }
  const text = await resp.text();
  if (!resp.ok) throw errorFrom(resp.status, text);
  return text ? JSON.parse(text) : null;
}

/**
 * Upload one file as multipart field "file" with upload progress.
 * Uses XMLHttpRequest because fetch() cannot report upload progress.
 * @returns {{promise: Promise<Object>, abort: Function}}
 */
function uploadFile(url, file, onProgress) {
  const xhr = new XMLHttpRequest();
  const promise = new Promise((resolve, reject) => {
    xhr.open('POST', url);
    xhr.withCredentials = true;
    xhr.responseType = 'text';
    if (onProgress) {
      xhr.upload.onprogress = (ev) => {
        if (ev.lengthComputable) onProgress(ev.loaded, ev.total);
      };
    }
    xhr.onload = () => {
      if (xhr.status >= 200 && xhr.status < 300) {
        try { resolve(JSON.parse(xhr.responseText)); } catch (e) { reject(errorFrom(xhr.status, '')); }
      } else {
        reject(errorFrom(xhr.status, xhr.responseText));
      }
    };
    xhr.onerror = () => reject(new ApiError('Upload failed: cannot reach the server', 0, 'network'));
    xhr.onabort = () => reject(new ApiError('Upload cancelled', 0, 'aborted'));
    const form = new FormData();
    form.append('file', file, file.name);
    xhr.send(form);
  });
  return { promise, abort: () => xhr.abort() };
}

/** Start a browser download of a same-origin URL (the cookie is sent). */
function download(url) {
  const a = document.createElement('a');
  a.href = url;
  a.download = ''; // the server's Content-Disposition names the file
  a.style.display = 'none';
  document.body.appendChild(a);
  a.click();
  a.remove();
}

// ---------------------------------------------------------------------------
// Single file
// ---------------------------------------------------------------------------

/**
 * Upload the chosen .pptx (replaces the session's previous one).
 * POST /api/upload (multipart)
 * @param {File} file
 * @param {(loaded:number,total:number)=>void} [onProgress]
 * @returns {{promise: Promise<{fileId:string,name:string,bytes:number}>, abort: Function}}
 */
export function apiUploadPptx(file, onProgress) {
  return uploadFile('/api/upload', file, onProgress);
}

/**
 * Inventory the media parts of the uploaded .pptx (read-only).
 * POST /api/analyze {fileId} -> AnalysisResult { path (display name), media[],
 *   fonts[], fileBytes, totalBytes, estimatedBytes, imageBytes, videoBytes,
 *   fontBytes, otherBytes, videoCount, ffmpegAvailable, warnings[], error }.
 */
export function apiAnalyzePptx(fileId) {
  return request('POST', '/api/analyze', { fileId: fileId || '' });
}

/**
 * Start a background compression run. Returns immediately; poll
 * apiGetProgress() for status.
 * POST /api/compress/start {fileId, options}
 * @returns {Promise<Object>} { status, message }.
 */
export function apiStartCompression(req) {
  return request('POST', '/api/compress/start', req);
}

/**
 * Poll the current compression job status.
 * GET /api/compress/progress -> ProgressResult { state ("queued" while
 *   waiting for a server slot), processedCount, totalCount, currentFile,
 *   bytesBefore, bytesAfter, outputPath (file name), results[], errors[] }.
 */
export function apiGetProgress() {
  return request('GET', '/api/compress/progress');
}

/**
 * Cancel the running job (single or batch).
 * POST /api/cancel -> { status }.
 */
export function apiCancelCompression() {
  return request('POST', '/api/cancel', {});
}

/**
 * Fetch a base64 thumbnail of a single media part.
 * Usage: img.src = "data:image/jpeg;base64," + await apiGetImagePreview(name);
 * GET /api/preview?part=… -> base64 string, or "" if unavailable.
 */
export function apiGetImagePreview(partName) {
  return request('GET', '/api/preview?part=' + encodeURIComponent(partName || ''));
}

/** Download the compressed deck (<name>_compressed.pptx). */
export function apiDownloadResult() {
  download('/api/compress/download');
}

// ---------------------------------------------------------------------------
// Folder (batch) mode
// ---------------------------------------------------------------------------

/**
 * Read-only preview of the decks in the chosen folder. Only names and sizes
 * are sent; the server filters them with the desktop app's rules.
 * POST /api/folder/scan {folder, recursive, files:[{path, bytes}]}
 * @returns {Promise<Object>} FolderScanResult { folder, recursive, files[]
 *   (folder-relative paths), count, totalBytes, overLimit, limit, error }.
 */
export function apiScanFolder(folder, recursive, files) {
  return request('POST', '/api/folder/scan', { folder: folder || '', recursive: !!recursive, files: files || [] });
}

/**
 * Upload one deck of the folder.
 * POST /api/folder/upload?path=<relative path> (multipart)
 * @returns {{promise: Promise<{path:string,bytes:number}>, abort: Function}}
 */
export function apiUploadBatchFile(file, relPath, onProgress) {
  return uploadFile('/api/folder/upload?path=' + encodeURIComponent(relPath), file, onProgress);
}

/**
 * Start a background batch run over the uploaded decks.
 * POST /api/folder/start {recursive, outputMode ("copy"|"archive"), options, files[]}
 * A 409 with code "upload_missing" lists decks to upload again (data.missing).
 * @returns {Promise<Object>} { status, message }.
 */
export function apiStartBatchCompression(req) {
  return request('POST', '/api/folder/start', req);
}

/**
 * Poll the current batch job status.
 * GET /api/folder/progress -> BatchProgressResult { state, processedCount,
 *   totalCount, currentFile, bytesBefore, bytesAfter, outputMode,
 *   outputPath (zip name), results[], errors[] }.
 */
export function apiGetBatchProgress() {
  return request('GET', '/api/folder/progress');
}

/** Download the batch result .zip. */
export function apiDownloadBatch() {
  download('/api/folder/download');
}
