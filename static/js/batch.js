// batch.js — Folder (batch) mode: scan a folder and compress every .pptx in it.
//
// This module owns everything folder-related: the Single/Folder mode switch, the
// folder picker, the read-only scan + summary, and the batch run with its own
// progress polling and report. The single-file modules (analyze.js, compress.js)
// delegate here when state.mode === 'folder', so their own flows stay untouched.
//
// All Go calls go through api.js. All shared state lives in state.js.

import { state } from './state.js';
import {
  apiSelectFolder,
  apiScanFolder,
  apiStartBatchCompression,
  apiGetBatchProgress,
  apiCancelCompression,
  apiOpenOutputFolder,
} from './api.js';
import { showToast, showConfirm } from './components.js';
import { setOptionsEnabled, readOptions, updateVideoOptions, syncConfigSections } from './options.js';
import { formatBytes, formatSavings, escapeHtml } from './helpers.js';

const POLL_MS = 500;

/** Wire up the mode switch and recursive toggle. Called once on init. */
export function initBatch() {
  document.querySelectorAll('#mode-switch .mode-btn').forEach((btn) => {
    btn.addEventListener('click', () => setMode(btn.dataset.mode));
  });

  const rec = document.getElementById('opt-recursive');
  if (rec) {
    rec.addEventListener('change', () => {
      state.recursive = rec.checked;
      // Re-scan immediately so the summary reflects the new depth.
      if (state.folderPath) onFolderScan();
    });
  }

  setMode('single'); // establish the initial UI.
}

// ---------------------------------------------------------------------------
// Mode switching
// ---------------------------------------------------------------------------

/** Switch between 'single' and 'folder' mode and reconfigure the UI. */
function setMode(mode) {
  // Switching modes mid-run would reset the UI under a live job.
  if (state.running) return;
  state.mode = mode === 'folder' ? 'folder' : 'single';
  const folder = state.mode === 'folder';

  // Toggle the active button.
  document.querySelectorAll('#mode-switch .mode-btn').forEach((b) => {
    b.classList.toggle('active', b.dataset.mode === state.mode);
  });

  // Relabel the picker and primary action.
  const pathLabel = document.getElementById('path-label');
  const pathInput = document.getElementById('pptx-path');
  const analyzeLabel = document.getElementById('analyze-btn-label');
  if (pathLabel) pathLabel.textContent = folder ? 'Folder of PowerPoint files' : 'PowerPoint file';
  if (pathInput) {
    pathInput.value = '';
    pathInput.placeholder = folder ? 'Select a folder…' : 'Select a .pptx file…';
  }
  if (analyzeLabel) analyzeLabel.textContent = folder ? 'Scan' : 'Analyze';

  // Show batch-only controls.
  toggle('recursive-label', folder);
  toggle('output-archive-label', folder);

  // Reset selection + buttons for the new mode. With no selection in the new
  // mode, syncActionButtons() hides Analyze and Compress.
  state.pptxPath = null;
  state.folderPath = null;
  state.analysis = null;
  state.folderScan = null;
  document.getElementById('analyze-btn').disabled = true;
  document.getElementById('compress-btn').disabled = true;
  syncActionButtons();

  // Video settings only apply to an analysed single deck (Folder mode never
  // shows them), so clear any choice left over from a previous analysis.
  updateVideoOptions(null);
  // Per-image overrides belong to one analysed deck; a batch (or another
  // file) must never inherit them.
  state.overrides = {};
  // Same for the per-family font removals ticked in the Fonts tab: readOptions()
  // sends them with every run, so a family ticked for one deck would otherwise
  // be stripped from EVERY deck of a folder batch.
  state.options.removeFontTypefaces = [];

  // If archive was selected then we leave folder mode, fall back to a copy so a
  // single-file run never carries a folder-only output mode.
  if (!folder) {
    const archive = document.querySelector('input[name="opt-output-mode"][value="archive"]');
    if (archive && archive.checked) {
      const copy = document.querySelector('input[name="opt-output-mode"][value="copy"]');
      if (copy) copy.checked = true;
    }
  }

  // Swap the main-area views.
  toggle('empty-state', !folder);
  toggle('analysis-view', false);
  toggle('report-card', false);
  toggle('folder-view', folder);
  clearBatchUI();

  // Options are only meaningful once something has been analysed/scanned.
  setOptionsEnabled(false);
  // Show the configuration sections relevant to this mode.
  syncConfigSections();
}

/**
 * Whether the current mode has something selected: a .pptx in Single file
 * mode, a folder in Folder mode.
 */
export function hasSelection() {
  return state.mode === 'folder' ? !!state.folderPath : !!state.pptxPath;
}

/**
 * Show Analyze and Compress only once the current mode has a selection (they
 * are hidden, not just disabled, before that). During a run Compress stays
 * hidden because Cancel takes its place (state.running). Their enabled state
 * is managed separately by the analyze/scan flows.
 */
export function syncActionButtons() {
  const show = hasSelection();
  const analyzeBtn = document.getElementById('analyze-btn');
  const compressBtn = document.getElementById('compress-btn');
  if (analyzeBtn) analyzeBtn.style.display = show ? '' : 'none';
  if (compressBtn) compressBtn.style.display = show && !state.running ? '' : 'none';
  // The Single/Folder switch is locked while a run is in progress and
  // unlocked again when it ends (done, cancelled or error).
  document.querySelectorAll('#mode-switch .mode-btn').forEach((b) => { b.disabled = state.running; });
}

/** Small visibility helper. */
function toggle(id, show) {
  const el = document.getElementById(id);
  if (el) el.style.display = show ? '' : 'none';
}

// ---------------------------------------------------------------------------
// Folder selection + scan (delegated from analyze.js)
// ---------------------------------------------------------------------------

/** Open the native folder picker and store the chosen path. */
export async function onFolderSelect() {
  try {
    const path = await apiSelectFolder();
    if (!path) return; // cancelled
    state.folderPath = path;
    document.getElementById('pptx-path').value = path;
    document.getElementById('analyze-btn').disabled = false;
    document.getElementById('compress-btn').disabled = true;
    state.folderScan = null;
    state.overrides = {}; // never send per-image overrides with a batch
    state.options.removeFontTypefaces = []; // ...nor one deck's font removals
    syncActionButtons(); // a folder is now selected: reveal Analyze/Compress
    clearBatchUI();
  } catch (e) {
    showToast('Could not open folder: ' + e, 'error');
  }
}

/** Scan the selected folder and render the pre-run summary. */
export async function onFolderScan() {
  if (!state.folderPath) return;
  try {
    const scan = await apiScanFolder(state.folderPath, state.recursive);
    if (scan && scan.error) {
      showToast(scan.error, 'error');
      return;
    }
    state.folderScan = scan;
    renderScan(scan);
    setOptionsEnabled(true);
    // Compress is only enabled when there is at least one file to work on.
    document.getElementById('compress-btn').disabled = (scan.count || 0) === 0;
  } catch (e) {
    showToast('Scan failed: ' + e, 'error');
  }
}

/** Render the scan summary, over-limit warning and the file list. */
function renderScan(scan) {
  toggle('folder-view', true);
  toggle('batch-report-card', false);

  const summary = document.getElementById('folder-summary');
  if (summary) {
    const count = scan.count || 0;
    summary.innerHTML =
      '<span class="folder-count">' + count + ' PowerPoint file' + (count === 1 ? '' : 's') + '</span>' +
      '<span class="folder-total">' + formatBytes(scan.totalBytes) + ' total</span>' +
      (scan.recursive ? '<span class="folder-badge">including subfolders</span>' : '');
  }

  const warn = document.getElementById('folder-warning');
  if (warn) {
    if (scan.overLimit) {
      warn.innerHTML =
        '<i data-feather="alert-triangle"></i> Over ' + scan.limit +
        ' files: compressing them all may take a while.';
      warn.style.display = '';
    } else {
      warn.style.display = 'none';
    }
  }

  // File list.
  const table = document.getElementById('folder-table');
  const tbody = document.getElementById('folder-tbody');
  toggle('folder-result-head', false);
  if (tbody) {
    tbody.innerHTML = '';
    (scan.files || []).forEach((f) => {
      const tr = document.createElement('tr');
      tr.dataset.path = f.path;
      tr.innerHTML =
        '<td class="folder-path" title="' + escapeHtml(f.path) + '">' + escapeHtml(shortName(f.path, scan.folder)) + '</td>' +
        '<td class="num">' + formatBytes(f.bytes) + '</td>' +
        '<td class="folder-result" style="display:none"></td>';
      tbody.appendChild(tr);
    });
  }
  if (table) table.style.display = (scan.count || 0) > 0 ? '' : 'none';

  if (typeof feather !== 'undefined') feather.replace();
}

/** Path relative to the scanned folder, for a compact display name. */
function shortName(path, folder) {
  if (folder && path.startsWith(folder)) {
    let rel = path.slice(folder.length);
    rel = rel.replace(/^[\\/]+/, '');
    return rel || path;
  }
  return path;
}

// ---------------------------------------------------------------------------
// Batch run (delegated from compress.js)
// ---------------------------------------------------------------------------

/** Read the selected output mode radio ("copy" | "replace" | "archive"). */
function selectedOutputMode() {
  const r = document.querySelector('input[name="opt-output-mode"]:checked');
  return (r && r.value) || 'copy';
}

/** Start a batch run for the scanned folder with the current options. */
export function onBatchCompress() {
  if (!state.folderPath || !state.folderScan) return;
  const outputMode = selectedOutputMode();

  const req = {
    folder: state.folderPath,
    recursive: state.recursive,
    outputMode,
    options: readOptions(),
  };

  const count = state.folderScan.count || 0;
  const start = () => startBatchRun(req);

  // Replacing originals across many files has no undo — always confirm.
  if (outputMode === 'replace') {
    showConfirm(
      'This will overwrite ' + count + ' original file' + (count === 1 ? '' : 's') +
        ' with their compressed versions. Continue?',
      start
    );
    return;
  }
  // Also confirm for very large folders even in non-destructive modes.
  if (state.folderScan.overLimit) {
    showConfirm(
      'Compress all ' + count + ' files? This may take a while.',
      start
    );
    return;
  }
  start();
}

/** Kick off the background batch job and begin polling. */
async function startBatchRun(req) {
  try {
    prepareBatchRows();
    await apiStartBatchCompression(req);
    setRunningUI(true);
    startPolling();
  } catch (e) {
    showToast('Could not start batch: ' + e, 'error');
    setRunningUI(false);
  }
}

/** Show the Result column and reset each row to a "queued" state. */
function prepareBatchRows() {
  toggle('folder-result-head', true);
  toggle('batch-report-card', false);
  document.querySelectorAll('#folder-tbody tr').forEach((tr) => {
    const cell = tr.querySelector('.folder-result');
    if (cell) {
      cell.style.display = '';
      cell.textContent = '-';
      cell.className = 'folder-result';
    }
  });
}

/** Poll GetBatchProgress until the batch reaches a terminal state. */
function startPolling() {
  stopPolling();
  state.pollTimer = setInterval(async () => {
    try {
      const p = await apiGetBatchProgress();
      state.batchProgress = p;
      updateBatchProgressUI(p);
      updateRows(p);

      if (p.state === 'done' || p.state === 'cancelled' || p.state === 'error') {
        stopPolling();
        setRunningUI(false);
        if (p.state === 'done') renderBatchReport(p);
        else if (p.state === 'cancelled') showToast('Batch cancelled', 'error');
        else if (p.state === 'error') showToast('Batch failed: ' + (p.errors || []).join('; '), 'error');
      }
    } catch (e) {
      stopPolling();
      setRunningUI(false);
      showToast('Lost contact with backend: ' + e, 'error');
    }
  }, POLL_MS);
}

function stopPolling() {
  if (state.pollTimer) {
    clearInterval(state.pollTimer);
    state.pollTimer = null;
  }
}

/** Toggle the top-bar UI between running and idle (shared look with single). */
function setRunningUI(running) {
  state.running = running;
  syncActionButtons(); // hides Compress while running, restores it after
  document.getElementById('cancel-btn').style.display = running ? '' : 'none';
  document.getElementById('progress-section').style.display = running ? '' : 'none';
}

/** Drive the top-bar progress bar from batch progress (files done / total). */
function updateBatchProgressUI(p) {
  if (!p) return;
  const pct = p.totalCount > 0 ? Math.round((p.processedCount / p.totalCount) * 100) : 0;
  document.getElementById('progress-fill').style.width = pct + '%';

  const current = (p.currentFile || '').replace(/^.*[\\/]/, '');
  document.getElementById('progress-phase').textContent = current
    ? 'Compressing ' + current + '…'
    : 'Compressing files…';

  const saved = (p.bytesBefore || 0) - (p.bytesAfter || 0);
  const savedEl = document.getElementById('progress-saved');
  if (savedEl) savedEl.textContent = saved > 0 ? 'saved ' + formatBytes(saved) : '';

  document.getElementById('progress-counts').textContent =
    (p.processedCount || 0) + ' / ' + (p.totalCount || 0);
}

/** Fill each file row's Result cell from the batch results so far. */
function updateRows(p) {
  (p.results || []).forEach((r) => {
    const tr = document.querySelector('#folder-tbody tr[data-path="' + cssEscape(r.path) + '"]');
    if (!tr) return;
    const cell = tr.querySelector('.folder-result');
    if (!cell) return;
    if (r.state === 'done') {
      cell.className = 'folder-result ok';
      cell.textContent = formatBytes(r.afterBytes) + ' (' + formatSavings(r.beforeBytes, r.afterBytes) + ')';
    } else if (r.state === 'skipped') {
      cell.className = 'folder-result skip';
      cell.textContent = 'skipped';
    } else {
      cell.className = 'folder-result err';
      cell.textContent = 'error';
      if (r.error) cell.title = r.error;
    }
  });
}

/** Escape a value for use inside an attribute selector. */
function cssEscape(v) {
  return String(v).replace(/["\\]/g, '\\$&');
}

// ---------------------------------------------------------------------------
// Batch report
// ---------------------------------------------------------------------------

/** Render the final before/after batch summary card. */
function renderBatchReport(p) {
  const card = document.getElementById('batch-report-card');
  if (!card) return;

  const results = p.results || [];
  const done = results.filter((r) => r.state === 'done').length;
  const skipped = results.filter((r) => r.state === 'skipped').length;
  const failed = results.filter((r) => r.state === 'error').length;
  const before = p.bytesBefore || 0;
  const after = p.bytesAfter || 0;

  const modeLabel = {
    copy: 'copies written next to each original',
    replace: 'originals replaced',
    archive: 'all compressed files archived into one .zip',
  }[p.outputMode] || '';

  card.innerHTML =
    '<div class="report-head"><i data-feather="check-circle"></i> Batch complete</div>' +
    '<div class="report-headline">' +
      formatBytes(before) + ' → <strong>' + formatBytes(after) + '</strong>' +
      '<span class="report-savings">' + formatSavings(before, after) + '</span>' +
    '</div>' +
    '<div class="report-sub">' +
      done + ' compressed' +
      (skipped ? ' · ' + skipped + ' skipped' : '') +
      (failed ? ' · <span class="err">' + failed + ' failed</span>' : '') +
      (modeLabel ? ' · ' + modeLabel : '') +
    '</div>' +
    '<div class="report-actions">' +
      '<button class="btn btn-outline btn-sm" id="batch-open-output">' +
      '<i data-feather="folder"></i> ' +
      (p.outputMode === 'archive' ? 'Show archive' : 'Open folder') +
      '</button></div>';

  card.style.display = '';

  const openBtn = document.getElementById('batch-open-output');
  if (openBtn && p.outputPath) {
    openBtn.addEventListener('click', () => apiOpenOutputFolder(p.outputPath));
  }

  if (typeof feather !== 'undefined') feather.replace();
}

/** Clear all batch-specific UI (on mode switch or new selection). */
function clearBatchUI() {
  toggle('folder-summary', true);
  const summary = document.getElementById('folder-summary');
  if (summary) summary.innerHTML = '';
  toggle('folder-warning', false);
  toggle('folder-table', false);
  toggle('batch-report-card', false);
  const tbody = document.getElementById('folder-tbody');
  if (tbody) tbody.innerHTML = '';
}

/** Whether the app is currently in folder (batch) mode. */
export function isFolderMode() {
  return state.mode === 'folder';
}
