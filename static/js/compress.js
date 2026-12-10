// compress.js — Compression run + progress polling (StartX / GetProgress / Cancel).
//
// Wires the Compress and Cancel buttons. Compress builds a CompressionRequest
// from the uploaded file + options, calls StartCompression, then polls
// GetProgress every 500ms until the job reaches a terminal state. When the
// run is done the report is shown and the result downloads automatically
// (the report also has a Download button). While the server is busy with
// other users' jobs the run reports "queued" and the bar waits at 0%.

import { state } from './state.js';
import { apiStartCompression, apiGetProgress, apiCancelCompression, apiDownloadResult } from './api.js';
import { readOptions } from './options.js';
import { showToast } from './components.js';
import { renderReport } from './report.js';
import { formatBytes } from './helpers.js';
import { isFolderMode, onBatchCompress, syncActionButtons } from './batch.js';
import { uploadSelectedFile } from './analyze.js';

const POLL_MS = 500;

/** Wire up the Compress and Cancel buttons. Called once on init. */
export function initCompress() {
  const compressBtn = document.getElementById('compress-btn');
  const cancelBtn = document.getElementById('cancel-btn');

  if (compressBtn) compressBtn.addEventListener('click', onCompress);
  if (cancelBtn) cancelBtn.addEventListener('click', onCancel);
}

/** Start a compression run for the selected file with the current options. */
async function onCompress() {
  // Folder mode runs a batch instead (handled by batch.js).
  if (isFolderMode()) return onBatchCompress();
  if (!state.pptxFile) return;
  startRun(readOptions());
}

/**
 * Kick off the background job and begin polling for progress. The deck was
 * uploaded by Analyze; if the server no longer has it (idle session expired,
 * server restarted) it is uploaded again once and the start retried.
 */
async function startRun(options) {
  try {
    if (!state.fileId) await uploadSelectedFile();
    try {
      await apiStartCompression({ fileId: state.fileId, options });
    } catch (e) {
      if (!e || e.code !== 'upload_missing') throw e;
      await uploadSelectedFile();
      await apiStartCompression({ fileId: state.fileId, options });
    }
    setRunningUI(true);
    startPolling();
  } catch (e) {
    if (e && e.code === 'aborted') showToast('Upload cancelled', 'error');
    else showToast('Could not start compression: ' + e, 'error');
    setRunningUI(false);
  }
}

/** Ask the backend to cancel the running job (or abort an upload). */
async function onCancel() {
  // An upload in progress (single or folder mode) is aborted in the browser.
  if (state.uploadAbort) {
    state.uploadAbort();
    return;
  }
  try {
    await apiCancelCompression();
  } catch (e) {
    showToast('Cancel failed: ' + e, 'error');
  }
}

/** Poll GetProgress until the job reaches a terminal state. */
function startPolling() {
  stopPolling();
  // setInterval does not wait for the previous poll: when a request takes
  // longer than POLL_MS, two polls can both see "done". Each poll checks that
  // its timer is still the live one after the await, so the report and the
  // automatic download happen once.
  const timer = setInterval(async () => {
    try {
      const p = await apiGetProgress();
      if (state.pollTimer !== timer) return; // a newer poll already finished the run
      state.progress = p;
      updateProgressUI(p);

      // Terminal states end the poll loop.
      // "idle" while a run is being watched means the server lost the
      // session (restart or expiry): stop instead of polling forever.
      if (p.state === 'idle') {
        stopPolling();
        setRunningUI(false);
        showToast('Compression stopped: the server restarted or the session expired. Please try again.', 'error');
        return;
      }
      if (p.state === 'done' || p.state === 'cancelled' || p.state === 'error') {
        stopPolling();
        setRunningUI(false);
        if (p.state === 'done') {
          renderReport(p);
          apiDownloadResult(); // auto-download; the report has a Download button too
        }
        else if (p.state === 'cancelled') showToast('Compression cancelled', 'error');
        else if (p.state === 'error') showToast('Compression failed', 'error');
      }
    } catch (e) {
      if (state.pollTimer !== timer) return;
      stopPolling();
      setRunningUI(false);
      showToast('Lost contact with backend: ' + e, 'error');
    }
  }, POLL_MS);
  state.pollTimer = timer;
}

/** Stop the polling interval if active. */
function stopPolling() {
  if (state.pollTimer) {
    clearInterval(state.pollTimer);
    state.pollTimer = null;
  }
}

/** Toggle the top-bar UI between running and idle. */
function setRunningUI(running) {
  state.running = running;
  syncActionButtons(); // hides Compress while running, restores it after
  document.getElementById('cancel-btn').style.display = running ? '' : 'none';
  document.getElementById('progress-section').style.display = running ? '' : 'none';
}

/** Push the latest progress values into the progress bar. */
function updateProgressUI(p) {
  if (!p) return;
  const pct = p.totalCount > 0 ? Math.round((p.processedCount / p.totalCount) * 100) : 0;
  document.getElementById('progress-fill').style.width = pct + '%';

  // Show the current file (trimmed of the ppt/media/ prefix) being processed.
  // "queued": the server is busy with other users' jobs; this one waits.
  const current = (p.currentFile || '').replace(/^ppt\/media\//, '');
  document.getElementById('progress-phase').textContent = p.state === 'queued'
    ? 'Waiting for the server…'
    : current ? 'Compressing ' + current + '…' : 'Compressing…';

  // Running bytes saved so far (before − after over processed parts).
  const saved = (p.bytesBefore || 0) - (p.bytesAfter || 0);
  const savedEl = document.getElementById('progress-saved');
  if (savedEl) savedEl.textContent = saved > 0 ? 'saved ' + formatBytes(saved) : '';

  document.getElementById('progress-counts').textContent =
    (p.processedCount || 0) + ' / ' + (p.totalCount || 0);
}
