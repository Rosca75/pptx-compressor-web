// analyze.js — File selection + upload + read-only analysis flow.
//
// Wires the "Open…" and "Analyze" buttons in the top bar. Open… opens the
// browser's file picker (a hidden <input type="file">); the path box shows
// the file NAME (browsers never reveal the full local path). Selecting a
// file reveals and enables Analyze (Analyze/Compress are hidden until then).
// Analyze uploads the deck once (with a progress bar), then asks the server
// to analyse the uploaded copy; Compress later reuses that copy. A successful
// analysis populates state.analysis and enables Compress. All server calls go
// through api.js.

import { state } from './state.js';
import { apiUploadPptx, apiAnalyzePptx } from './api.js';
import { showToast, showUploadProgress } from './components.js';
import { setOptionsEnabled, syncConfigSections, updateVideoOptions } from './options.js';
import { clearSelection } from './table.js';
import { clearVideoSelection } from './videos.js';
import { renderAnalysis } from './tabs.js';
import { isFolderMode, onFolderSelect, onFolderScan, syncActionButtons } from './batch.js';
import { formatBytes } from './helpers.js';

/** Wire up the file picker and Analyze button. Called once on init. */
export function initAnalyze() {
  const selectBtn = document.getElementById('select-btn');
  const analyzeBtn = document.getElementById('analyze-btn');
  const fileInput = document.getElementById('file-input');

  if (selectBtn) selectBtn.addEventListener('click', onSelectFile);
  if (analyzeBtn) analyzeBtn.addEventListener('click', onAnalyze);
  if (fileInput) fileInput.addEventListener('change', onFileChosen);
}

/** Open the browser's .pptx picker (Folder mode opens the folder picker). */
function onSelectFile() {
  // Folder mode uses the directory picker instead (handled by batch.js).
  if (isFolderMode()) return onFolderSelect();
  const input = document.getElementById('file-input');
  if (input) input.click();
}

/** Store the file chosen in the picker (nothing is uploaded yet). */
function onFileChosen(ev) {
  const input = ev.target;
  const file = input.files && input.files[0];
  input.value = ''; // so choosing the same file again fires "change" again
  if (!file) return; // user cancelled
  if (!/\.pptx$/i.test(file.name)) {
    showToast('Please choose a PowerPoint (.pptx) file', 'error');
    return;
  }
  state.pptxFile = file;
  state.pptxName = file.name;
  state.fileId = null; // uploaded on the next Analyze
  document.getElementById('pptx-path').value = file.name;
  document.getElementById('analyze-btn').disabled = false;
  // A new file invalidates any prior analysis.
  // Everything tied to the previous file is reset so nothing carries over
  // to this one (see resetForNewFile).
  resetForNewFile();
  // A file is now selected: reveal Analyze/Compress (hidden until now).
  syncActionButtons();
}

/**
 * Upload state.pptxFile to the server (showing progress in the top bar) and
 * remember its fileId. Also used by compress.js when the server says its
 * copy is gone (session expired, server restarted).
 * @returns {Promise<string>} the new fileId.
 */
export async function uploadSelectedFile() {
  const file = state.pptxFile;
  if (!file) throw new Error('No file selected');
  setUploadingUI(true);
  try {
    const label = 'Uploading ' + file.name + '…';
    showUploadProgress(label, 0, '0%');
    const { promise, abort } = apiUploadPptx(file, (loaded, total) => {
      const pct = total ? (loaded / total) * 100 : 0;
      showUploadProgress(label, pct, formatBytes(loaded) + ' / ' + formatBytes(total));
    });
    state.uploadAbort = abort;
    const up = await promise;
    state.fileId = up.fileId;
    return up.fileId;
  } finally {
    setUploadingUI(false);
  }
}

/** Run analysis on the selected file and render the table. */
async function onAnalyze() {
  // Folder mode scans the directory instead (handled by batch.js).
  if (isFolderMode()) return onFolderScan();
  if (!state.pptxFile || state.uploading) return;
  try {
    // Upload once; later Analyze/Compress clicks reuse the uploaded copy.
    if (!state.fileId) await uploadSelectedFile();
    let result;
    try {
      result = await analyzeWithIndicator(state.fileId);
    } catch (e) {
      // The server lost its copy (idle session expired): upload again once.
      if (!e || e.code !== 'upload_missing') throw e;
      await uploadSelectedFile();
      result = await analyzeWithIndicator(state.fileId);
    }
    if (result && result.error) {
      showToast(result.error, 'error');
      resetForNewFile(); // don't leave a previous file's results on screen
      return;
    }
    state.analysis = result;
    setOptionsEnabled(true); // Options panel becomes usable after analysis.
    // Render the composition breakdown + Images/Videos/Fonts tabs. This runs
    // AFTER the blanket enable so per-category controls (video, fonts) can set
    // their own enabled state on top.
    renderAnalysis(result);
    document.getElementById('compress-btn').disabled = false;
  } catch (e) {
    if (e && e.code === 'aborted') {
      showToast('Upload cancelled', 'error');
    } else {
      showToast('Analysis failed: ' + e, 'error');
    }
    resetForNewFile();
  }
}

/** Call the analyze endpoint with Analyze disabled and a "Analyzing…" label. */
async function analyzeWithIndicator(fileId) {
  const btn = document.getElementById('analyze-btn');
  const label = document.getElementById('analyze-btn-label');
  if (btn) btn.disabled = true;
  if (label) label.textContent = 'Analyzing…';
  try {
    return await apiAnalyzePptx(fileId);
  } finally {
    if (btn) btn.disabled = !state.pptxFile;
    if (label) label.textContent = 'Analyze';
  }
}

/**
 * Toggle the top bar while an upload runs: progress bar + Cancel shown,
 * Open…/Analyze/Compress and the mode switch locked. Shared with batch.js.
 */
export function setUploadingUI(on) {
  state.uploading = on;
  state.running = on;
  if (!on) state.uploadAbort = null;
  syncActionButtons();
  document.getElementById('cancel-btn').style.display = on ? '' : 'none';
  document.getElementById('progress-section').style.display = on ? '' : 'none';
}

/**
 * Drop everything that belongs to the previously analysed file, so it can
 * never leak into the next one:
 *   - the analysis itself (Compress is disabled until the new file is analysed)
 *   - per-image overrides and ticked rows (part names repeat across decks, so
 *     an old "remove" could otherwise hit an unrelated image)
 *   - the video choices (their controls only show on the Videos tab, so a
 *     stale "Remove videos" would otherwise apply silently)
 *   - the previous analysis view / report card (the empty state comes back)
 * Called when a new file is chosen and when an analysis fails.
 */
function resetForNewFile() {
  state.analysis = null;
  state.overrides = {}; // per-image AND per-video choices
  state.options.removeFontTypefaces = []; // Fonts tab ticks (renderFonts redraws)
  clearSelection();
  clearVideoSelection();
  updateVideoOptions(null); // unticks Remove videos, sets compression to None
  document.getElementById('compress-btn').disabled = true;
  // Options become usable again after the next successful analysis.
  setOptionsEnabled(false);

  const show = (id, on) => {
    const el = document.getElementById(id);
    if (el) el.style.display = on ? '' : 'none';
  };
  show('analysis-view', false);
  show('report-card', false);
  show('empty-state', true);

  // Back to the no-analysis configuration sections.
  syncConfigSections();
}
