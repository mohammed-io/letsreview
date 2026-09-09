import React, { useEffect, useMemo, useState } from "react";
import { isMock } from "./api.js";
import { layerStats, loadMockState, securitySummary } from "./state.js";

const SEVERITIES = ["critical", "warning", "nit", "info"];

function riskBadge(risk) {
  const meta = { high: ["🔴", "High", "risk-high"], medium: ["🟡", "Medium", "risk-medium"], low: ["🟢", "Low", "risk-low"] }[risk?.level] || null;
  if (!meta) return null;
  return <span className={`risk-badge ${meta[2]}`}>{meta[0]} {meta[1]}</span>;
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

function WalkthroughHeader({ walkthrough, project }) {
  const status = project?.walkthrough?.status || "";
  const pill = { running: "analyzing…", scheduled: "scheduled", failed: "failed — retry" }[status] || "";
  const generated = walkthrough?.generatedAt ? new Date(walkthrough.generatedAt) : null;
  return (
    <header id="walkthrough-header">
      {riskBadge(walkthrough?.risk)}
      <span id="risk-rationale" title={walkthrough?.risk?.rationale || ""}>{walkthrough?.risk?.rationale || ""}</span>
      <span id="model-chip">{walkthrough ? `${walkthrough.backend} · ${walkthrough.model}` : ""}</span>
      <span id="generated-at">{generated ? `generated ${generated.toLocaleString()}` : ""}</span>
      <button id="analyze-btn" className="secondary">⟳ Analyze</button>
      {walkthrough?.truncated ? <span id="analysis-pill" className="analysis-pill">truncated ⚠</span> : null}
      {!walkthrough?.truncated && pill ? <span id="analysis-pill" className={`analysis-pill ${status}`}>{pill}</span> : null}
    </header>
  );
}

function severityChips(counts) {
  return SEVERITIES.filter((sev) => counts[sev] > 0).map((sev) => (
    <span key={sev} className="rail-chip"><span className={`sev-dot sev-${sev}`} />{counts[sev]}</span>
  ));
}

function LayersRail({ walkthrough, activeLayer, onSelectLayer, session }) {
  const stats = useMemo(() => layerStats(walkthrough), [walkthrough]);
  const security = useMemo(() => securitySummary(walkthrough), [walkthrough]);
  const stats_ = state_stats(walkthrough);
  const totalFiles = stats_.files;

  return (
    <div id="layers-rail">
      <button className={`rail-entry${activeLayer === "overview" ? " active" : ""}`} title="Whole diff">
        <span className="rail-icon">📊</span>
        <span className="rail-main">
          <span className="rail-label">Overview</span>
          <span className="rail-chips">
            <span className="rail-chip">+{walkthrough ? totalFiles.additions : 0}</span>
            <span className="rail-chip">−{walkthrough ? totalFiles.deletions : 0}</span>
            <span className="rail-chip">{totalFiles.files} files</span>
            {walkthrough?.truncated ? <span className="rail-chip">truncated ⚠</span> : null}
          </span>
        </span>
      </button>
      <button className={`rail-entry${activeLayer === "security" ? " active" : ""}`} title="Security findings and touched permission surfaces">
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
                <span className="rail-chip">{layerStat.files} files</span>
                {severityChips(layerStat.counts)}
              </span>
            </span>
          </button>
        );
      })}
    </div>
  );
}

function state_stats(walkthrough) {
  const files = walkthrough?.patches ? new Set(walkthrough.patches.map((p) => p.filePath)) : new Set();
  return { files: files.size, additions: window.MOCK_SESSION?.stats?.additions ?? 0, deletions: window.MOCK_SESSION?.stats?.deletions ?? 0 };
}

function PatchList({ walkthrough, activeLayer }) {
  const patches = (walkthrough?.patches || []).filter((p) => activeLayer === "overview" || p.layerKey === activeLayer);
  if (activeLayer === "security") {
    const sec = new Set((walkthrough?.findings || []).filter((f) => f.kind === "security").map((f) => f.filePath));
    return (
      <ul id="patch-list">
        {(walkthrough?.findings || []).filter((f) => f.kind === "security").map((f) => (
          <li key={f.id} className="patch-row">
            <span className="patch-path">{f.filePath}</span>
            <span className="patch-range">L{f.startLine}–{f.endLine}</span>
            <span className="patch-summary">{f.title}</span>
          </li>
        ))}
        {sec.size === 0 ? <li className="patch-empty">No security findings.</li> : null}
      </ul>
    );
  }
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

  useEffect(() => {
    if (!mock) return; // live API wiring lands in the parity task
    loadMockState()
      .then((state) => {
        setProjects(state.projects);
        setActiveProject(state.activeProject);
        setWalkthrough(state.walkthrough);
        setSession(state.session);
      })
      .catch((err) => setError(err.message));
  }, [mock]);

  if (!mock) {
    return (
      <main className="app">
        <section className="content">
          <div className="spa-note">SPA shell — live mode wiring lands in the parity task. Append ?mock=1 for the mock walkthrough.</div>
        </section>
      </main>
    );
  }

  return (
    <main className="app">
      <ProjectRail projects={projects} activeProject={activeProject} onSelect={setActiveProject} />
      <section className="content">
        <WalkthroughHeader walkthrough={walkthrough} project={activeProject} />
        <div className="split">
          <aside id="file-panel" aria-label="Layers">
            <LayersRail walkthrough={walkthrough} activeLayer={activeLayer} onSelectLayer={setActiveLayer} session={session} />
            <PatchList walkthrough={walkthrough} activeLayer={activeLayer} />
          </aside>
          <section className="diff-area">
            <div className="diff-placeholder">
              {error ? <p className="text-danger">{error}</p> : (
                <>
                  <p>Diff column lands in the React parity task.</p>
                  <p className="muted">{walkthrough ? `${walkthrough.patches.length} patches across ${walkthrough.layers.length} layers are loaded.` : "Loading mock walkthrough…"}</p>
                </>
              )}
            </div>
          </section>
        </div>
      </section>
    </main>
  );
}
