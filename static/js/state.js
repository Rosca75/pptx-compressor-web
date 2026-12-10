// state.js — Single source of truth for all shared application state.
// Other modules import and read/write this object directly. Never store
// shared state as module-level variables in other files.

/** Global application state shared across all modules. */
export const state = {
  /**
   * The .pptx chosen with the browser file picker (a File; null before
   * selection). Browsers never reveal the full local path, so the UI shows
   * pptxName instead.
   */
  pptxFile: null,

  /** Display name of the chosen .pptx (null before selection). */
  pptxName: null,

  /**
   * Server id of the uploaded copy of pptxFile (null until Analyze uploads
   * it). Compress reuses the uploaded copy; a new selection clears it.
   */
  fileId: null,

  /** Latest AnalysisResult from AnalyzePptx (null before first analysis). */
  analysis: null,

  /**
   * Whether the backend found an ffmpeg executable (from the latest
   * AnalysisResult). Gates the MP4 video-compression control.
   */
  ffmpegAvailable: false,

  /** Which category tab is active in the main area: 'images' | 'videos' | 'fonts'. */
  activeTab: 'images',

  /**
   * Which top-level mode is active: 'single' (compress one .pptx) or 'folder'
   * (batch-compress every .pptx in a chosen folder). Drives which picker the
   * "Open…" button uses and which flow Analyze/Compress run.
   */
  mode: 'single',

  /** Name of the folder chosen in batch mode (null before selection). */
  folderName: null,

  /**
   * The folder's files, from the browser's folder picker: one
   * { file: File, path: 'sub/deck.pptx' (relative to the folder), bytes }
   * per file. Empty before selection.
   */
  folderFiles: [],

  /**
   * Decks of the current folder already uploaded to the server, keyed by
   * relative path, value = size. A re-run with other settings does not
   * upload them again. Cleared when another folder is chosen.
   */
  batchUploaded: {},

  /** Upload failures of the current batch run: relative path -> message. */
  batchUploadErrors: {},

  /** Whether the folder scan should include subfolders. */
  recursive: false,

  /** Latest FolderScanResult from ScanFolder (null before first scan). */
  folderScan: null,

  /** Latest BatchProgressResult from GetBatchProgress (null before first batch run). */
  batchProgress: null,

  /**
   * Whether the right-hand Configuration panel is shown. Hidden by default;
   * toggled by the edge bar on the right border of the window or the x in the
   * panel header (see options.js). Not persisted between launches.
   */
  configVisible: false,

  /**
   * Which Configuration panel sections are expanded, keyed by the section's
   * data-section name. All collapsed on every launch; kept for the session
   * only (never persisted).
   */
  configSectionsOpen: { general: false, images: false, videos: false },

  /**
   * True while a compression run (single or batch) is in progress. Used to
   * keep the Compress button hidden during a run (Cancel takes its place).
   */
  running: false,

  /**
   * True while a deck is being uploaded (Analyze in single mode, Compress in
   * folder mode). Open… and Analyze are disabled meanwhile.
   */
  uploading: false,

  /** Aborts the upload in progress (set while uploading; Cancel calls it). */
  uploadAbort: null,

  /** Interval timer ID for polling compression progress (null when idle). */
  pollTimer: null,

  /** Latest ProgressResult from GetProgress (null before first run). */
  progress: null,

  /**
   * Per-image action overrides keyed by part name, e.g.
   * { "ppt/media/image3.png": "skip" }. Sent as options.perImageOverrides.
   * Also holds the per-video choices from the Videos tab (same map, keyed by
   * the video's part name), e.g. { "ppt/media/media1.mp4": "remove" }.
   */
  overrides: {},

  /** Current values of the options panel (mirrors CompressionOptions). */
  options: {
    preset: 'balanced',
    jpegQuality: 82,
    maxEdgePx: 0,
    resizeToDisplaySize: false,
    displayTargetDpi: 150,
    minSizeKB: 20,
    convertOpaquePng: true,
    quantizeTransparentPng: true,
    useWebp: false,
    removeUnusedMedia: true,
    stripEmbeddedFonts: false,
    /** Embedded font families to strip, by typeface name (set from the Fonts tab). */
    removeFontTypefaces: [],
    removeVideos: false,
    videoCompression: 'none',
  },
};
