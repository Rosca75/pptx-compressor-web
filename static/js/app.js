// app.js — Entry point: imports all modules and initializes the application.
// This is the only file loaded by index.html via <script type="module">.

import { initAnalyze } from './analyze.js';
import { initOptions } from './options.js';
import { initCompress } from './compress.js';
import { initTabs } from './tabs.js';
import { initFonts } from './fonts.js';
import { initBatch } from './batch.js';

/** Initialize all application modules once the DOM is ready. */
document.addEventListener('DOMContentLoaded', () => {
  initOptions();   // Wire up the options panel controls.
  initBatch();     // Wire up the Single/Folder mode switch (sets initial UI).
  initAnalyze();   // Wire up file picker + Analyze button.
  initCompress();  // Wire up Compress/Cancel + progress polling.
  initTabs();      // Wire up the Images/Videos/Fonts tab buttons.
  initFonts();     // Wire up the Fonts tab "select all".

  // Render Feather icons (replaces <i data-feather="..."> with SVGs).
  if (typeof feather !== 'undefined') feather.replace();
});
