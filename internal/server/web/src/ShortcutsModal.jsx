import React from "react";

const SHORTCUTS = [
  ["?", "Shortcuts modal"],
  ["J / K", "Move cursor down/up (all row types)"],
  ["↓ / ↑", "Move cursor down/up"],
  ["Shift+↓ / Shift+↑", "Extend line selection"],
  ["N", "Next file header"],
  ["P", "Previous file header"],
  ["Shift+P", "Cycle to next project"],
  ["V", "Toggle viewed on cursor file"],
  ["X", "Clear viewed on cursor file"],
  ["Enter", "Expand/collapse finding at cursor"],
  ["D", "Dismiss/restore finding at cursor"],
  ["C", "Comment on the selected lines"],
  ["1–9", "Jump to layer 1–9"],
  ["0", "Overview (whole diff)"],
  ["R", "Re-analyze (mock: pill flash)"],
  ["/", "Focus search (stub)"],
  ["Esc", "Close modal / cancel composer"],
];

export function ShortcutsModal({ open, onClose }) {
  if (!open) return null;
  return (
    <section className="modal visible" aria-label="Keyboard shortcuts" onClick={onClose}>
      <div className="modal-dialog shortcuts-dialog" onClick={(e) => e.stopPropagation()}>
        <div className="modal-header">
          <strong>Keyboard shortcuts</strong>
          <button className="secondary" onClick={onClose}>Close</button>
        </div>
        <div className="shortcut-grid">
          {SHORTCUTS.map(([keys, label]) => (
            <span key={keys}><kbd>{keys}</kbd> {label}</span>
          ))}
        </div>
      </div>
    </section>
  );
}
