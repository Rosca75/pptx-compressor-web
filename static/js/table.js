// table.js — Renders the media analysis table (Zone D).
//
// Given an AnalysisResult, builds one row per media part with: a lazy-loaded
// thumbnail, the observed facts (format, dimensions, size, alpha, refs), the
// proposed action, an estimated size, and a per-image override dropdown
// (Compress / Skip / Remove). Column headers are click-to-sort.
//
// The visible label "Compress" maps to the wire value "auto" (no entry in
// state.overrides), which is what CompressionOptions.PerImageOverrides in
// types.go expects; only "skip" and "remove" are ever sent.
//
// Above the table, the bulk-action bar is always shown: quick actions when no
// row is ticked, selection controls once one or more rows are ticked.

import { formatBytes, formatDimensions, formatSavings, escapeHtml, actionLabel } from './helpers.js';
import { apiGetImagePreview } from './api.js';
import { state } from './state.js';

// Local render/sort state (view-only; the source of truth stays in state.js).
let currentMedia = [];
// Total image bytes from the latest AnalysisResult (for the Images tab badge).
let currentImageBytes = 0;
let sortKey = null;
let sortDir = 1; // 1 = ascending, -1 = descending

// Set of part names currently ticked for a bulk override. View-only transient
// selection (like sortKey), keyed by part name so it survives re-sorts.
const selected = new Set();

/**
 * Render the Images tab from an AnalysisResult. Videos live in their own tab,
 * so they are filtered out here; global view switching (empty state, report
 * card, which tab is active) is owned by tabs.js.
 * @param {Object} result - AnalysisResult { media[], ... }.
 */
export function renderTable(result) {
  const table = document.getElementById('media-table');

  // Images only — video parts are shown in the Videos tab.
  currentMedia = ((result && result.media) || []).filter((m) => !m.isVideo);
  currentImageBytes = (result && result.imageBytes) ||
    currentMedia.reduce((n, m) => n + (m.bytes || 0), 0);

  // A fresh analysis clears any prior selection.
  selected.clear();

  const has = currentMedia.length > 0;
  if (table) table.style.display = has ? '' : 'none';
  // The bulk-action bar is shown whenever the images table is.
  const bar = document.getElementById('bulk-actions');
  if (bar) bar.style.display = has ? '' : 'none';

  wireSortHeaders();
  wireBulkControls();
  drawRows();
  updateBulkBar();
}

/** Attach one-time click handlers to the sortable column headers. */
function wireSortHeaders() {
  document.querySelectorAll('.media-table th.sortable').forEach((th) => {
    if (th.dataset.wired) return;
    th.dataset.wired = '1';
    th.addEventListener('click', () => {
      const key = th.dataset.sort;
      if (sortKey === key) sortDir = -sortDir; // toggle direction
      else { sortKey = key; sortDir = 1; }
      drawRows();
      markSortedHeader();
    });
  });
}

/** Add a visual marker (▲/▼) to the currently-sorted header. */
function markSortedHeader() {
  document.querySelectorAll('.media-table th.sortable').forEach((th) => {
    const base = th.textContent.replace(/[ ▲▼]+$/, '');
    th.textContent = base + (th.dataset.sort === sortKey ? (sortDir > 0 ? ' ▲' : ' ▼') : '');
  });
}

/** Sort (if a key is set) and rebuild all table rows. */
function drawRows() {
  const tbody = document.getElementById('media-tbody');
  if (!tbody) return;

  const rows = currentMedia.slice();
  if (sortKey) {
    rows.sort((a, b) => sortDir * compareBy(a, b, sortKey));
  }

  tbody.innerHTML = rows.map(rowHtml).join('');
  wireRowControls(tbody);
  loadThumbnails(tbody, rows);
  // Overrides change the projected saving, so keep the tab badge in step.
  updateImagesTabMeta();
}

/**
 * Forget the ticked rows (e.g. when a different file is selected, so a stale
 * selection never carries over). The next renderTable() redraws the bar.
 */
export function clearSelection() {
  selected.clear();
}

/**
 * Write the Images tab badge: "<count> · <total size> · save ~<saving>".
 * The saving honours the per-image overrides (Skip saves nothing, Remove
 * saves the whole image), so this runs after every override change. Lives
 * here rather than in tabs.js because tabs.js imports this module (calling
 * back into tabs.js would create a circular import).
 */
export function updateImagesTabMeta() {
  const el = document.getElementById('tab-meta-images');
  if (!el) return;
  if (!currentMedia.length) { el.textContent = 'none'; return; }
  let potential = 0;
  currentMedia.forEach((m) => {
    const override = state.overrides[m.partName] || 'auto';
    const save = (m.bytes || 0) - (effectiveEstimate(m, override) || 0);
    if (save > 0) potential += save;
  });
  el.textContent = `${currentMedia.length} · ${formatBytes(currentImageBytes)}` +
    (potential > 0 ? ` · save ~${formatBytes(potential)}` : '');
}

/** Comparison for the sort key; "pixels" is derived from width*height. */
function compareBy(a, b, key) {
  const val = (m) => {
    if (key === 'pixels') return (m.width || 0) * (m.height || 0);
    if (key === 'hasAlpha') return m.hasAlpha ? 1 : 0;
    if (key === 'usedOnSlide') return m.usedOnSlide ? 1 : 0;
    return m[key];
  };
  const av = val(a), bv = val(b);
  if (typeof av === 'string') return av.localeCompare(bv);
  return (av || 0) - (bv || 0);
}

/** Build the HTML for a single MediaInfo row. */
function rowHtml(m) {
  const override = state.overrides[m.partName] || 'auto';
  const effAction = effectiveAction(m, override);
  const effEst = effectiveEstimate(m, override);

  const isSel = selected.has(m.partName);
  return `<tr data-part="${escapeHtml(m.partName)}"${isSel ? ' class="row-selected"' : ''}>
    <td class="select-cell"><input type="checkbox" class="row-select" data-part="${escapeHtml(m.partName)}"${isSel ? ' checked' : ''}></td>
    <td class="thumb-cell"><div class="thumb" data-part="${escapeHtml(m.partName)}"></div></td>
    <td class="part-name" title="${escapeHtml(m.partName)}">${escapeHtml(shortName(m.partName))}</td>
    <td>${escapeHtml(m.isVideo ? 'video' : m.format)}${crcBadge(m)}</td>
    <td class="num"${dimTitle(m)}>${formatDimensions(m.width, m.height)}</td>
    <td class="num">${formatBytes(m.bytes)}</td>
    <td>${m.hasAlpha ? 'yes' : '-'}</td>
    <td>${usageCell(m)}</td>
    <td><span class="${badgeClass(effAction)}">${escapeHtml(actionLabel(effAction))}</span></td>
    <td class="num">${formatBytes(effEst)} <small>${formatSavings(m.bytes, effEst)}</small></td>
    <td>
      <select class="override-select" data-part="${escapeHtml(m.partName)}" title="Override how this single image is handled. Compress = let the app pick the best compression; Skip = keep this image exactly as it is; Remove = delete it from the file entirely.">
        <option value="auto"${override === 'auto' ? ' selected' : ''}>Compress</option>
        <option value="skip"${override === 'skip' ? ' selected' : ''}>Skip</option>
        <option value="remove"${override === 'remove' ? ' selected' : ''}>Remove</option>
      </select>
    </td>
  </tr>`;
}

/**
 * Build a title (tooltip) attribute for the dimensions cell showing how large
 * the image is actually displayed on the slide, and the pixels it needs at the
 * currently-selected target DPI. Empty when the display size is unknown.
 */
function dimTitle(m) {
  const emu = m.displayMaxEdgeEmu || 0;
  if (emu <= 0) return '';
  const EMU_PER_INCH = 914400;
  const inches = emu / EMU_PER_INCH;
  const cm = (inches * 2.54).toFixed(1);
  const dpi = (state.options && state.options.displayTargetDpi) || 150;
  const px = Math.round(inches * dpi);
  return ` title="Shown on slide at up to ${cm} cm; needs ~${px}px at ${dpi} DPI"`;
}

/**
 * Badge marking a part whose stored ZIP checksum did not match its bytes. The
 * image is still whole and still renders — the archive's checksum is simply out
 * of date (usually a sync tool that rewrote the image without updating it) — but
 * we copy it through untouched rather than risk re-encoding damaged pixels.
 * Returns an empty string for healthy parts.
 */
function crcBadge(m) {
  if (!m.crcMismatch) return '';
  const title = 'Stored checksum does not match this image’s bytes. ' +
    'The image is copied through unchanged (never recompressed); ' +
    'the output file gets a corrected checksum.';
  return ` <span class="crc-badge" title="${escapeHtml(title)}">checksum</span>`;
}

/** Map an action label to a badge colour class (see table.css). */
function badgeClass(action) {
  const a = (action || '').toLowerCase();
  let cls = 'action-badge';
  if (a.includes('remove')) cls += ' remove';
  else if (a.includes('skip') || a.includes('kept')) cls += ' skip';
  else if (a.includes('jpeg') || a.includes('convert') || a.includes('webp')) cls += ' convert';
  else if (a) cls += ' recompress';
  return cls;
}

/** The action to display given a per-image override. */
function effectiveAction(m, override) {
  if (override === 'skip') return 'skip';
  if (override === 'remove') return 'remove';
  return m.proposedAction || '-';
}

/** The estimated size to display given a per-image override. */
function effectiveEstimate(m, override) {
  if (override === 'skip') return m.bytes;
  if (override === 'remove') return 0;
  return m.estimatedBytes;
}

/**
 * Build the "Usage" cell: whether the image is actually placed on a slide, only
 * on a layout/master, or nowhere (present but unused). The label comes from the
 * backend (MediaInfo.usage); the reference count is kept in the tooltip.
 */
function usageCell(m) {
  // NOTE: the "Compress layout images only" quick action classifies images
  // with isLayoutOnly() below, which reads the same MediaInfo fields.
  const usage = m.usage || (m.usedOnSlide ? 'slide' : 'unused');
  const unused = /^unused/.test(usage);
  const cls = 'usage-badge' + (unused ? ' unused' : (m.usedOnSlide ? ' on-slide' : ' off-slide'));
  const title = `${m.refCount || 0} relationship reference(s)`;
  return `<span class="${cls}" title="${escapeHtml(title)}">${escapeHtml(usage)}</span>`;
}

/**
 * True when an image is placed on a layout and/or master but on NO slide.
 * MediaInfo.usage is a comma-separated list of locations built by usageLabel()
 * in analyzer.go, e.g. "slide 3, layout", "layout", "layout, master",
 * "notes", "unused" or "unused (stale ref)". So: not usedOnSlide, and at least
 * one location is exactly "layout" or "master" ("notes master" does not
 * count, and unused images have no locations at all).
 */
function isLayoutOnly(m) {
  if (m.usedOnSlide) return false;
  const usage = m.usage || '';
  if (/^unused/.test(usage)) return false;
  return usage.split(',').map((t) => t.trim()).some((t) => t === 'layout' || t === 'master');
}

/** Set one image's override; "auto" (shown as Compress) is the default = no entry. */
function setOverride(part, value) {
  if (value === 'auto') delete state.overrides[part];
  else state.overrides[part] = value;
}

/**
 * Apply one of the quick actions from the bulk bar. Acts on image rows only
 * (currentMedia never contains videos).
 *   skip-all          every image -> Skip
 *   compress-all      every image -> Compress (override removed)
 *   skip-under-1mb    images < 1 MB (1048576 bytes) -> Skip; others unchanged
 *   skip-under-500kb  images < 500 KB (512000 bytes) -> Skip; others unchanged
 *   compress-layout   layout/master-only images -> Compress; others unchanged
 * @param {string} kind - the button's data-quick value.
 */
function applyQuickAction(kind) {
  currentMedia.forEach((m) => {
    const bytes = m.bytes || 0;
    switch (kind) {
      case 'skip-all':         setOverride(m.partName, 'skip'); break;
      case 'compress-all':     setOverride(m.partName, 'auto'); break;
      case 'skip-under-1mb':   if (bytes < 1048576) setOverride(m.partName, 'skip'); break;
      case 'skip-under-500kb': if (bytes < 512000) setOverride(m.partName, 'skip'); break;
      case 'compress-layout':  if (isLayoutOnly(m)) setOverride(m.partName, 'auto'); break;
      default: break;
    }
  });
  drawRows(); // refresh action badges, estimates and the tab badge
}

/** Trim the ppt/media/ prefix for display; full name stays in the title attr. */
function shortName(part) {
  return String(part || '').replace(/^ppt\/media\//, '');
}

/** Wire the per-row override dropdowns and selection checkboxes. */
function wireRowControls(tbody) {
  tbody.querySelectorAll('.override-select').forEach((sel) => {
    sel.addEventListener('change', () => {
      setOverride(sel.dataset.part, sel.value);
      drawRows(); // re-render so the action badge + estimate reflect the override
    });
  });

  tbody.querySelectorAll('.row-select').forEach((cb) => {
    cb.addEventListener('change', () => {
      const part = cb.dataset.part;
      if (cb.checked) selected.add(part);
      else selected.delete(part);
      // Reflect selection styling on the row without a full redraw.
      const tr = cb.closest('tr');
      if (tr) tr.classList.toggle('row-selected', cb.checked);
      updateBulkBar();
    });
  });
}

/**
 * Wire the bulk-action bar controls and the header "select all" checkbox.
 * Guarded so the listeners are attached only once (like wireSortHeaders).
 */
function wireBulkControls() {
  const selectAll = document.getElementById('select-all');
  if (selectAll && !selectAll.dataset.wired) {
    selectAll.dataset.wired = '1';
    selectAll.addEventListener('change', () => {
      if (selectAll.checked) currentMedia.forEach((m) => selected.add(m.partName));
      else selected.clear();
      drawRows();
      updateBulkBar();
    });
  }

  const applyBtn = document.getElementById('bulk-apply');
  if (applyBtn && !applyBtn.dataset.wired) {
    applyBtn.dataset.wired = '1';
    applyBtn.addEventListener('click', () => {
      const value = document.getElementById('bulk-override').value;
      selected.forEach((part) => setOverride(part, value));
      drawRows(); // reflect new action badges + estimates
    });
  }

  // Quick-action buttons (shown when no row is ticked).
  document.querySelectorAll('#bulk-quick [data-quick]').forEach((btn) => {
    if (btn.dataset.wired) return;
    btn.dataset.wired = '1';
    btn.addEventListener('click', () => applyQuickAction(btn.dataset.quick));
  });

  const clearBtn = document.getElementById('bulk-clear');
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
 * Switch the bulk bar between its two states and sync the count + "select
 * all" checkbox. The bar itself stays visible (see renderTable); the two
 * states share one grid cell, and the inactive one is visibility:hidden
 * (class "inactive") so the bar keeps a constant height.
 */
function updateBulkBar() {
  const quick = document.getElementById('bulk-quick');
  const sel = document.getElementById('bulk-selection');
  const count = document.getElementById('bulk-count');
  const selectAll = document.getElementById('select-all');

  const n = selected.size;
  if (quick) quick.classList.toggle('inactive', n > 0);
  if (sel) sel.classList.toggle('inactive', n === 0);
  if (count) count.textContent = n + ' selected';

  if (selectAll) {
    const total = currentMedia.length;
    selectAll.checked = total > 0 && n === total;
    // Show the partial-selection (indeterminate) state when some, but not all,
    // rows are ticked.
    selectAll.indeterminate = n > 0 && n < total;
  }
}

/**
 * Lazily fetch and inject thumbnails for raster parts. Runs after rows are in
 * the DOM so the table appears immediately; previews fill in as they arrive.
 */
function loadThumbnails(tbody, rows) {
  rows.forEach((m) => {
    // Vectors / media have no raster preview.
    if (['emf', 'wmf', 'svg', 'media', 'unknown'].includes(m.format)) return;
    // Parts with a stale checksum are never decoded (the backend returns an
    // empty preview for them anyway) — don't waste a round-trip.
    if (m.crcMismatch) return;
    const cell = tbody.querySelector(`.thumb[data-part="${cssEscape(m.partName)}"]`);
    if (!cell) return;
    apiGetImagePreview(m.partName).then((b64) => {
      if (b64) cell.innerHTML = `<img alt="" src="data:image/jpeg;base64,${b64}">`;
    }).catch(() => { /* preview is best-effort */ });
  });
}

/** Minimal CSS attribute-selector escaping for part names. */
function cssEscape(s) {
  return String(s).replace(/["\\]/g, '\\$&');
}
