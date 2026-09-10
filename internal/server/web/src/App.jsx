import React, { useEffect, useMemo, useRef, useState } from "react";
import { isMock } from "./api.js";
import { layerStats, loadMockState, securitySummary, sessionStats } from "./state.js";
import { MOCK_PROJECTS } from "./mocks.js";
import {
  buildRows, fileLayerNames, fileLayersCount, lineNumberOf,
  nearestLineRowIndex, visibleFilesForLayer,
} from "./rows.js";
import { DiffColumn } from "./DiffColumn.jsx";
import { ShortcutsModal } from "./ShortcutsModal.jsx";

const SEVERITIES = ["critical", "warning", "nit", "info"];

function riskBadge(risk) {
  const meta = { high: ["🔴", "High", "risk-high"], medium: ["🟡", "Medium", "risk-medium"], low: ["🟢", "Low", "risk-low"] }[risk?.level] || null;
  if (!meta) return null;
  return <span className={`risk-badge ${meta[2]}`}>{meta[0]} {meta[1]}</span>;
}

function severityChips(counts) {
  return SEVERITIES.filter((sev) => counts[sev] > 0).map((sev) => (
    <span key={sev} className="rail-chip"><span className={`sev-dot sev-${sev}`} />{counts[sev]}</span>
  ));
}

function ProjectRail({ projects, activeProject, onSelect }) {
  return (
    <nav id="project-rail" aria-label="Projects">
      <div id="project-tabs">
        {projects.map((project) => (
          <button
            key={project.id}
            className={`project-tab${project.id === activeProject?.id ? " active" : ""}`}
            title={project.repoPath}
            onClick={() => onSelect(project)}
          >
            <span className="tab-repo">{project.repo}</span>
            {project.dirty ? <span className="tab-dirty">dirty</span> : null}
          </button>
        ))}
      </div>
      <button id="tab-add" title="Add project">+</button>
    </nav>
  );
}

function WalkthroughHeader({ walkthrough, project, pill }) {
  const status = project?.walkthrough?.status || "";
  const pillText = pill || { running: "analyzing…", scheduled: "scheduled", failed: "failed — retry" }[status] || "";
  const generated = walkthrough?.generatedAt ? new Date(walkthrough.generatedAt) : null;
  return (
    <header id="walkthrough-header">
      {riskBadge(walkthrough?.risk)}
      <span id="risk-rationale" title={walkthrough?.risk?.rationale || ""}>{walkthrough?.risk?.rationale || ""}</span>
      <span id="model-chip">{walkthrough ? `${walkthrough.backend} · ${walkthrough.model}` : ""}</span>
      <span id="generated-at">{generated ? `generated ${generated.toLocaleString()}` : ""}</span>
      <button id="analyze-btn" className="secondary">⟳ Analyze</button>
      {walkthrough?.truncated ? <span id="analysis-pill" className="analysis-pill">truncated ⚠</span> : null}
      {!walkthrough?.truncated && pillText ? <span id="analysis-pill" className={`analysis-pill ${status}`}>{pillText}</span> : null}
    </header>
  );
}

function LayersRail({ walkthrough, activeLayer, onSelectLayer, session }) {
  const stats = useMemo(() => layerStats(walkthrough), [walkthrough]);
  const security = useMemo(() => securitySummary(walkthrough), [walkthrough]);
  const totals = sessionStats();

  return (
    <div id="layers-rail">
      <button className={`rail-entry${activeLayer === "overview" ? " active" : ""}`} title="Whole diff" onClick={() => onSelectLayer("overview")}>
        <span className="rail-icon">📊</span>
        <span className="rail-main">
          <span className="rail-label">Overview</span>
          <span className="rail-chips">
            <span className="rail-chip">+{totals.additions}</span>
            <span className="rail-chip">−{totals.deletions}</span>
            <span className="rail-chip">{totals.files} files touched</span>
            {walkthrough?.truncated ? <span className="rail-chip">truncated ⚠</span> : null}
          </span>
        </span>
      </button>
      <button className={`rail-entry${activeLayer === "security" ? " active" : ""}`} title="Security findings and touched permission surfaces" onClick={() => onSelectLayer("security")}>
        <span className="rail-icon">🛡</span>
        <span className="rail-main">
          <span className="rail-label">Security</span>
          <span className="rail-chips">
            <span className="rail-chip"><span className="sev-dot sev-warning" />{security.count} security</span>
            <span className="rail-chip">{security.surfaces} surfaces</span>
          </span>
        </span>
      </button>
      <div className="rail-divider" />
      {(walkthrough?.layers || []).map((layer) => {
        const layerStat = stats.get(layer.key) || { files: 0, counts: {} };
        return (
          <button
            key={layer.key}
            className={`rail-entry${activeLayer === layer.key ? " active" : ""}`}
            title={layer.description}
            onClick={() => onSelectLayer(layer.key)}
          >
            <span className="rail-num">{layer.order}</span>
            <span className="rail-main">
              <span className="rail-label">{layer.label}</span>
              <span className="rail-chips">
                <span className="rail-chip">{layerStat.files} files touched</span>
                {severityChips(layerStat.counts)}
              </span>
            </span>
          </button>
        );
      })}
    </div>
  );
}

function OverviewPanel({ walkthrough }) {
  const totals = sessionStats();
  const counts = { critical: 0, warning: 0, nit: 0, info: 0 };
  for (const f of walkthrough?.findings || []) counts[f.severity] = (counts[f.severity] || 0) + 1;
  return (
    <div id="overview-panel">
      <h3>Overview</h3>
      <div className="overview-risk">{riskBadge(walkthrough?.risk)}</div>
      <p className="overview-rationale">{walkthrough?.risk?.rationale || "No risk verdict yet."}</p>
      <ul className="overview-stats">
        <li>+{totals.additions} additions</li>
        <li>−{totals.deletions} deletions</li>
        <li>{totals.files} files touched</li>
        <li>{(walkthrough?.patches || []).length} patches</li>
      </ul>
      <h4>Findings by severity</h4>
      <div className="rail-chips">
        {SEVERITIES.map((sev) => (
          <span key={sev} className="rail-chip"><span className={`sev-dot sev-${sev}`} />{counts[sev] || 0} {sev}</span>
        ))}
      </div>
    </div>
  );
}

function PatchList({ walkthrough, activeLayer }) {
  const patches = (walkthrough?.patches || []).filter((p) => activeLayer === "overview" || p.layerKey === activeLayer);
  return (
    <ul id="patch-list">
      {patches.map((p) => (
        <li key={`${p.filePath}#${p.hunkIndex}`} className="patch-row" title={p.explanation || p.summary}>
          <span className="patch-path">{p.filePath}</span>
          <span className="patch-range">L{p.startLine}–{p.endLine}</span>
          <span className="patch-summary">{p.summary}</span>
        </li>
      ))}
    </ul>
  );
}

export default function App() {
  const mock = isMock();
  const [projects, setProjects] = useState([]);
  const [activeProject, setActiveProject] = useState(null);
  const [walkthrough, setWalkthrough] = useState(null);
  const [session, setSession] = useState(null);
  const [activeLayer, setActiveLayer] = useState("overview");
  const [error, setError] = useState("");

  const [viewedFiles, setViewedFiles] = useState(() => {
    try { return new Set(JSON.parse(sessionStorage.getItem("letsreview:mock:viewed") || "[]")); } catch { return new Set(); }
  });
  const [collapsedFiles, setCollapsedFiles] = useState(() => new Set());
  const [dismissed, setDismissed] = useState(() => new Set());
  const [expandedFindings, setExpandedFindings] = useState(() => new Set());
  const [comments, setComments] = useState(() => {
    try { return JSON.parse(sessionStorage.getItem("letsreview:mock:comments") || "{}"); } catch { return {}; }
  });

  const [cursorRow, setCursorRow] = useState(0);
  const [selection, setSelection] = useState({ anchor: -1, head: -1 });
  const [composer, setComposer] = useState(null);
  const [view, setView] = useState("diff");
  const [showShortcuts, setShowShortcuts] = useState(false);
  const [pill, setPill] = useState("");
  const searchRef = useRef(null);
  const pillTimer = useRef(null);

  useEffect(() => {
    if (!mock) return;
    loadMockState()
      .then((state) => {
        setProjects(state.projects);
        setActiveProject(state.activeProject);
        setWalkthrough(state.walkthrough);
        setSession(state.session);
      })
      .catch((err) => setError(err.message));
  }, [mock]);

  useEffect(() => {
    sessionStorage.setItem("letsreview:mock:viewed", JSON.stringify([...viewedFiles]));
  }, [viewedFiles]);

  useEffect(() => {
    sessionStorage.setItem("letsreview:mock:comments", JSON.stringify(comments));
  }, [comments]);

  const allFiles = useMemo(() => session?.files || [], [session]);
  const visibleFiles = useMemo(() => visibleFilesForLayer(walkthrough, allFiles, activeLayer), [walkthrough, allFiles, activeLayer]);

  const rows = useMemo(() => {
    const base = buildRows({
      files: visibleFiles,
      walkthrough,
      dismissed,
      expanded: expandedFindings,
      collapsedFiles,
      comments: Object.values(comments),
      activeLayer,
    });
    return base.map((row) => {
      if (row.type !== "file-header") return row;
      return {
        ...row,
        layersCount: fileLayersCount(walkthrough, row.file.path),
        layersNames: fileLayerNames(walkthrough, row.file.path),
      };
    });
  }, [visibleFiles, walkthrough, dismissed, expandedFindings, collapsedFiles, comments, activeLayer]);

  const fileIndex = useMemo(() => {
    let idx = 0;
    for (let i = 0; i <= Math.min(cursorRow, rows.length - 1); i++) {
      if (rows[i]?.type === "file-header") idx = visibleFiles.findIndex((f) => f.path === rows[i].file.path);
    }
    return idx;
  }, [rows, cursorRow, visibleFiles]);

  useEffect(() => {
    const el = document.querySelector(`[data-row-idx="${cursorRow}"]`);
    if (el) el.scrollIntoView({ block: "nearest" });
  }, [cursorRow, rows]);

  const setCursor = (i) => setCursorRow(Math.max(0, Math.min(rows.length - 1, i)));

  // Functional update: rapid/synthetic keydowns must not regress to a stale
  // closure value before React re-renders.
  const moveCursor = (delta) => setCursorRow((c) => Math.max(0, Math.min(rows.length - 1, c + delta)));

  function jumpFile(delta) {
    let target = -1;
    if (delta > 0) {
      for (let i = (cursorRow ?? 0) + 1; i < rows.length; i++) if (rows[i].type === "file-header") { target = i; break; }
    } else {
      for (let i = (cursorRow ?? 0) - 1; i >= 0; i--) if (rows[i].type === "file-header") { target = i; break; }
    }
    if (target < 0) return;
    setCursorRow(target);
    const lineIdx = nearestLineRowIndex(rows, target + 1);
    if (lineIdx != null) setSelection({ anchor: lineIdx, head: lineIdx });
  }

  function extendSelection(delta) {
    const from = selection.head >= 0 ? selection.head : (nearestLineRowIndex(rows, cursorRow) ?? cursorRow);
    let head = from + delta;
    head = nearestLineRowIndex(rows, Math.max(0, Math.min(rows.length - 1, head)));
    if (head == null) return;
    const anchor = selection.anchor >= 0 ? selection.anchor : (nearestLineRowIndex(rows, cursorRow) ?? head);
    setSelection({ anchor, head });
  }

  function cursorFile() {
    const row = rows[cursorRow];
    return row?.file || fileOfRow(cursorRow) || visibleFiles[0] || null;
  }

  function fileOfRow(i) {
    for (let k = Math.min(i, rows.length - 1); k >= 0; k--) {
      if (rows[k]?.type === "file-header") return rows[k].file;
    }
    return null;
  }

  function selectionRange() {
    if (selection.anchor < 0 || selection.head < 0) return null;
    const lo = Math.min(selection.anchor, selection.head);
    const hi = Math.max(selection.anchor, selection.head);
    const lineRows = rows.slice(lo, hi + 1).filter((r) => r.type === "diff-line");
    if (!lineRows.length) return null;
    const file = lineRows[0].file;
    const start = lineNumberOf(lineRows[0].line);
    const end = lineNumberOf(lineRows[lineRows.length - 1].line);
    return { file, startLine: Math.min(start, end), endLine: Math.max(start, end), endRowId: lineRows[lineRows.length - 1].id };
  }

  function toggleViewed(path, current) {
    setViewedFiles((prev) => {
      const next = new Set(prev);
      if (current ?? next.has(path)) next.delete(path);
      else next.add(path);
      return next;
    });
  }

  function flashPill() {
    setPill("analyzing…");
    if (pillTimer.current) clearTimeout(pillTimer.current);
    pillTimer.current = setTimeout(() => setPill(""), 1200);
  }

  function cycleProject() {
    if (!projects.length) return;
    const idx = projects.findIndex((p) => p.id === activeProject?.id);
    setActiveProject(projects[(idx + 1) % projects.length]);
  }

  function openCommentOnSelection() {
    const range = selectionRange();
    if (!range) return;
    const anchorRowId = range.endRowId;
    setComposer({
      anchorRowId,
      label: `Comment on lines ${range.startLine}–${range.endLine}`,
      filePath: range.file.path,
      startLine: range.startLine,
      endLine: range.endLine,
      fileLevel: false,
      draft: "",
    });
  }

  function openCommentOnFile(filePath) {
    setComposer({
      anchorRowId: `fh:${filePath}`,
      label: `Comment on ${filePath}`,
      filePath,
      startLine: 0,
      endLine: 0,
      fileLevel: true,
      draft: "",
    });
  }

  function saveComposer() {
    if (!composer || !composer.draft.trim()) { setComposer(null); return; }
    const key = `${composer.filePath}:${composer.startLine}:${composer.endLine}:${Date.now()}`;
    setComments((prev) => ({
      ...prev,
      [key]: {
        id: key,
        filePath: composer.filePath,
        startLine: composer.startLine,
        endLine: composer.endLine,
        body: composer.draft.trim(),
        fileLevel: composer.fileLevel,
        createdAt: new Date().toISOString(),
      },
    }));
    setComposer(null);
  }

  // Global keybindings — one handler; typing targets are ignored.
  useEffect(() => {
    const onKey = (event) => {
      const target = event.target;
      const typing = ["INPUT", "TEXTAREA", "SELECT"].includes(target?.tagName) || target?.isContentEditable;
      if (event.key === "Escape") {
        setShowShortcuts(false);
        setComposer(null);
        if (typing) target.blur();
        return;
      }
      if ((event.metaKey || event.ctrlKey) && event.key === "Enter") return;
      if (typing || event.metaKey || event.ctrlKey || event.altKey) return;

      const key = event.key;
      const lower = key.toLowerCase();
      const shift = event.shiftKey;

      if (key === "?") { event.preventDefault(); setShowShortcuts((v) => !v); return; }
      if (key === "/") { event.preventDefault(); searchRef.current?.focus(); return; }
      if (/^[0-9]$/.test(key)) {
        event.preventDefault();
        if (key === "0") { setActiveLayer("overview"); return; }
        const layer = (walkthrough?.layers || [])[Number(key) - 1];
        if (layer) setActiveLayer(layer.key);
        return;
      }
      if (lower === "enter" || key === "Enter") {
        const row = rows[cursorRow];
        if (row && (row.type === "finding-collapsed" || row.type === "finding-expanded")) {
          event.preventDefault();
          setExpandedFindings((prev) => {
            const next = new Set(prev);
            if (next.has(row.finding.id)) next.delete(row.finding.id);
            else next.add(row.finding.id);
            return next;
          });
        }
        return;
      }
      if (key === "ArrowDown" || key === "ArrowUp") {
        event.preventDefault();
        if (shift) extendSelection(key === "ArrowDown" ? 1 : -1);
        else moveCursor(key === "ArrowDown" ? 1 : -1);
        return;
      }
      if (lower === "j") { event.preventDefault(); moveCursor(1); return; }
      if (lower === "k") { event.preventDefault(); moveCursor(-1); return; }
      if (lower === "n") { event.preventDefault(); jumpFile(1); return; }
      if (lower === "p") {
        event.preventDefault();
        if (shift) cycleProject();
        else jumpFile(-1);
        return;
      }
      if (lower === "v" && !shift) {
        event.preventDefault();
        const file = cursorFile();
        if (file) toggleViewed(file.path, viewedFiles.has(file.path));
        return;
      }
      if (lower === "x") {
        event.preventDefault();
        const file = cursorFile();
        if (file) setViewedFiles((prev) => { const next = new Set(prev); next.delete(file.path); return next; });
        return;
      }
      if (lower === "d") {
        event.preventDefault();
        const row = rows[cursorRow];
        if (row && (row.type === "finding-collapsed" || row.type === "finding-expanded" || row.type === "finding-stub")) {
          setDismissed((prev) => {
            const next = new Set(prev);
            if (next.has(row.finding.id)) next.delete(row.finding.id);
            else next.add(row.finding.id);
            return next;
          });
        }
        return;
      }
      if (lower === "c") {
        event.preventDefault();
        openCommentOnSelection();
        return;
      }
      if (lower === "r") {
        event.preventDefault();
        flashPill();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  });

  if (!mock) {
    return (
      <main className="app">
        <section className="content">
          <div className="spa-note">SPA shell — live mode wiring lands in the parity task. Append ?mock=1 for the mock walkthrough.</div>
        </section>
      </main>
    );
  }

  const onRowClick = (row, i, event) => {
    setCursor(i);
    if (row.type === "diff-line") {
      if (event.shiftKey && selection.anchor >= 0) setSelection({ anchor: selection.anchor, head: i });
      else setSelection({ anchor: i, head: i });
      return;
    }
    if (row.type === "finding-collapsed" || row.type === "finding-expanded") {
      setExpandedFindings((prev) => {
        const next = new Set(prev);
        if (next.has(row.finding.id)) next.delete(row.finding.id);
        else next.add(row.finding.id);
        return next;
      });
      return;
    }
    if (row.type === "finding-stub") {
      setDismissed((prev) => { const next = new Set(prev); next.delete(row.finding.id); return next; });
    }
  };

  return (
    <main className="app">
      <ProjectRail projects={projects} activeProject={activeProject} onSelect={setActiveProject} />
      <section className="content">
        <WalkthroughHeader walkthrough={walkthrough} project={activeProject} pill={pill} />
        <div className="split">
          <aside id="file-panel" aria-label="Layers">
            <LayersRail walkthrough={walkthrough} activeLayer={activeLayer} onSelectLayer={(key) => { setActiveLayer(key); setCursorRow(0); }} session={session} />
            {activeLayer === "overview" ? <OverviewPanel walkthrough={walkthrough} /> : <PatchList walkthrough={walkthrough} activeLayer={activeLayer} />}
          </aside>
          <DiffColumn
            walkthrough={walkthrough}
            rows={rows}
            activeLayer={activeLayer}
            view={view}
            onViewChange={setView}
            cursorRow={cursorRow}
            selection={selection}
            onRowClick={onRowClick}
            viewedFiles={viewedFiles}
            collapsedFiles={collapsedFiles}
            expandedFindings={expandedFindings}
            dismissed={dismissed}
            onToggleCollapse={(path) => setCollapsedFiles((prev) => { const next = new Set(prev); if (next.has(path)) next.delete(path); else next.add(path); return next; })}
            onCollapseAll={() => setCollapsedFiles(new Set(visibleFiles.map((f) => f.path)))}
            onToggleViewed={toggleViewed}
            onMarkAllViewed={() => setViewedFiles(new Set([...viewedFiles, ...visibleFiles.map((f) => f.path)]))}
            onToggleFinding={(id) => setExpandedFindings((prev) => { const next = new Set(prev); if (next.has(id)) next.delete(id); else next.add(id); return next; })}
            onToggleDismissed={(id) => setDismissed((prev) => { const next = new Set(prev); if (next.has(id)) next.delete(id); else next.add(id); return next; })}
            onCopy={(text) => navigator.clipboard && navigator.clipboard.writeText(text)}
            composer={composer}
            onOpenComment={openCommentOnFile}
            onComposerDraft={(draft) => setComposer((c) => ({ ...c, draft }))}
            onComposerSave={saveComposer}
            onComposerCancel={() => setComposer(null)}
            onJumpFile={jumpFile}
            fileIndex={fileIndex}
            files={visibleFiles}
            searchRef={searchRef}
            pill={pill}
          />
        </div>
        <ShortcutsModal open={showShortcuts} onClose={() => setShowShortcuts(false)} />
      </section>
    </main>
  );
}
