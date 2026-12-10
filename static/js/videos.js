// videos.js — Renders the Videos tab: one row per video part, with the same
// per-row choice and bulk bar as the Images tab (see table.js).
//
// The Configuration panel's video settings ("Remove videos" + "MP4 video
// compression", wired in options.js) are the DEFAULT for every video. Each
// row can override that default:
//   Compress = follow the panel (wire value "auto": no entry in state.overrides)
//   Skip     = keep this video exactly as it is
//   Remove   = replace it with the tiny placeholder video
// Per-video choices share state.overrides with the images (part names never
// collide), so they travel to Go in CompressionOptions.PerImageOverrides.
//
// The "Proposed action" / "Est. size" columns follow the panel's current video
// settings live, using the per-handling estimates the backend sends with each
// video (MediaInfo.videoEstimates in types.go).

import { formatBytes, formatSavings, escapeHtml, actionLabel } from './helpers.js';
import { state } from './state.js';
import { minSizeBytes } from './options.js';

// Local render state (view-only; the source of truth stays in state.js).
let currentVideos = [];
// Total video bytes from the latest AnalysisResult (for the Videos tab badge).
let currentVideoBytes = 0;

// Set of part names currently ticked for a bulk choice. View-only transient
// selection, keyed by part name (mirrors `selected` in table.js).
const selected = new Set();

/**
 * Render the Videos tab from an AnalysisResult.
 * @param {Object} analysis - AnalysisResult { media[], videoBytes, ... }.
 */
export function renderVideos(analysis) {
  const table = document.getElementById('videos-table');

  currentVideos = ((analysis && analysis.media) || []).filter((m) => m.isVideo);
  currentVideoBytes = (analysis && analysis.videoBytes) ||
    currentVideos.reduce((n, m) => n + (m.bytes || 0), 0);

  // A fresh analysis clears any prior selection.
  selected.clear();

  const has = currentVideos.length > 0;
  if (table) table.style.display = has ? '' : 'none';
  // The bulk-action bar is shown whenever the videos table is.
  const bar = document.getElementById('video-bulk-actions');
  if (bar) bar.style.display = has ? '' : 'none';

  wireBulkControls();
  wirePanelListeners();
  drawRows();
  updateBulkBar();
}

/**
 * Forget the ticked rows (e.g. when a different file is selected). The next
 * renderVideos() redraws the bar.
 */
export function clearVideoSelection() {
  selected.clear();
}

/**
 * Write the Videos tab badge: "<count> · <total size> · save ~<saving>".
 * The saving honours the per-video choices AND the panel's video settings,
 * so it is refreshed after every change to either.
 */
export function updateVideosTabMeta() {
  const el = document.getElementById('tab-meta-videos');
  if (!el) return;
  if (!currentVideos.length) { el.textContent = 'none'; return; }
  let potential = 0;
  currentVideos.forEach((m) => {
    const save = (m.bytes || 0) - (videoPlan(m).est || 0);
    if (save > 0) potential += save;
  });
  el.textContent = `${currentVideos.length} · ${formatBytes(currentVideoBytes)}` +
    (potential > 0 ? ` · save ~${formatBytes(potential)}` : '');
}

/** Rebuild all rows (and the tab badge, whose saving depends on them). */
function drawRows() {
  const tbody = document.getElementById('videos-tbody');
  if (!tbody) return;
  tbody.innerHTML = currentVideos.map(rowHtml).join('');
  wireRowControls(tbody);
  updateVideosTabMeta();
}

/**
 * What will happen to one video, given its per-video choice and the panel's
 * current video settings. Mirrors DecideAction in codec.go:
 *   Skip     -> skip, size unchanged
 *   Remove   -> remove-video (placeholder), unless the video is already
 *               smaller than the placeholder
 *   Compress -> skip when below the minimum size or the checksum is stale;
 *               otherwise the panel: "Remove videos" wins, else the MP4 level (MP4
 *               only, needs ffmpeg), else skip. A non-MP4 video set to
 *               Compress with a level chosen reads as "kept".
 * @returns {{action: string, est: number, note: string}} note = badge tooltip.
 */
function videoPlan(m) {
  const choice = state.overrides[m.partName] || 'auto';
  const est = m.videoEstimates || {};
  const keep = (action, note) => ({ action, est: m.bytes, note: note || '' });

  if (choice === 'skip') return keep('skip', 'Kept exactly as it is.');
  if (choice === 'remove') {
    return ('remove' in est)
      ? { action: 'remove-video', est: est.remove, note: 'Replaced with a tiny placeholder video.' }
      : keep('skip', 'Already smaller than the placeholder video, so it is kept.');
  }

  // Compress: follow the Configuration panel. Like DecideAction, the global
  // options never touch a part with a stale checksum or one below the current
  // "Skip images under (KB)" value (the analysis-time estimates were made with
  // the backend default, so the live threshold is checked here).
  if (m.crcMismatch || (m.bytes || 0) < minSizeBytes()) {
    return keep('skip', 'Below the minimum size ("Skip images under" in the Image settings) or has a stale checksum, so it is kept.');
  }
  if (state.options.removeVideos) {
    // "removeAll" is missing when the video was under the analysis-time
    // minimum size; the per-video "remove" estimate is the same placeholder
    // and is present whenever the placeholder is smaller than the video.
    const ph = ('removeAll' in est) ? est.removeAll : est.remove;
    return (ph != null)
      ? { action: 'remove-video', est: ph, note: 'Replaced with a tiny placeholder video ("Remove videos" is ticked).' }
      : keep('skip', 'Already smaller than the placeholder video, so it is kept.');
  }
  const level = state.ffmpegAvailable ? (state.options.videoCompression || 'none') : 'none';
  if (level === 'none') {
    return keep('skip', 'No video compression is selected in the Configuration panel.');
  }
  if (!m.isMp4) {
    return keep('kept', 'Only MP4 videos can be compressed; this video is kept as it is.');
  }
  return (level in est)
    ? { action: 'compress-video', est: est[level], note: `Re-encoded with ffmpeg (${level}).` }
    : keep('skip', 'Compression would not make it smaller, so it is kept.');
}

/** Build the HTML for one video row. */
function rowHtml(m) {
  const choice = state.overrides[m.partName] || 'auto';
  const plan = videoPlan(m);
  const usage = m.usage || (m.usedOnSlide ? 'slide' : 'unused');
  const isSel = selected.has(m.partName);
  const part = escapeHtml(m.partName);
  const compressTitle = m.isMp4
    ? ''
    : ' title="Only MP4 videos can be compressed. Compress keeps this video as it is unless Remove videos is ticked."';
  return `<tr data-part="${part}"${isSel ? ' class="row-selected"' : ''}>
    <td class="select-cell"><input type="checkbox" class="video-row-select" data-part="${part}"${isSel ? ' checked' : ''}></td>
    <td class="part-name" title="${part}">${escapeHtml(short(m.partName))}</td>
    <td>${escapeHtml(videoFormat(m))}</td>
    <td class="num">${formatBytes(m.bytes)}</td>
    <td>${escapeHtml(usage)}</td>
    <td><span class="${badgeClass(plan.action)}" title="${escapeHtml(plan.note)}">${escapeHtml(actionLabel(plan.action))}</span></td>
    <td class="num">${formatBytes(plan.est)} <small>${formatSavings(m.bytes, plan.est)}</small></td>
    <td>
      <select class="override-select video-override-select" data-part="${part}" title="Choose how this video is handled. Compress = follow the video settings in the Configuration panel; Skip = keep this video exactly as it is; Remove = replace it with a tiny placeholder.">
        <option value="auto"${choice === 'auto' ? ' selected' : ''}${compressTitle}>Compress</option>
        <option value="skip"${choice === 'skip' ? ' selected' : ''}>Skip</option>
        <option value="remove"${choice === 'remove' ? ' selected' : ''}>Remove</option>
      </select>
    </td>
  </tr>`;
}

/** Map an action code to a badge colour class (same classes as table.js). */
function badgeClass(action) {
  const a = (action || '').toLowerCase();
  let cls = 'action-badge';
  if (a.includes('remove')) cls += ' remove';
  else if (a.includes('skip') || a.includes('kept')) cls += ' skip';
  else if (a) cls += ' recompress';
  return cls;
}

/** Set one video's choice; "auto" (shown as Compress) is the default = no entry. */
function setOverride(part, value) {
  if (value === 'auto') delete state.overrides[part];
  else state.overrides[part] = value;
}

/**
 * Apply one of the quick actions from the videos bulk bar:
 *   skip-all      every video -> Skip
 *   compress-all  every video -> Compress (choice removed)
 *   remove-all    every video -> Remove
 * @param {string} kind - the button's data-video-quick value.
 */
function applyQuickAction(kind) {
  const value = { 'skip-all': 'skip', 'compress-all': 'auto', 'remove-all': 'remove' }[kind];
  if (!value) return;
  currentVideos.forEach((m) => setOverride(m.partName, value));
  drawRows();
}

/** Wire the per-row choice dropdowns and selection checkboxes. */
function wireRowControls(tbody) {
  tbody.querySelectorAll('.video-override-select').forEach((sel) => {
    sel.addEventListener('change', () => {
      setOverride(sel.dataset.part, sel.value);
      drawRows(); // refresh the action badge + estimate
    });
  });

  tbody.querySelectorAll('.video-row-select').forEach((cb) => {
    cb.addEventListener('change', () => {
      const part = cb.dataset.part;
      if (cb.checked) selected.add(part);
      else selected.delete(part);
      const tr = cb.closest('tr');
      if (tr) tr.classList.toggle('row-selected', cb.checked);
      updateBulkBar();
    });
  });
}

/**
 * Wire the videos bulk bar and its header "select all" checkbox. Guarded
 * with data-wired so listeners attach only once (same pattern as table.js).
 */
function wireBulkControls() {
  const selectAll = document.getElementById('videos-select-all');
  if (selectAll && !selectAll.dataset.wired) {
    selectAll.dataset.wired = '1';
    selectAll.addEventListener('change', () => {
      if (selectAll.checked) currentVideos.forEach((m) => selected.add(m.partName));
      else selected.clear();
      drawRows();
      updateBulkBar();
    });
  }

  const applyBtn = document.getElementById('video-bulk-apply');
  if (applyBtn && !applyBtn.dataset.wired) {
    applyBtn.dataset.wired = '1';
    applyBtn.addEventListener('click', () => {
      const value = document.getElementById('video-bulk-override').value;
      selected.forEach((part) => setOverride(part, value));
      drawRows();
    });
  }

  document.querySelectorAll('#video-bulk-quick [data-video-quick]').forEach((btn) => {
    if (btn.dataset.wired) return;
    btn.dataset.wired = '1';
    btn.addEventListener('click', () => applyQuickAction(btn.dataset.videoQuick));
  });

  const clearBtn = document.getElementById('video-bulk-clear');
  if (clearBtn && !clearBtn.dataset.wired) {
    clearBtn.dataset.wired = '1';
    clearBtn.addEventListener('click', () => {
      selected.clear();
      drawRows();
      updateBulkBar();
    });
  }
}

/**
 * Redraw the rows when the Configuration panel's video settings change, so
 * "Compress" rows show what the new default will do. options.js registers its
 * own listeners at startup (before this runs), so state.options is already
 * up to date when these fire. Looked up by ID; no markup is owned here.
 * The minimum-size field (Image settings) also gates videos in DecideAction,
 * so it redraws the rows too.
 */
function wirePanelListeners() {
  ['opt-remove-videos', 'opt-video-compression', 'opt-min-size'].forEach((id) => {
    const el = document.getElementById(id);
    if (!el || el.dataset.videosWired) return;
    el.dataset.videosWired = '1';
    el.addEventListener('change', () => drawRows());
    if (id === 'opt-min-size') el.addEventListener('input', () => drawRows());
  });
}

/**
 * Switch the bulk bar between quick actions (nothing ticked) and selection
 * controls (one or more ticked), and sync the count + "select all" checkbox.
 */
function updateBulkBar() {
  const quick = document.getElementById('video-bulk-quick');
  const sel = document.getElementById('video-bulk-selection');
  const count = document.getElementById('video-bulk-count');
  const selectAll = document.getElementById('videos-select-all');

  const n = selected.size;
  if (quick) quick.classList.toggle('inactive', n > 0);
  if (sel) sel.classList.toggle('inactive', n === 0);
  if (count) count.textContent = n + ' selected';

  if (selectAll) {
    const total = currentVideos.length;
    selectAll.checked = total > 0 && n === total;
    selectAll.indeterminate = n > 0 && n < total;
  }
}

/**
 * Format label for a video: "mp4" for MP4s, otherwise the file extension
 * (e.g. "wmv"), since the byte sniffer reports non-MP4 video as "unknown".
 */
function videoFormat(m) {
  if (m.isMp4) return 'mp4';
  const ext = (String(m.partName || '').match(/\.([a-z0-9]+)$/i) || [])[1];
  return ext ? ext.toLowerCase() : 'video';
}

/** Trim the ppt/media/ prefix for display. */
function short(part) {
  return String(part || '').replace(/^ppt\/media\//, '');
}
