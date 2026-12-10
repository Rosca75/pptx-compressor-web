// tabs.js — Main-area orchestration: file-composition breakdown + the
// Images / Videos / Fonts tabs.
//
// After a successful analysis, analyze.js calls renderAnalysis(), which shows
// the composition bar, fills each tab's size/potential badge, greys out empty
// categories, renders each panel (delegating to table.js / videos.js /
// fonts.js), and opens the largest non-empty category by default — so a
// font-bloated deck lands straight on the Fonts tab.

import { state } from './state.js';
import { formatBytes, escapeHtml } from './helpers.js';
import { renderTable, updateImagesTabMeta } from './table.js';
import { renderVideos, updateVideosTabMeta } from './videos.js';
import { renderFonts } from './fonts.js';
import { updateVideoOptions, syncConfigSections } from './options.js';

const TAB_IDS = ['images', 'videos', 'fonts'];

/** Wire the tab buttons once on init. */
export function initTabs() {
  document.querySelectorAll('#tab-bar .tab-btn').forEach((btn) => {
    if (btn.dataset.wired) return;
    btn.dataset.wired = '1';
    btn.addEventListener('click', () => {
      if (btn.classList.contains('disabled')) return;
      setActiveTab(btn.dataset.tab);
    });
  });
}

/**
 * Render the whole analysis view from an AnalysisResult.
 * @param {Object} analysis - AnalysisResult (see types.go).
 */
export function renderAnalysis(analysis) {
  const view = document.getElementById('analysis-view');
  const empty = document.getElementById('empty-state');
  const report = document.getElementById('report-card');
  if (empty) empty.style.display = 'none';
  if (report) report.style.display = 'none';
  if (view) view.style.display = '';

  const cats = categoryStats(analysis);

  renderWarnings(analysis);
  renderComposition(analysis);
  renderTable(analysis);       // Images tab
  // Video controls first: they set state.ffmpegAvailable, which the Videos
  // tab's "Proposed action" column reads.
  updateVideoOptions(analysis); // Configuration panel video controls
  renderVideos(analysis);      // Videos tab (per-video choices)
  renderFonts(analysis);       // Fonts tab

  // Per-tab size + potential badges. The Images and Videos badges are owned
  // by table.js / videos.js because their "save ~X" figures depend on the
  // per-part overrides and must be refreshed whenever they change.
  updateImagesTabMeta();
  updateVideosTabMeta();
  setTabMeta('fonts', cats.fonts.count > 0
    ? `${cats.fonts.count} · ${formatBytes(cats.fonts.bytes)} removable`
    : 'none');

  setTabEnabled('images', cats.images.count > 0);
  setTabEnabled('videos', cats.videos.count > 0);
  setTabEnabled('fonts', cats.fonts.count > 0);

  // Open the biggest non-empty category so the space hog is front-and-centre.
  const order = TAB_IDS
    .filter((k) => cats[k].count > 0)
    .sort((a, b) => cats[b].bytes - cats[a].bytes);
  setActiveTab(order[0] || 'images');
}

/**
 * Render AnalysisResult.warnings above the composition bar, or hide the block
 * when there are none.
 *
 * These are non-fatal notices — the analysis itself succeeded and the table
 * below is complete. Today the only source is a part whose stored ZIP checksum
 * did not match its bytes: PowerPoint ignores checksums so the deck opens fine,
 * and rather than refusing the whole file we keep those parts byte-for-byte and
 * say so here.
 */
function renderWarnings(analysis) {
  const box = document.getElementById('analysis-warnings');
  if (!box) return;

  const warnings = (analysis && analysis.warnings) || [];
  if (warnings.length === 0) {
    box.style.display = 'none';
    box.innerHTML = '';
    return;
  }

  const items = warnings.map((w) => `<li>${escapeHtml(w)}</li>`).join('');
  const heading = warnings.length === 1
    ? '1 part needs attention'
    : `${warnings.length} parts need attention`;
  box.innerHTML = `<strong>${escapeHtml(heading)}</strong><ul>${items}</ul>`;
  box.style.display = '';
}

/** Switch the visible panel and highlight the active tab button. */
export function setActiveTab(name) {
  state.activeTab = name;
  // The Configuration panel shows the sections relevant to this tab.
  syncConfigSections();
  TAB_IDS.forEach((k) => {
    const btn = document.getElementById('tab-btn-' + k);
    const panel = document.getElementById('panel-' + k);
    const active = k === name;
    if (btn) btn.classList.toggle('active', active);
    if (panel) panel.style.display = active ? '' : 'none';
  });
}

/** Count + size + estimated-saving per category, derived from the analysis. */
function categoryStats(a) {
  const media = (a && a.media) || [];
  let imgCount = 0;
  media.forEach((m) => {
    if (!m.isVideo) imgCount++;
  });
  const fonts = (a && a.fonts) || [];
  return {
    images: { count: imgCount, bytes: (a && a.imageBytes) || 0 },
    videos: { count: (a && a.videoCount) || 0, bytes: (a && a.videoBytes) || 0 },
    // Every embedded-font byte is reclaimable, so the whole size is the potential.
    fonts: { count: fonts.length, bytes: (a && a.fontBytes) || 0 },
  };
}

/** Draw the stacked file-composition bar + legend (images/videos/fonts/other). */
function renderComposition(a) {
  const total = (a && a.fileBytes) || 0;
  const totalEl = document.getElementById('composition-total');
  if (totalEl) totalEl.textContent = formatBytes(total);

  const segs = [
    { label: 'Images', bytes: (a && a.imageBytes) || 0, cls: 'seg-images' },
    { label: 'Videos', bytes: (a && a.videoBytes) || 0, cls: 'seg-videos' },
    { label: 'Fonts',  bytes: (a && a.fontBytes) || 0,  cls: 'seg-fonts' },
    { label: 'Other',  bytes: (a && a.otherBytes) || 0, cls: 'seg-other' },
  ].filter((s) => s.bytes > 0);

  const denom = total > 0 ? total : (segs.reduce((n, s) => n + s.bytes, 0) || 1);

  const bar = document.getElementById('composition-bar');
  if (bar) {
    bar.innerHTML = segs.map((s) => {
      const pct = (s.bytes / denom) * 100;
      return `<span class="composition-seg ${s.cls}" style="width:${pct.toFixed(2)}%"` +
             ` title="${s.label}: ${formatBytes(s.bytes)}"></span>`;
    }).join('');
  }

  const legend = document.getElementById('composition-legend');
  if (legend) {
    legend.innerHTML = segs.map((s) => {
      const pct = Math.round((s.bytes / denom) * 100);
      return `<span class="composition-key"><span class="composition-dot ${s.cls}"></span>` +
             `${s.label}: ${formatBytes(s.bytes)} (${pct}%)</span>`;
    }).join('');
  }
}

/** Set a tab button's size/potential badge text. */
function setTabMeta(name, text) {
  const el = document.getElementById('tab-meta-' + name);
  if (el) el.textContent = text;
}

/** Enable or grey out a tab button (empty categories are greyed). */
function setTabEnabled(name, enabled) {
  const btn = document.getElementById('tab-btn-' + name);
  if (!btn) return;
  btn.classList.toggle('disabled', !enabled);
  btn.disabled = !enabled;
}
