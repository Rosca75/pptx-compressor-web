// options.js — The Configuration panel (Zone C).
//
// Reads the option controls into state.options so compress.js can build the
// CompressionRequest. Controls start disabled in index.html and are enabled
// once a file has been analysed.
//
// The panel is hidden by default and shown/hidden with the edge bar on the
// right border of the window (or the x in the panel header); see
// setConfigVisible() and initEdgeBar(). It has three collapsible sections
// (General / Image / Video settings, all collapsed at launch; see
// setSectionOpen()) and syncConfigSections() shows the ones relevant to the
// active main-area tab. The preset selector seeds the fine-grained
// controls; moving a slider or toggling a checkbox afterwards overrides the
// preset (exactly like resolveOptions on the Go side).

import { state } from './state.js';

// Preset → default control values. Mirrors resolveOptions() in analyzer.go so
// the UI preview matches what the backend will actually do.
const PRESETS = {
  light:      { jpegQuality: 90, maxEdgePx: 2560, convertOpaquePng: false, quantizeTransparentPng: false },
  balanced:   { jpegQuality: 82, maxEdgePx: 1920, convertOpaquePng: true,  quantizeTransparentPng: false },
  aggressive: { jpegQuality: 72, maxEdgePx: 1440, convertOpaquePng: true,  quantizeTransparentPng: true  },
};

// How close (in px) the mouse must come to the right edge of the main area
// before the edge bar fades in.
const EDGE_PROXIMITY_PX = 36;

// Cache the control elements once per call (cheap; keeps the code readable).
function els() {
  return {
    preset:        document.getElementById('opt-preset'),
    quality:       document.getElementById('opt-jpeg-quality'),
    qualityValue:  document.getElementById('opt-jpeg-quality-value'),
    maxEdge:       document.getElementById('opt-max-edge'),
    resizeToDisplay: document.getElementById('opt-resize-to-display'),
    displayDpi:    document.getElementById('opt-display-dpi'),
    minSize:       document.getElementById('opt-min-size'),
    convertPng:    document.getElementById('opt-convert-opaque-png'),
    quantizePng:   document.getElementById('opt-quantize-transparent-png'),
    useWebp:       document.getElementById('opt-use-webp'),
    removeUnused:  document.getElementById('opt-remove-unused-media'),
    webpWarning:   document.getElementById('webp-warning'),
    outputMode:    document.querySelectorAll('input[name="opt-output-mode"]'),
    replaceWarning: document.getElementById('replace-warning'),
    videoGroup:    document.getElementById('video-options'),
    removeVideos:  document.getElementById('opt-remove-videos'),
    videoCompression: document.getElementById('opt-video-compression'),
    removeVideosWarning: document.getElementById('remove-videos-warning'),
    ffmpegWarning: document.getElementById('ffmpeg-warning'),
  };
}

/** Return the currently-selected output mode ("copy" or "replace"). */
function selectedOutputMode(radios) {
  for (const r of radios) if (r.checked) return r.value;
  return 'copy';
}

/** Wire up the options panel. Called once on init. */
export function initOptions() {
  const e = els();

  // Show/hide the whole Configuration panel. The edge bar toggles it; the
  // close (x) button in the panel header only closes it.
  initEdgeBar();
  const closeBtn = document.getElementById('config-close');
  if (closeBtn) closeBtn.addEventListener('click', () => setConfigVisible(false));
  setConfigVisible(state.configVisible); // apply the initial (hidden) state
  syncConfigSections();

  // Collapsible section headers: clicking (or Enter/Space, native to
  // <button>) flips that section. Apply the initial (collapsed) state too.
  document.querySelectorAll('.config-section-toggle').forEach((btn) => {
    const key = btn.dataset.section;
    btn.addEventListener('click', () => setSectionOpen(key, !state.configSectionsOpen[key]));
    setSectionOpen(key, !!state.configSectionsOpen[key]);
  });

  // Live-update the quality label as the slider moves.
  if (e.quality && e.qualityValue) {
    e.quality.addEventListener('input', () => {
      e.qualityValue.textContent = e.quality.value;
      state.options.jpegQuality = parseInt(e.quality.value, 10);
    });
  }

  // Changing the preset seeds quality / max-edge / format toggles.
  if (e.preset) {
    e.preset.addEventListener('change', () => applyPreset(e.preset.value));
  }

  // "Resize to on-slide size": mirror the toggle into state and enable/disable
  // the target-quality (DPI) select — the DPI only matters when resizing is on.
  if (e.resizeToDisplay) {
    e.resizeToDisplay.addEventListener('change', () => {
      state.options.resizeToDisplaySize = e.resizeToDisplay.checked;
      syncDisplayDpiEnabled();
    });
  }
  if (e.displayDpi) {
    e.displayDpi.addEventListener('change', () => {
      state.options.displayTargetDpi = parseInt(e.displayDpi.value, 10);
    });
  }

  // Toggling WebP shows/hides the compatibility warning.
  if (e.useWebp && e.webpWarning) {
    e.useWebp.addEventListener('change', () => {
      e.webpWarning.style.display = e.useWebp.checked ? '' : 'none';
    });
  }

  // Choosing "Replace the original file" shows a destructive-action warning.
  if (e.outputMode && e.replaceWarning) {
    e.outputMode.forEach((r) => {
      r.addEventListener('change', () => {
        const replace = selectedOutputMode(e.outputMode) === 'replace';
        e.replaceWarning.style.display = replace ? '' : 'none';
        state.options.replaceOriginal = replace;
      });
    });
  }

  // Ticking "Remove videos" shows its warning and greys out the compression
  // select — removal always wins over compression, so offering both at once
  // would be misleading.
  if (e.removeVideos) {
    e.removeVideos.addEventListener('change', () => {
      state.options.removeVideos = e.removeVideos.checked;
      if (e.removeVideosWarning) {
        e.removeVideosWarning.style.display = e.removeVideos.checked ? '' : 'none';
      }
      syncVideoCompressionEnabled();
    });
  }

  if (e.videoCompression) {
    e.videoCompression.addEventListener('change', () => {
      state.options.videoCompression = e.videoCompression.value;
    });
  }

  // Reflect the initial preset defaults into the controls.
  if (e.preset) applyPreset(e.preset.value);
}

/**
 * Show or hide the Configuration panel and update the edge bar's tooltip,
 * label and aria-expanded. When hidden, the .config-hidden class on the layout
 * grid (see layout.css) shrinks the panel column to zero so the main area
 * gets the full window width; the column width transitions, which makes the
 * panel slide in and out.
 * @param {boolean} visible
 */
export function setConfigVisible(visible) {
  state.configVisible = !!visible;
  const layout = document.getElementById('app-layout');
  if (layout) layout.classList.toggle('config-hidden', !state.configVisible);
  const bar = document.getElementById('config-edge');
  if (bar) {
    const label = state.configVisible ? 'Hide configuration' : 'Show configuration';
    bar.title = label;
    bar.setAttribute('aria-label', label);
    bar.setAttribute('aria-expanded', state.configVisible ? 'true' : 'false');
  }
}

/**
 * Wire the edge bar (#config-edge): a thin vertical "window blind" against the
 * right edge of the main area that opens / closes the Configuration panel.
 *
 * It is nearly invisible until the mouse comes within EDGE_PROXIMITY_PX of
 * that edge; then the .edge-near class fades it in (CSS transitions do the
 * animation). Keyboard focus shows it too (:focus-visible in layout.css).
 *
 * The main area's vertical scrollbar also sits on that edge, so the bar is
 * shifted left by the scrollbar's width (the --edge-scrollbar variable) and
 * never covers it: scrolling with the scrollbar keeps working.
 */
function initEdgeBar() {
  const bar = document.getElementById('config-edge');
  const main = document.querySelector('.main-area');
  if (!bar || !main) return;

  bar.addEventListener('click', () => setConfigVisible(!state.configVisible));

  // Width of the main area's vertical scrollbar (0 when it has none):
  // offsetWidth includes the scrollbar, clientWidth does not (the main area
  // has no left/right border, so the difference is the scrollbar alone).
  const syncScrollbarOffset = () => {
    const sb = Math.max(0, main.offsetWidth - main.clientWidth);
    bar.style.setProperty('--edge-scrollbar', sb + 'px');
  };
  syncScrollbarOffset();

  // Mouse proximity: at most one check per animation frame, however fast
  // mousemove fires. "Near" = within EDGE_PROXIMITY_PX of the main area's
  // right edge (where the bar lives), vertically inside the main area.
  let pending = false;
  let lastX = -1;
  let lastY = -1;
  const check = () => {
    pending = false;
    syncScrollbarOffset();
    const r = main.getBoundingClientRect();
    const near = lastX >= r.right - EDGE_PROXIMITY_PX && lastX <= r.right + 4 &&
                 lastY >= r.top && lastY <= r.bottom;
    bar.classList.toggle('edge-near', near);
  };
  document.addEventListener('mousemove', (ev) => {
    lastX = ev.clientX;
    lastY = ev.clientY;
    if (!pending) { pending = true; requestAnimationFrame(check); }
  }, { passive: true });

  // The mouse left the window (e.g. past the right border): hide the bar.
  document.documentElement.addEventListener('mouseleave', () => {
    bar.classList.remove('edge-near');
  });

  // Content and window size change whether the main area scrolls.
  window.addEventListener('resize', syncScrollbarOffset);
  if (typeof ResizeObserver !== 'undefined') {
    const ro = new ResizeObserver(syncScrollbarOffset);
    ro.observe(main);
    const content = document.getElementById('results-area');
    if (content) ro.observe(content);
  }
}

/**
 * Expand or collapse one Configuration section. The header button carries
 * aria-expanded (which also rotates its chevron in CSS) and the body is
 * shown/hidden with the `hidden` attribute. The open/closed choice is kept in
 * state.configSectionsOpen for this session only.
 * Independent of syncConfigSections(), which shows/hides whole sections per
 * tab: a section keeps its expanded/collapsed state while it is not shown.
 * @param {string} key - "general" | "images" | "videos" (data-section).
 * @param {boolean} open
 */
export function setSectionOpen(key, open) {
  state.configSectionsOpen[key] = !!open;
  const btn = document.querySelector('.config-section-toggle[data-section="' + key + '"]');
  if (!btn) return;
  btn.setAttribute('aria-expanded', open ? 'true' : 'false');
  const body = document.getElementById(btn.getAttribute('aria-controls'));
  if (body) body.hidden = !open;
}

/**
 * The minimum part size, in bytes, below which the backend leaves a part
 * untouched by the GLOBAL options. The "Skip images under (KB)" control lives
 * in the Image settings, but DecideAction (codec.go) applies the same
 * threshold to videos (an explicit per-video Skip/Remove ignores it). The
 * Videos tab uses this so its "Proposed action" matches what Go will do.
 * Mirrors resolveOptions (analyzer.go): 0 is floored to 10 KB.
 * @returns {number}
 */
export function minSizeBytes() {
  const el = els().minSize;
  let kb = parseInt(el && el.value, 10);
  if (isNaN(kb)) kb = 20; // readOptions() default
  if (kb === 0) kb = 10;  // resolveOptions floor
  return kb * 1024;
}

/**
 * Show only the Configuration sections that matter for what is on screen:
 *   - Folder mode, or no analysis yet -> General + Image settings (a batch run
 *     uses the image settings for every deck).
 *   - Images tab -> General + Image settings
 *   - Videos tab -> General + Video settings
 *   - Fonts tab  -> General only (fonts are chosen in the Fonts tab itself)
 * Called whenever the mode, the analysis or the active tab changes. Hidden
 * sections keep their values; only their visibility changes.
 */
export function syncConfigSections() {
  let tab = 'images';
  if (state.mode !== 'folder' && state.analysis) tab = state.activeTab || 'images';

  const show = (id, on) => {
    const el = document.getElementById(id);
    if (el) el.style.display = on ? '' : 'none';
  };
  show('config-general', true);
  show('config-images', tab === 'images');
  show('config-videos', tab === 'videos');
}

/**
 * Show or hide the Videos option group based on the latest analysis.
 * Called by analyze.js after each successful analysis (and AFTER
 * setOptionsEnabled, which blanket-enables every panel control).
 *
 * The video controls live in the panel's "Video compression settings"
 * section, which is only shown while the Videos tab is active (and that tab is
 * only reachable when the deck has videos). This resets stale state when there
 * are no videos (pass null to reset, e.g. on a mode switch) and, when there
 * are, enables the controls and gates the MP4 compression select on ffmpeg
 * being installed (removal works without it).
 * @param {Object|null} analysis - AnalysisResult { videoCount, ffmpegAvailable }.
 */
export function updateVideoOptions(analysis) {
  const e = els();
  const count = (analysis && analysis.videoCount) || 0;
  state.ffmpegAvailable = !!(analysis && analysis.ffmpegAvailable);

  if (count === 0) {
    // No videos: make sure stale choices from a previous file don't linger.
    if (e.removeVideos) { e.removeVideos.checked = false; e.removeVideos.disabled = true; }
    if (e.videoCompression) { e.videoCompression.value = 'none'; e.videoCompression.disabled = true; }
    if (e.removeVideosWarning) e.removeVideosWarning.style.display = 'none';
    if (e.ffmpegWarning) e.ffmpegWarning.style.display = 'none';
    state.options.removeVideos = false;
    state.options.videoCompression = 'none';
    return;
  }

  // setOptionsEnabled() deliberately skips the video controls (they depend on
  // the deck having videos), so enable them here.
  if (e.removeVideos) e.removeVideos.disabled = false;
  if (e.ffmpegWarning) e.ffmpegWarning.style.display = state.ffmpegAvailable ? 'none' : '';
  syncVideoCompressionEnabled();
}

/**
 * The MP4-compression select is usable only when ffmpeg exists AND
 * "Remove videos" is not ticked (removal makes compression moot).
 */
function syncVideoCompressionEnabled() {
  const e = els();
  if (!e.videoCompression) return;
  const removing = !!(e.removeVideos && e.removeVideos.checked);
  e.videoCompression.disabled = removing || !state.ffmpegAvailable;
}

/**
 * The target-quality (DPI) select is usable only when "Resize to on-slide size"
 * is ticked — the DPI has no effect otherwise.
 */
function syncDisplayDpiEnabled() {
  const e = els();
  if (!e.displayDpi) return;
  e.displayDpi.disabled = !(e.resizeToDisplay && e.resizeToDisplay.checked);
}

/**
 * Apply a preset's defaults to the fine-grained controls and state.
 * The user can still override any control afterwards.
 * @param {string} name - "light" | "balanced" | "aggressive"
 */
function applyPreset(name) {
  const p = PRESETS[name] || PRESETS.balanced;
  const e = els();

  if (e.quality)      { e.quality.value = p.jpegQuality; }
  if (e.qualityValue) { e.qualityValue.textContent = String(p.jpegQuality); }
  if (e.maxEdge)      { e.maxEdge.value = p.maxEdgePx; }
  if (e.convertPng)   { e.convertPng.checked = p.convertOpaquePng; }
  if (e.quantizePng)  { e.quantizePng.checked = p.quantizeTransparentPng; }

  state.options.preset = name;
  state.options.jpegQuality = p.jpegQuality;
  state.options.maxEdgePx = p.maxEdgePx;
  state.options.convertOpaquePng = p.convertOpaquePng;
  state.options.quantizeTransparentPng = p.quantizeTransparentPng;
}

/**
 * Enable or disable every control in the options panel.
 * Called with true once a file has been analysed.
 * @param {boolean} enabled
 */
export function setOptionsEnabled(enabled) {
  document.querySelectorAll('.options-panel input, .options-panel select')
    .forEach((el) => {
      // The video controls are enabled only by updateVideoOptions() (they need
      // the analysed deck to actually contain videos), so the blanket ENABLE
      // skips them. Disabling still covers them.
      if (enabled && el.closest('#video-options')) return;
      el.disabled = !enabled;
    });
  // The DPI select stays disabled until "Resize to on-slide size" is ticked,
  // even after the blanket enable above.
  if (enabled) syncDisplayDpiEnabled();
}

/**
 * Read the current control values into a CompressionOptions-shaped object
 * (matching types.go). Numbers are parsed; missing controls fall back to a
 * sensible default. Per-image overrides come from the table (state.overrides).
 * @returns {Object} options matching CompressionOptions in types.go.
 */
export function readOptions() {
  const e = els();
  const intVal = (el, dflt) => {
    const n = parseInt(el && el.value, 10);
    return isNaN(n) ? dflt : n;
  };

  return {
    preset: (e.preset && e.preset.value) || 'balanced',
    jpegQuality: intVal(e.quality, 82),
    maxEdgePx: intVal(e.maxEdge, 0),
    resizeToDisplaySize: !!(e.resizeToDisplay && e.resizeToDisplay.checked),
    displayTargetDpi: intVal(e.displayDpi, 150),
    minSizeKB: intVal(e.minSize, 20),
    convertOpaquePng: !!(e.convertPng && e.convertPng.checked),
    quantizeTransparentPng: !!(e.quantizePng && e.quantizePng.checked),
    useWebp: !!(e.useWebp && e.useWebp.checked),
    removeUnusedMedia: !!(e.removeUnused && e.removeUnused.checked),
    // Font removal is per-family from the Fonts tab (state.options.removeFontTypefaces).
    stripEmbeddedFonts: false,
    removeFontTypefaces: (state.options.removeFontTypefaces || []).slice(),
    removeVideos: !!(e.removeVideos && e.removeVideos.checked),
    videoCompression: (e.videoCompression && e.videoCompression.value) || 'none',
    replaceOriginal: selectedOutputMode(e.outputMode) === 'replace',
    perImageOverrides: { ...state.overrides },
  };
}
