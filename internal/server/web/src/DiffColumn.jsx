import React, { useState } from "react";
import { fileTypeIcon, statusColor, lineNumberOf } from "./rows.js";

function severityChipsInline(counts) {
  return ["critical", "warning", "nit", "info"]
    .filter((sev) => counts[sev] > 0)
    .map((sev) => (
      <span key={sev} className="rail-chip"><span className={`sev-dot sev-${sev}`} />{counts[sev]}</span>
    ));
}

function LayerContextStrip({ walkthrough, activeLayer }) {
  const layer = (walkthrough?.layers || []).find((l) => l.key === activeLayer);
  const label = activeLayer === "overview" ? "Overview" : activeLayer === "security" ? "Security" : layer?.label || "";
  const description = activeLayer === "overview"
    ? "The whole working-tree diff across all files, in reading order."
    : activeLayer === "security"
      ? "Security findings and hunks touching auth, input, and permission surfaces."
      : layer?.description || "";
  return (
    <div className="layer-context-strip">
      <span className="strip-label">{label}</span>
      <span className="strip-description">{description}</span>
    </div>
  );
}

function FindingBody({ finding }) {
  const paragraphs = String(finding.body || "").split(/(?=Why:|Suggested fix:)/).filter(Boolean);
  return (
    <div className="finding-body">
      {paragraphs.map((p, i) => <p key={i}>{p}</p>)}
    </div>
  );
}

function CommentComposer({ draft, onDraft, onSave, onCancel, label }) {
  return (
    <div className="comment-composer">
      <div className="composer-label">{label}</div>
      <textarea
        autoFocus
        value={draft}
        placeholder="Leave a comment"
        onChange={(e) => onDraft(e.target.value)}
      />
      <div className="composer-actions">
        <button className="composer-save" onClick={onSave}>Save</button>
        <button className="composer-cancel" onClick={onCancel}>Cancel</button>
      </div>
    </div>
  );
}

/**
 * Whole diff column: layer context strip, toolbar, and the DOM row list
 * (file headers, patch cards, hunks, lines, findings, comment pins).
 * All interactivity is lifted to App via callbacks; `rows` is the pure
 * buildRows output for the active layer/filter.
 */
export function DiffColumn({
  walkthrough, rows, activeLayer, view, onViewChange,
  cursorRow, selection, onRowClick,
  viewedFiles, collapsedFiles, expandedFindings, dismissed,
  onToggleCollapse, onCollapseAll, onToggleViewed, onMarkAllViewed,
  onToggleFinding, onToggleDismissed, onCopy,
  composer, onOpenComment, onComposerDraft, onComposerSave, onComposerCancel,
  onJumpFile, fileIndex, files, searchRef, pill,
}) {
  const fileIndexSafe = Math.max(0, Math.min(files.length - 1, fileIndex));
  const [layersInfoPath, setLayersInfoPath] = useState(null);
  const selLo = Math.min(selection.anchor, selection.head);
  const selHi = Math.max(selection.anchor, selection.head);
  const selected = (i) => selection.anchor >= 0 && i >= selLo && i <= selHi && rows[i]?.type === "diff-line";

  const renderRow = (row, i) => {
    const cursor = i === cursorRow;
    const base = `row ${row.type}${cursor ? " cursor" : ""}`;
    switch (row.type) {
      case "file-header": {
        const collapsed = collapsedFiles.has(row.file.path);
        const viewed = viewedFiles.has(row.file.path);
        const layersCount = row.layersCount;
        return (
          <div key={row.id} data-row-idx={i} data-file-header={row.file.path} className={`${base} file-header${viewed ? " viewed" : ""}`}>
            <button className="fh-chevron" title={collapsed ? "Expand file" : "Collapse file"} onClick={() => onToggleCollapse(row.file.path)}>{collapsed ? "▸" : "▾"}</button>
            <span className="fh-icon" title={fileTypeIcon(row.file.path) ? row.file.status : ""}>{fileTypeIcon(row.file.path)}</span>
            <span className="fh-status-dot" title={row.file.status} style={{ background: statusColor(row.file.status) }} />
            <span className="fh-path" title={row.file.path}>{row.file.path}</span>
            {layersCount > 1 ? (
              <button className="fh-layers-chip" title="Show layers" onClick={() => setLayersInfoPath(layersInfoPath === row.file.path ? null : row.file.path)}>
                {layersCount} layers
              </button>
            ) : null}
            {layersInfoPath === row.file.path ? <span className="fh-layers-info">{row.layersNames.join(" · ")}</span> : null}
            <span className="fh-stats"><em className="add">+{row.file.additions}</em><em className="del">−{row.file.deletions}</em></span>
            <button className="fh-btn" title="Copy path" onClick={() => onCopy(row.file.path)}>⧉</button>
            <button className="fh-btn" title="Comment on this file" onClick={() => onOpenComment({ fileLevel: true, filePath: row.file.path })}>💬</button>
            <button className={`fh-btn${viewed ? " on" : ""}`} title={viewed ? "Mark unviewed (x)" : "Mark viewed (v)"} onClick={() => onToggleViewed(row.file.path, viewed)}>✓</button>
          </div>
        );
      }
      case "patch-card": {
        const p = row.patch;
        return (
          <div key={row.id} data-row-idx={i} className={`${base} patch-card`}>
            <div className="pc-summary">{p.summary}</div>
            {p.explanation ? <div className="pc-explanation">{p.explanation}</div> : null}
            <div className="pc-meta">{p.filePath} · hunk {p.hunkIndex + 1}</div>
          </div>
        );
      }
      case "hunk-header":
        return (
          <div key={row.id} data-row-idx={i} className={`${base} hunk-header`}>{row.header}</div>
        );
      case "diff-line": {
        const { line } = row;
        const sign = line.kind === "add" ? "+" : line.kind === "del" ? "-" : " ";
        return (
          <div key={row.id} data-row-idx={i} className={`${base} diff-line kind-${line.kind}${selected(i) ? " selected" : ""}`}>
            <span className="gutter old">{line.oldNumber || ""}</span>
            <span className="gutter new">{line.newNumber || ""}</span>
            <span className="sign">{sign}</span>
            <pre className="code">{line.text}</pre>
          </div>
        );
      }
      case "finding-collapsed":
      case "finding-stub": {
        const { finding } = row;
        const dismissed = row.type === "finding-stub" || row.dismissed;
        return (
          <div key={row.id} data-row-idx={i} className={`${base} finding-row${dismissed ? " dismissed" : ""}`}>
            <span className={`sev-dot sev-${finding.severity}`} />
            <span className="finding-kind">{finding.kind}</span>
            <span className="finding-title">{finding.title}</span>
            {dismissed ? <span className="finding-restore-hint">dismissed — click or d to restore</span> : null}
          </div>
        );
      }
      case "finding-expanded": {
        const { finding } = row;
        return (
          <div key={row.id} data-row-idx={i} className={`${base} finding-card sev-border-${finding.severity}`}>
            <div className="finding-head">
              <span className={`sev-dot sev-${finding.severity}`} />
              <span className="finding-sev">{finding.severity}</span>
              <span className="finding-kind">{finding.kind}</span>
              <span className="finding-title strong">{finding.title}</span>
            </div>
            <FindingBody finding={finding} />
            {finding.suggestion ? (
              <div className="suggestion-block">
                <code>{finding.suggestion}</code>
                <button onClick={() => onCopy(finding.suggestion)}>Copy</button>
              </div>
            ) : null}
            <div className="finding-actions">
              <button onClick={() => onToggleDismissed(finding.id)}>Dismiss</button>
            </div>
          </div>
        );
      }
      case "comment-pin":
        return (
          <div key={row.id} data-row-idx={i} className={`${base} comment-pin`}>
            <span className="pin-range">💬 L{row.comment.startLine}–{row.comment.endLine}</span>
            <span className="pin-body">{row.comment.body}</span>
          </div>
        );
      default:
        return null;
    }
  };

  const composerRowId = composer ? composer.anchorRowId : null;

  return (
    <section className="diff-column">
      <LayerContextStrip walkthrough={walkthrough} activeLayer={activeLayer} />
      <div className="diff-toolbar">
        <div className="segmented" role="tablist" aria-label="View mode">
          <button className={view === "diff" ? "active" : ""} onClick={() => onViewChange("diff")}>Diff</button>
          <button className={view === "files" ? "active" : ""} onClick={() => onViewChange("files")}>Files</button>
        </div>
        <button className="tb-btn" title="Previous file (p)" onClick={() => onJumpFile(-1)}>↑</button>
        <select
          className="file-picker"
          value={fileIndexSafe >= 0 && files[fileIndexSafe] ? files[fileIndexSafe].path : ""}
          onChange={(e) => {
            const idx = files.findIndex((f) => f.path === e.target.value);
            if (idx >= 0) onJumpFile(idx - fileIndexSafe);
          }}
          aria-label="File picker"
        >
          {!files.length ? <option value="">All files</option> : null}
          {files.map((f) => <option key={f.path} value={f.path}>{f.path}</option>)}
        </select>
        {files.length ? (
          <span className="file-count">File {fileIndexSafe + 1} of {files.length}</span>
        ) : (
          <span className="file-count">All files</span>
        )}
        <button className="tb-btn" title="Next file (n)" onClick={() => onJumpFile(1)}>↓</button>
        <button className="tb-btn" title="Mark all files in this layer viewed" onClick={onMarkAllViewed}>✓ all</button>
        <button className="tb-btn" title="Collapse all files" onClick={onCollapseAll}>⊟ collapse</button>
        {pill ? <span className="analysis-pill running">{pill}</span> : null}
        <input ref={searchRef} className="search-stub" placeholder="Search (stub) — press /" onKeyDown={(e) => { if (e.key === "Enter") e.target.blur(); }} />
      </div>
      <div className="diff-scroll">
        {view === "files" ? (
          <div className="files-view">
            {files.map((f) => (
              <button
                key={f.path}
                className="files-view-row"
                onClick={() => {
                  onViewChange("diff");
                  const header = document.querySelector(`[data-file-header="${CSS.escape(f.path)}"]`);
                  if (header) header.scrollIntoView({ block: "start" });
                }}
              >
                <span className="fh-icon">{fileTypeIcon(f.path)}</span>
                <span className="fh-path">{f.path}</span>
                <span className="fh-stats"><em className="add">+{f.additions}</em><em className="del">−{f.deletions}</em></span>
              </button>
            ))}
          </div>
        ) : (
          <div className="diff-body">
            {rows.map((row, i) => {
              const node = renderRow(row, i);
              const clickable = (event) => onRowClick(row, i, event);
              const withClick = node && React.cloneElement(node, { onClick: clickable });
              const composerHere = composerRowId != null && row.id === composerRowId;
              return (
                <React.Fragment key={row.id}>
                  {withClick}
                  {composerHere ? (
                    <CommentComposer
                      label={composer.label}
                      draft={composer.draft}
                      onDraft={onComposerDraft}
                      onSave={onComposerSave}
                      onCancel={onComposerCancel}
                    />
                  ) : null}
                </React.Fragment>
              );
            })}
            {!rows.length ? <div className="diff-empty">No changes in this view.</div> : null}
          </div>
        )}
      </div>
    </section>
  );
}
