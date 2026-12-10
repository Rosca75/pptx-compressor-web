// analyze.js — File selection + read-only analysis flow.
//
// Wires the "Open…" and "Analyze" buttons in the top bar. Selecting a file
// reveals and enables Analyze (Analyze/Compress are hidden until then); a
// successful analysis populates state.analysis and enables
// Compress. All Go calls go through api.js.

import { state } from './state.js';
import { apiSelectPptxFile, apiAnalyzePptx } from './api.js';
import { showToast } from './components.js';
import { setOptionsEnabled, syncConfigSections, updateVideoOptions } from './options.js';
import { clearSelection } from './table.js';
import { clearVideoSelection } from './videos.js';
import { renderAnalysis } from './tabs.js';
import { isFolderMode, onFolderSelect, onFolderScan, syncActionButtons } from './batch.js';

/** Wire up the file picker and Analyze button. Called once on init. */
export function initAnalyze() {
  const selectBtn = document.getElementById('select-btn');
  const analyzeBtn = document.getElementById('analyze-btn');

  if (selectBtn) selectBtn.addEventListener('click', onSelectFile);
  if (analyzeBtn) analyzeBtn.addEventListener('click', onAnalyze);
}

/** Open the native .pptx picker and store the chosen path. */
async function onSelectFile() {
  // Folder mode uses the directory picker instead (handled by batch.js).
  if (isFolderMode()) return onFolderSelect();
  try {
    const path = await apiSelectPptxFile();
    if (!path) return; // user cancelled
    state.pptxPath = path;
    document.getElementById('pptx-path').value = path;
    document.getElementById('analyze-btn').disabled = false;
    // A new file invalidates any prior analysis.
    // Everything tied to the previous file is reset so nothing carries over
    // to this one (see resetForNewFile).
    resetForNewFile();
    // A file is now selected: reveal Analyze/Compress (hidden until now).
    syncActionButtons();
  } catch (e) {
    showToast('Could not open file: ' + e, 'error');
  }
}

/** Run analysis on the selected file and render the table. */
async function onAnalyze() {
  // Folder mode scans the directory instead (handled by batch.js).
  if (isFolderMode()) return onFolderScan();
  if (!state.pptxPath) return;
  try {
    // TODO: show a loading state while the backend inventories the archive.
    const result = await apiAnalyzePptx(state.pptxPath);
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
    showToast('Analysis failed: ' + e, 'error');
    resetForNewFile();
  }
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
