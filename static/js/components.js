// components.js — Reusable UI components: toast notifications and confirm dialogs.

/**
 * Show a toast notification at the bottom-right of the screen.
 * Auto-removes after 3 seconds. Type is "success" or "error".
 */
export function showToast(message, type) {
  const container = document.getElementById("toast-container");
  if (!container) return;
  const el = document.createElement("div");
  el.className = "toast toast-" + (type || "success");
  el.textContent = message;
  container.appendChild(el);
  // Auto-remove after 3s with a fade-out animation.
  setTimeout(() => {
    el.classList.add("removing");
    setTimeout(() => { if (el.parentNode) el.parentNode.removeChild(el); }, 220);
  }, 3000);
}

/**
 * Show a confirmation dialog with Confirm/Cancel buttons.
 * Calls onYes() if the user confirms.
 */
export function showConfirm(message, onYes) {
  const overlay = document.createElement("div");
  overlay.className = "confirm-overlay";

  const box = document.createElement("div");
  box.className = "confirm-box";

  const p = document.createElement("p");
  p.textContent = message;
  box.appendChild(p);

  const row = document.createElement("div");
  row.className = "btn-row";

  const yesBtn = document.createElement("button");
  yesBtn.className = "btn btn-primary";
  yesBtn.textContent = "Confirm";

  const noBtn = document.createElement("button");
  noBtn.className = "btn btn-outline";
  noBtn.textContent = "Cancel";

  row.appendChild(noBtn);
  row.appendChild(yesBtn);
  box.appendChild(row);
  overlay.appendChild(box);
  document.body.appendChild(overlay);

  // Close on button click or overlay background click.
  yesBtn.onclick = () => { document.body.removeChild(overlay); onYes(); };
  noBtn.onclick = () => { document.body.removeChild(overlay); };
  overlay.addEventListener("click", (e) => {
    if (e.target === overlay) document.body.removeChild(overlay);
  });
}

/**
 * Drive the top-bar progress bar for an upload (web edition: decks are
 * uploaded before they can be analysed or compressed). Shows the bar,
 * sets its fill to pct (0–100) and its labels. Hiding it again is done by
 * the caller's running-UI toggle.
 * @param {string} phase - Left label, e.g. "Uploading deck.pptx…".
 * @param {number} pct - Fill percentage.
 * @param {string} [counts] - Right label, e.g. "3 / 12" or "45%".
 */
export function showUploadProgress(phase, pct, counts) {
  const section = document.getElementById('progress-section');
  if (section) section.style.display = '';
  const fill = document.getElementById('progress-fill');
  if (fill) fill.style.width = Math.max(0, Math.min(100, Math.round(pct))) + '%';
  const phaseEl = document.getElementById('progress-phase');
  if (phaseEl) phaseEl.textContent = phase;
  const saved = document.getElementById('progress-saved');
  if (saved) saved.textContent = '';
  const countsEl = document.getElementById('progress-counts');
  if (countsEl) countsEl.textContent = counts || '';
}
