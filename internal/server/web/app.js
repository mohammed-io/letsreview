const state = {
  projects: [],
  activeProject: null,
  walkthrough: null,
  activeLayer: "overview",
  projectID: new URLSearchParams(window.location.search).get("project"),
  sessions: [],
  activeSession: null,
  activeFile: null,
  codeLineCount: 0,
  flatLines: [],
  selected: { start: 0, end: 0 },
  liveData: null,
  pollInterval: null,
  creatingSession: null,
  inlineReviewOpen: false,
  pendingReviewOpen: false,
  viewedFiles: new Set(),
  focusedCommentIndex: -1,
  explanations: [],
  explanationPollInterval: null,
  motionCount: "",
  focusZone: "diff",
  dismissed: new Set(),
  expandedFindings: new Set(),
  cursorRow: null,
};

const MOCK = new URLSearchParams(window.location.search).has("mock");

let rowsDirty = true;
let lastFeedbackCount = -1;
const patchMeasureCache = new Map();

const els = {
  repo: document.querySelector("#repo-label"),
  title: document.querySelector("#session-title"),
  summary: document.querySelector("#session-summary"),
  statFiles: document.querySelector("#stat-files"),
  statAdd: document.querySelector("#stat-add"),
  statDel: document.querySelector("#stat-del"),
  files: document.querySelector("#files"),
  activeFile: document.querySelector("#active-file"),
  diffArea: document.querySelector(".diff-area"),
  canvas: document.querySelector("#diff-canvas"),
  explain: document.querySelector("#explain-selection"),
  explanation: document.querySelector("#explanation"),
  feedback: document.querySelector("#feedback"),
  closeFeedback: document.querySelector("#close-feedback"),
  inlineReview: document.querySelector("#inline-review"),
  inlineReviewTitle: document.querySelector("#inline-review-title"),
  commentList: document.querySelector("#comment-list"),
  saveFeedback: document.querySelector("#save-feedback"),
  commentsModal: document.querySelector("#comments-modal"),
  closeCommentsModal: document.querySelector("#close-comments-modal"),
  fileCommentList: document.querySelector("#file-comment-list"),
  clearSession: document.querySelector("#clear-session"),
  agentPayloadModal: document.querySelector("#agent-payload-modal"),
  closeAgentPayload: document.querySelector("#close-agent-payload"),
  payload: document.querySelector("#agent-payload"),
  viewedFile: document.querySelector("#viewed-file"),
  metricComments: document.querySelector("#metric-comments"),
  metricDrafts: document.querySelector("#metric-drafts"),
  metricViewed: document.querySelector("#metric-viewed"),
  panelAddComment: document.querySelector("#panel-add-comment"),
  panelSubmitReview: document.querySelector("#panel-submit-review"),
  reviewCommentList: document.querySelector("#review-comment-list"),
  reviewSection: document.querySelector(".review-section.grow"),
  showShortcuts: document.querySelector("#show-shortcuts"),
  shortcutsModal: document.querySelector("#shortcuts-modal"),
  closeShortcuts: document.querySelector("#close-shortcuts"),
  projectTabs: document.querySelector("#project-tabs"),
  riskBadge: document.querySelector("#risk-badge"),
  riskRationale: document.querySelector("#risk-rationale"),
  modelChip: document.querySelector("#model-chip"),
  generatedAt: document.querySelector("#generated-at"),
  analyzeBtn: document.querySelector("#analyze-btn"),
  analysisPill: document.querySelector("#analysis-pill"),
  fileList: document.querySelector("#file-list"),
};

{
  const shortcut = els.saveFeedback.querySelector(".shortcut");
  const mod = (navigator.platform.includes("Mac") ? "⌘" : "Ctrl") + " + Enter";
  if (shortcut) shortcut.textContent = mod;
  document.querySelectorAll(".mod-enter").forEach((node) => { node.textContent = mod; });
}

const ctx = els.canvas.getContext("2d");
const canvasTheme = {
  bg: "#0d1117",
  border: "#30363d",
  gutter: "#161b22",
  gutterText: "#6e7681",
  text: "#c9d1d9",
  muted: "#8b949e",
  hunkBg: "#0d419d26",
  hunkText: "#58a6ff",
  addBg: "#033a16",
  addGutter: "#0f5323",
  addText: "#aff5b4",
  delBg: "#67060c",
  delGutter: "#78191b",
  delText: "#ffdcd7",
  selected: "#f2cc6033",
  selectedBorder: "#f2cc60",
  string: "#a5d6ff",
  keyword: "#ff7b72",
  number: "#79c0ff",
  type: "#d2a8ff",
};
const rowHeight = 21;
const gutterWidth = 98;
const codePadding = 18;
let scrollY = 0;
let commentMarkers = [];

const storageKey = (name) => `letsreview:${state.projectID || "default"}:${name}`;

function readStoredState() {
  try {
    return JSON.parse(sessionStorage.getItem(storageKey("state")) || "{}");
  } catch {
    return {};
  }
}

function writeStoredState(values = {}) {
  const current = readStoredState();
  sessionStorage.setItem(storageKey("state"), JSON.stringify({ ...current, ...values }));
}

function draftKey() {
  const range = selectedLineRange() || { start: 0, end: 0 };
  const start = Math.min(range.start, range.end);
  const end = Math.max(range.start, range.end);
  return storageKey(`draft:${state.activeFile?.path || "none"}:${start}:${end}`);
}

function clearProjectStorage() {
  Object.keys(sessionStorage)
    .filter((key) => key.startsWith(`letsreview:${state.projectID || "default"}:`))
    .forEach((key) => sessionStorage.removeItem(key));
}

async function api(path, options = {}) {
  const response = await fetch(scopedApiPath(path), {
    headers: { "Content-Type": "application/json", ...(options.headers || {}) },
    ...options,
  });
  const body = await response.json();
  if (!response.ok) throw new Error(body.error || "Request failed");
  return body;
}

function scopedApiPath(path) {
  if (!state.projectID || !path.startsWith("/api/")) return path;
  return path.replace("/api", `/api/projects/${encodeURIComponent(state.projectID)}`);
}

function tokenColor(token) {
  if (/^(func|const|var|type|return|if|else|case|switch|for|range|package|import)\b/.test(token)) return canvasTheme.keyword;
  if (/^["'`]/.test(token)) return canvasTheme.string;
  if (/^\d+$/.test(token)) return canvasTheme.number;
  if (/^(true|false|nil|null|undefined)$/.test(token)) return canvasTheme.number;
  if (/^[A-Z][A-Za-z0-9_]+$/.test(token)) return canvasTheme.type;
  return canvasTheme.text;
}

function resizeCanvas() {
  const rect = els.canvas.getBoundingClientRect();
  const scale = window.devicePixelRatio || 1;
  els.canvas.width = Math.max(1, Math.floor(rect.width * scale));
  els.canvas.height = Math.max(1, Math.floor(rect.height * scale));
  ctx.setTransform(scale, 0, 0, scale, 0, 0);
  cssVarCache.clear();
  renderDiff();
}

function flatten(file) {
  return file.hunks.flatMap((hunk) => [
    { kind: "hunk", text: hunk.header, oldNumber: "", newNumber: "" },
    ...hunk.lines,
  ]);
}

function renderDiff() {
  const rect = els.canvas.getBoundingClientRect();
  commentMarkers = [];
  ctx.save();
  ctx.setTransform(1, 0, 0, 1, 0, 0);
  ctx.clearRect(0, 0, els.canvas.width, els.canvas.height);
  ctx.restore();
  ctx.clearRect(0, 0, rect.width, rect.height);
  ctx.fillStyle = canvasTheme.bg;
  ctx.fillRect(0, 0, rect.width, rect.height);
  ctx.font = "13px ui-monospace, SFMono-Regular, Menlo, monospace";
  ctx.textBaseline = "middle";

  layoutRows(rect.width);
  for (let i = rowAt(scrollY); i < canvasRows.length; i++) {
    const y = rowOffsets[i] - scrollY;
    if (y > rect.height) break;
    drawCanvasRow(canvasRows[i], i, y, rect.width);
  }

  ctx.fillStyle = canvasTheme.border;
  ctx.fillRect(gutterWidth - 1, 0, 1, rect.height);

  if (state.activeFile && isFileViewed(state.activeFile) && canvasRows.length === 0) {
    ctx.fillStyle = canvasTheme.muted;
    ctx.textAlign = "center";
    ctx.fillText("Viewed", rect.width / 2, Math.max(48, rect.height / 3));
    ctx.textAlign = "left";
  }
}

function commentsForActiveFile() {
  return (state.activeSession?.feedback || []).filter((comment) => comment.filePath === state.activeFile?.path);
}

function explanationsForActiveFile() {
  return (state.explanations || []).filter((e) => e.filePath === state.activeFile?.path);
}

function commentsForRange(start, end) {
  const low = Math.min(start, end);
  const high = Math.max(start, end);
  const file = fileOfFlatIndex(low);
  return visibleComments().filter((comment) => {
    if (file && comment.filePath !== file.path) return false;
    const commentLow = Math.min(comment.startLine, comment.endLine);
    const commentHigh = Math.max(comment.startLine, comment.endLine);
    return commentLow <= high && commentHigh >= low;
  });
}

function lineNumberForRow(row) {
  const line = state.flatLines[row - 1];
  if (!line || line.kind === "hunk") return 0;
  return line.newNumber || line.oldNumber || 0;
}

function selectedRows() {
  if (!state.selected.start || !state.selected.end) return [];
  const start = Math.min(state.selected.start, state.selected.end);
  const end = Math.max(state.selected.start, state.selected.end);
  return state.flatLines.slice(start - 1, end).map((_, offset) => start + offset);
}

function selectedLineRange() {
  const numbers = selectedRows().map(lineNumberForRow).filter(Boolean);
  if (numbers.length === 0) return null;
  return { start: Math.min(...numbers), end: Math.max(...numbers) };
}

function rowsForLineRange(startLine, endLine) {
  const low = Math.min(startLine, endLine);
  const high = Math.max(startLine, endLine);
  const rows = state.flatLines
    .map((_, index) => ({ row: index + 1, lineNumber: lineNumberForRow(index + 1) }))
    .filter((item) => item.lineNumber >= low && item.lineNumber <= high);
  if (rows.length === 0) return null;
  return { start: rows[0].row, end: rows[rows.length - 1].row };
}

function rangeLabel(range, prefix = "Line") {
  if (!range) return `${prefix} ?`;
  const start = Math.min(range.start, range.end);
  const end = Math.max(range.start, range.end);
  return start === end ? `${prefix} ${start}` : `${prefix}s ${start}-${end}`;
}

function markerGroups() {
  return Object.values(visibleComments().reduce((groups, comment) => {
    const start = Math.min(comment.startLine, comment.endLine);
    const end = Math.max(comment.startLine, comment.endLine);
    const key = `${start}:${end}`;
    const rows = rowsForLineRange(start, end);
    return {
      ...groups,
      [key]: {
        start,
        end,
        rowStart: rows?.start || 0,
        rowEnd: rows?.end || 0,
        count: (groups[key]?.count || 0) + 1,
      },
    };
  }, {})).filter((group) => group.rowStart);
}

function commentCountForFile(path) {
  return (state.activeSession?.feedback || []).filter((comment) => comment.filePath === path).length;
}

function totalCommentCount() {
  return state.activeSession?.feedback?.length || 0;
}

function allFiles() {
  return state.liveData?.files || [];
}

function draftCount() {
  const prefix = storageKey("draft:");
  return Object.keys(sessionStorage).filter((key) => key.startsWith(prefix) && sessionStorage.getItem(key)?.trim()).length;
}

function viewedCount(files = allFiles()) {
  return files.filter((file) => isFileViewed(file)).length;
}

function fileViewedKey(file) {
  return `${state.activeSession?.id || "live"}:${file?.path || ""}`;
}

function isFileViewed(file) {
  return state.viewedFiles.has(fileViewedKey(file));
}

function setActiveFile(file) {
  state.activeFile = file;
  state.selected = { start: 0, end: 0 };
  state.inlineReviewOpen = false;
  state.cursorRow = null;
  scrollY = readStoredState().scrollByFile?.[file.path] || 0;
  writeStoredState({ activeFilePath: file.path });
  renderAll();
}

function drawExplanationBlock(row, y, width) {
  const explanation = explanationsForActiveFile().find((e) => rowsForLineRange(e.startLine, e.endLine)?.end === row);
  if (!explanation) return;

  const label = "E";
  const markerWidth = 20;
  const markerHeight = 16;
  const commentGroup = markerGroups().find((item) => item.rowStart === row);
  const markerOffset = commentGroup ? 26 : 0;
  const mx = width - markerWidth - 12 - markerOffset;
  const markerY = y + Math.floor((rowHeight - markerHeight) / 2);
  ctx.fillStyle = "#8b5cf6";
  roundRect(mx, markerY, markerWidth, markerHeight, 8);
  ctx.fill();
  ctx.fillStyle = "#ffffff";
  ctx.textAlign = "center";
  ctx.fillText(label, mx + markerWidth / 2, y + rowHeight / 2);
  ctx.textAlign = "left";
  const expRows = rowsForLineRange(explanation.startLine, explanation.endLine);
  commentMarkers.push({ start: explanation.startLine, end: explanation.endLine, rowStart: expRows?.start || row, rowEnd: expRows?.end || row, x: mx, y: markerY, width: markerWidth, height: markerHeight, explanation: true });

  const blockY = y + rowHeight;
  const pad = 8;
  const lh = 18;
  const maxW = width - gutterWidth - codePadding * 2 - pad * 2;
  const bodyLines = wrapText(explanation.body, maxW);
  const blockH = bodyLines.length * lh + pad * 2 + lh;

  ctx.fillStyle = "#1a1033";
  roundRect(gutterWidth, blockY, width - gutterWidth, blockH, 4);
  ctx.fill();
  ctx.strokeStyle = "#8b5cf644";
  ctx.lineWidth = 1;
  roundRect(gutterWidth, blockY, width - gutterWidth, blockH, 4);
  ctx.stroke();
  ctx.lineWidth = 1;

  ctx.textAlign = "left";
  let ty = blockY + pad + lh / 2;
  ctx.fillStyle = "#8b5cf6";
  ctx.fillText("AI Explainer:", gutterWidth + pad, ty);
  ty += lh;
  ctx.fillStyle = "#c9d1d9";
  for (const ln of bodyLines) {
    ctx.fillText(ln, gutterWidth + pad, ty);
    ty += lh;
  }
}

function wrapText(text, maxWidth) {
  const words = text.split(/\s+/);
  const lines = [];
  let current = "";
  for (const word of words) {
    const test = current ? `${current} ${word}` : word;
    if (ctx.measureText(test).width > maxWidth && current) {
      lines.push(current);
      current = word;
    } else {
      current = test;
    }
  }
  if (current) lines.push(current);
  return lines.length ? lines : [text];
}

function roundRect(x, y, width, height, radius) {
  ctx.beginPath();
  ctx.moveTo(x + radius, y);
  ctx.arcTo(x + width, y, x + width, y + height, radius);
  ctx.arcTo(x + width, y + height, x, y + height, radius);
  ctx.arcTo(x, y + height, x, y, radius);
  ctx.arcTo(x, y, x + width, y, radius);
  ctx.closePath();
}

const canvasBottomPadding = 20;

/* ---------- Canvas row model: one virtualized flat row list ---------- */

const findingRowHeight = 26;
const dismissedRowHeight = 22;
const fileHeaderHeight = 28;
const cardLineHeight = 17;
const cardPadding = 10;
const CARD_SANS = "12.5px ui-sans-serif, system-ui, -apple-system, sans-serif";
const CARD_SANS_BOLD = "600 12.5px ui-sans-serif, system-ui, -apple-system, sans-serif";
const CARD_MONO = "12px ui-monospace, SFMono-Regular, Menlo, monospace";

let canvasRows = [];
const rowOffsets = [];
let canvasRowsHeight = 0;
let flatFileRanges = [];
const flatToRow = new Map();
let findingActionRects = [];
const cssVarCache = new Map();

function cssVar(name, fallback) {
  if (!cssVarCache.has(name)) {
    const value = getComputedStyle(document.documentElement).getPropertyValue(name).trim();
    cssVarCache.set(name, value || fallback || "#8b949e");
  }
  return cssVarCache.get(name);
}

const severityVar = {
  critical: "--sev-critical",
  warning: "--sev-warning",
  nit: "--sev-nit",
  info: "--sev-info",
};

function severityColor(severity) {
  return cssVar(severityVar[severity] || "--sev-info");
}

function lineNumberOf(line) {
  return line.newNumber || line.oldNumber || 0;
}

/* ---------- Layers rail (spec v3 §5) ---------- */

function walkthroughPatches() {
  return state.walkthrough?.patches || [];
}

function isSecuritySurface(path) {
  return /\/(access|auth|security)\//.test(path) || path.includes("authorize") || path.includes("share-links") || path.includes("rate-limit");
}

function hunkVisible(file, hunkIndex) {
  if (state.activeLayer === "overview" || state.activeLayer === "security") return true;
  const patch = walkthroughPatches().find((p) => p.filePath === file.path && p.hunkIndex === hunkIndex);
  return patch?.layerKey === state.activeLayer;
}

function visibleFilesForLayer() {
  const all = allFiles();
  if (state.activeLayer === "overview") return all;
  if (state.activeLayer === "security") {
    const surfaces = new Set(all.filter((f) => isSecuritySurface(f.path)).map((f) => f.path));
    for (const f of state.walkthrough?.findings || []) {
      if (f.kind === "security") surfaces.add(f.filePath);
    }
    return all.filter((f) => surfaces.has(f.path));
  }
  const paths = new Set(walkthroughPatches().filter((p) => p.layerKey === state.activeLayer).map((p) => p.filePath));
  return all.filter((f) => paths.has(f.path));
}

function findingLayerKey(finding) {
  const filePatches = walkthroughPatches().filter((p) => p.filePath === finding.filePath);
  let best = null;
  for (const p of filePatches) {
    if (p.startLine > 0 && p.startLine <= finding.startLine && (best === null || p.startLine > best.startLine)) best = p;
  }
  if (!best && filePatches.length) best = filePatches[0];
  return best?.layerKey || null;
}

function fileOfFlatIndex(flatIndex) {
  for (const range of flatFileRanges) {
    if (flatIndex >= range.start && flatIndex <= range.end) return range.file;
  }
  return null;
}

function syncActiveFileToSelection() {
  if (!state.selected.start) return;
  const file = fileOfFlatIndex(Math.min(state.selected.start, state.selected.end));
  if (file && file !== state.activeFile) {
    state.activeFile = file;
    writeStoredState({ activeFilePath: file.path });
  }
}

function visibleComments() {
  const paths = new Set(visibleFilesForLayer().map((f) => f.path));
  return (state.activeSession?.feedback || []).filter((c) => paths.has(c.filePath));
}

// Pure builder for the flat display row list: file-header, walkthrough
// explanation card, then per hunk (hunk-header + diff-line rows) with finding
// rows spliced after their start line and comment pins after commented ranges.
// `dismissed`/`expanded` are Sets of finding ids. Comments come from the
// active session (the plan's 4-arg signature has no slot for them).
// Builds the flat display row list for the whole filtered diff (one scroll):
// per file a file-header, then per visible hunk a patch explanation-card, its
// hunk-header, and its diff-line rows with findings/pins spliced in. Also
// builds the selection-space flatLines (hunk+line entries across all visible
// files) and the per-file flat ranges — both are module state by necessity:
// selection/comment math predates the row model and is shared with it.
function buildRows(files, walkthrough, dismissed, expanded) {
  const rows = [];
  const codeLines = [];
  flatFileRanges = [];
  const layerKey = state.activeLayer;
  const patchByKey = new Map(walkthroughPatches().map((p) => [p.filePath + "#" + p.hunkIndex, p]));
  const findingsByPath = new Map();
  for (const finding of walkthrough?.findings || []) {
    if (!findingsByPath.has(finding.filePath)) findingsByPath.set(finding.filePath, []);
    findingsByPath.get(finding.filePath).push(finding);
  }
  const commentPaths = new Set(files.map((f) => f.path));
  const allComments = (state.activeSession?.feedback || []).filter((c) => commentPaths.has(c.filePath));

  let flatIndex = 0;
  for (const file of files) {
    if (!file) continue;
    const rangeStart = flatIndex + 1;
    rows.push({ type: "file-header", height: fileHeaderHeight, data: { file, viewed: isFileViewed(file) } });

    const findingsByStart = new Map();
    for (const finding of findingsByPath.get(file.path) || []) {
      if (!findingsByStart.has(finding.startLine)) findingsByStart.set(finding.startLine, []);
      findingsByStart.get(finding.startLine).push(finding);
    }
    const fileComments = allComments.filter((c) => c.filePath === file.path);
    const pinAfter = new Map();
    for (const comment of fileComments) {
      const end = Math.max(comment.startLine, comment.endLine);
      if (!pinAfter.has(end)) pinAfter.set(end, []);
      pinAfter.get(end).push(comment);
    }

    for (let hunkIndex = 0; hunkIndex < file.hunks.length; hunkIndex++) {
      const hunk = file.hunks[hunkIndex];
      if (!hunkVisible(file, hunkIndex)) continue;
      const patch = patchByKey.get(file.path + "#" + hunkIndex);
      if (patch) {
        rows.push({ type: "explanation-card", height: null, data: { patch } });
      }
      flatIndex += 1; // hunk header occupies a flatLines slot (not a diff-line row)
      codeLines.push({ kind: "hunk", text: hunk.header, oldNumber: "", newNumber: "" });
      rows.push({ type: "hunk-header", height: rowHeight, data: { header: hunk.header } });
      for (const line of hunk.lines) {
        flatIndex += 1;
        codeLines.push(line);
        rows.push({ type: "diff-line", height: rowHeight, data: { line, flatIndex, file } });
        const number = lineNumberOf(line);
        for (const finding of findingsByStart.get(number) || []) {
          if (dismissed.has(finding.id)) {
            rows.push({ type: "finding-collapsed", height: dismissedRowHeight, data: { finding, dismissed: true } });
          } else if (expanded.has(finding.id)) {
            rows.push({ type: "finding-expanded", height: null, data: { finding, dismissed: false } });
          } else {
            rows.push({ type: "finding-collapsed", height: findingRowHeight, data: { finding, dismissed: false } });
          }
        }
        for (const comment of pinAfter.get(number) || []) {
          rows.push({ type: "comment-pin", height: rowHeight, data: { comment } });
        }
      }
    }
    flatFileRanges.push({ start: rangeStart, end: flatIndex, file });
  }

  state.flatLines = codeLines.length
    ? [...codeLines, ...Array.from({ length: canvasBottomPadding }, () => ({ kind: "padding" }))]
    : [];
  state.codeLineCount = codeLines.length;
  return rows;
}

function wrapLinesFor(text, maxWidth, font) {
  ctx.font = font;
  return wrapText(text, maxWidth);
}

// Measures variable-height rows (cards, expanded findings) and assigns the
// cumulative offset of every row.
function layoutRows(width) {
  rowOffsets.length = 0;
  flatToRow.clear();
  findingActionRects = [];
  let offset = 0;
  for (let i = 0; i < canvasRows.length; i++) {
    const row = canvasRows[i];
    if (row.height === null) row.height = measureRow(row, width);
    rowOffsets[i] = offset;
    if (row.type === "diff-line") flatToRow.set(row.data.flatIndex, i);
    offset += row.height;
  }
  canvasRowsHeight = offset + canvasBottomPadding * rowHeight;
}

function measureRow(row, width) {
  const innerWidth = Math.max(120, width - gutterWidth - cardPadding * 2 - 12);
  if (row.type === "explanation-card") {
    const key = row.data.patch.filePath + "#" + row.data.patch.hunkIndex + ":" + Math.round(width);
    let cached = patchMeasureCache.get(key);
    if (!cached) {
      const summaryLines = row.data.patch.summary ? wrapLinesFor(row.data.patch.summary, innerWidth, CARD_SANS_BOLD) : [];
      const explanationLines = row.data.patch.explanation ? wrapLinesFor(row.data.patch.explanation, innerWidth, CARD_SANS) : [];
      const metaLine = `${row.data.patch.filePath} · hunk ${row.data.patch.hunkIndex + 1}`;
      const metaLines = wrapLinesFor(metaLine, innerWidth, CARD_MONO);
      let height = cardPadding * 2 + summaryLines.length * cardLineHeight + explanationLines.length * cardLineHeight + (summaryLines.length && explanationLines.length ? 3 : 0) + metaLines.length * 14 + 2;
      if (!summaryLines.length && !explanationLines.length) height = Math.max(rowHeight, cardPadding + metaLines.length * 14 + cardPadding);
      cached = { height, layout: { innerWidth, summaryLines, explanationLines, metaLines } };
      patchMeasureCache.set(key, cached);
    }
    row.data._layout = cached.layout;
    return cached.height;
  }
  if (row.type === "finding-expanded") {
    const finding = row.data.finding;
    const titleLines = wrapLinesFor(finding.title, innerWidth, CARD_SANS_BOLD);
    const bodyLines = wrapLinesFor(finding.body, innerWidth, CARD_SANS);
    const suggestionLines = finding.suggestion ? wrapLinesFor(finding.suggestion, innerWidth - 24, CARD_MONO) : [];
    row.data._layout = { innerWidth, titleLines, bodyLines, suggestionLines };
    let height = cardPadding + titleLines.length * 18 + 4 + bodyLines.length * cardLineHeight;
    if (suggestionLines.length) height += 8 + 14 + suggestionLines.length * 15 + 12;
    height += 26 + cardPadding;
    return height;
  }
  return rowHeight;
}

// Display row index under a viewport y coordinate.
function rowAt(y) {
  if (!canvasRows.length) return 0;
  let lo = 0;
  let hi = canvasRows.length - 1;
  let ans = canvasRows.length - 1;
  while (lo <= hi) {
    const mid = (lo + hi) >> 1;
    if (rowOffsets[mid] + canvasRows[mid].height <= y) lo = mid + 1;
    else { ans = mid; hi = mid - 1; }
  }
  return ans;
}

function rowTopForFlatIndex(flatIndex) {
  const idx = flatToRow.get(flatIndex);
  return idx == null ? null : rowOffsets[idx];
}

function firstDiffLineRowIndex() {
  for (let i = 0; i < canvasRows.length; i++) if (canvasRows[i].type === "diff-line") return i;
  return canvasRows.length ? 0 : null;
}

function nearestDiffLineRowIndex(fromIndex) {
  if (!canvasRows.length) return null;
  const start = Math.max(0, Math.min(canvasRows.length - 1, fromIndex));
  for (let i = start; i < canvasRows.length; i++) if (canvasRows[i].type === "diff-line") return i;
  for (let i = start - 1; i >= 0; i--) if (canvasRows[i].type === "diff-line") return i;
  return firstDiffLineRowIndex();
}

// j/k cursor semantics: the cursor stops on every row type, but the selection
// only moves when the cursor lands on a diff-line row.
function syncCursorRow() {
  if (!canvasRows.length) { state.cursorRow = null; return; }
  if (state.cursorRow == null || state.cursorRow >= canvasRows.length) {
    state.cursorRow = firstDiffLineRowIndex();
    return;
  }
  if (canvasRows[state.cursorRow].type === "diff-line") {
    const target = flatToRow.get(state.selected.end || state.selected.start);
    if (target != null) state.cursorRow = target;
  }
}

function scrollCursorIntoView(rowIndex) {
  const row = canvasRows[rowIndex];
  if (!row) return;
  const rect = els.canvas.getBoundingClientRect();
  const top = rowOffsets[rowIndex];
  if (top < scrollY) scrollY = top;
  if (top + row.height > scrollY + rect.height) scrollY = top + row.height - rect.height;
  scrollY = Math.max(0, scrollY);
}

function moveCursor(delta) {
  if (!canvasRows.length) return;
  const count = takeMotionCount();
  const target = Math.max(0, Math.min(canvasRows.length - 1, (state.cursorRow ?? 0) + delta * count));
  state.cursorRow = target;
  const row = canvasRows[target];
  if (row.type === "diff-line") {
    state.selected = { start: row.data.flatIndex, end: row.data.flatIndex };
    state.inlineReviewOpen = false;
  }
  scrollCursorIntoView(target);
  if (state.activeFile) {
    writeStoredState({ scrollByFile: { ...(readStoredState().scrollByFile || {}), [state.activeFile.path]: scrollY } });
  }
  renderAll();
}

function toggleFindingExpanded(findingId) {
  if (state.expandedFindings.has(findingId)) state.expandedFindings.delete(findingId);
  else state.expandedFindings.add(findingId);
  rowsDirty = true;
  renderAll();
}

function toggleFindingDismissed(findingId) {
  if (state.dismissed.has(findingId)) state.dismissed.delete(findingId);
  else state.dismissed.add(findingId);
  rowsDirty = true;
  renderAll();
}

function findingActionFromEvent(viewX, viewY) {
  return findingActionRects.find((btn) => viewX >= btn.x && viewX <= btn.x + btn.width && viewY >= btn.y && viewY <= btn.y + btn.height) || null;
}

function drawCanvasRow(row, index, y, width) {
  switch (row.type) {
    case "file-header":
      drawFileHeader(row, y, width);
      break;
    case "explanation-card":
      drawExplanationCard(row, y, width);
      break;
    case "hunk-header":
      drawHunkHeader(row.data.header, y, width);
      break;
    case "diff-line":
      drawRow(row.data.line, row.data.flatIndex, y, width);
      drawExplanationBlock(row.data.flatIndex, y, width);
      break;
    case "finding-collapsed":
      drawFindingCollapsed(row, y, width);
      break;
    case "finding-expanded":
      drawFindingExpanded(row, y, width);
      break;
    case "comment-pin":
      drawCommentPin(row, y, width);
      break;
  }
  if (row.type !== "diff-line" && state.cursorRow === index) {
    ctx.strokeStyle = canvasTheme.selectedBorder;
    ctx.globalAlpha = 0.55;
    ctx.lineWidth = 1;
    ctx.strokeRect(1.5, y + 0.5, width - 3, row.height - 1);
    ctx.globalAlpha = 1;
  }
}

function drawFileHeader(row, y, width) {
  const file = row.data.file;
  ctx.fillStyle = canvasTheme.gutter;
  ctx.fillRect(0, y, width, row.height);
  ctx.fillStyle = canvasTheme.border;
  ctx.fillRect(0, y + row.height - 1, width, 1);
  const icon = file.status === "added" ? "A" : file.status === "deleted" ? "D" : file.status === "renamed" ? "R" : "M";
  ctx.font = CARD_MONO;
  ctx.fillStyle = canvasTheme.muted;
  ctx.fillText(icon, 10, y + row.height / 2);
  ctx.font = CARD_SANS_BOLD;
  ctx.fillStyle = canvasTheme.text;
  ctx.fillText(truncateToWidth(file.path, width - 130, CARD_SANS_BOLD), 28, y + row.height / 2);
  ctx.font = CARD_MONO;
  ctx.textAlign = "right";
  ctx.fillStyle = canvasTheme.addText;
  ctx.fillText(`+${file.additions}`, width - 56, y + row.height / 2);
  ctx.fillStyle = canvasTheme.delText;
  ctx.fillText(`−${file.deletions}`, width - 12, y + row.height / 2);
  ctx.textAlign = "left";
}

function drawExplanationCard(row, y, width) {
  const panelX = gutterWidth;
  const panelW = width - gutterWidth - 14;
  ctx.fillStyle = cssVar("--panel", "#161b22");
  roundRect(panelX, y + 2, panelW, row.height - 4, 8);
  ctx.fill();
  ctx.strokeStyle = canvasTheme.border;
  ctx.lineWidth = 1;
  roundRect(panelX + 0.5, y + 2.5, panelW - 1, row.height - 5, 8);
  ctx.stroke();
  const layout = row.data._layout;
  if (!layout) return;
  const tx = panelX + cardPadding;
  let ty = y + cardPadding + 7;
  ctx.font = CARD_SANS_BOLD;
  ctx.fillStyle = canvasTheme.text;
  for (const line of layout.summaryLines) {
    ctx.fillText(line, tx, ty);
    ty += cardLineHeight;
  }
  ctx.font = CARD_SANS;
  ctx.fillStyle = canvasTheme.muted;
  for (const line of layout.explanationLines) {
    ctx.fillText(line, tx, ty + (layout.summaryLines.length ? 3 : 0));
    ty += cardLineHeight;
  }
  ty += 1;
  ctx.font = CARD_MONO;
  ctx.fillStyle = canvasTheme.hunkText;
  for (const line of layout.metaLines) {
    ctx.fillText(line, tx, ty);
    ty += 14;
  }
}

function drawHunkHeader(text, y, width) {
  ctx.fillStyle = canvasTheme.hunkBg;
  ctx.fillRect(0, y, width, rowHeight);
  ctx.fillStyle = canvasTheme.hunkText;
  ctx.fillText(text, gutterWidth + codePadding, y + rowHeight / 2);
}

function drawFindingCollapsed(row, y, width) {
  const { finding, dismissed } = row.data;
  const color = severityColor(finding.severity);
  ctx.fillStyle = dismissed ? canvasTheme.gutter : cssVar("--panel", "#161b22");
  ctx.fillRect(0, y, width, row.height);
  ctx.fillStyle = color;
  ctx.globalAlpha = dismissed ? 0.4 : 1;
  ctx.fillRect(0, y, 3, row.height);
  ctx.beginPath();
  ctx.arc(gutterWidth + 10, y + row.height / 2, 3.5, 0, Math.PI * 2);
  ctx.fill();
  ctx.globalAlpha = 1;
  const chipText = finding.kind.toUpperCase();
  ctx.font = CARD_MONO;
  const chipWidth = ctx.measureText(chipText).width + 16;
  ctx.font = dismissed ? CARD_SANS : CARD_SANS_BOLD;
  ctx.fillStyle = dismissed ? canvasTheme.muted : canvasTheme.text;
  const title = truncateToWidth(finding.title, width - gutterWidth - 44 - chipWidth, dismissed ? CARD_SANS : CARD_SANS_BOLD);
  const titleX = gutterWidth + 22;
  ctx.fillText(title, titleX, y + row.height / 2);
  if (dismissed) {
    const titleWidth = ctx.measureText(title).width;
    ctx.strokeStyle = canvasTheme.muted;
    ctx.beginPath();
    ctx.moveTo(titleX, y + row.height / 2 + 0.5);
    ctx.lineTo(titleX + titleWidth, y + row.height / 2 + 0.5);
    ctx.stroke();
    ctx.font = CARD_MONO;
    ctx.fillStyle = canvasTheme.muted;
    ctx.fillText("click to restore", titleX + titleWidth + 12, y + row.height / 2);
  }
  const chipX = width - chipWidth - 12;
  ctx.globalAlpha = dismissed ? 0.35 : 0.16;
  ctx.fillStyle = color;
  roundRect(chipX, y + (row.height - 16) / 2, chipWidth, 16, 8);
  ctx.fill();
  ctx.globalAlpha = 1;
  ctx.font = CARD_MONO;
  ctx.fillStyle = color;
  ctx.fillText(chipText, chipX + 8, y + row.height / 2);
}

function drawFindingExpanded(row, y, width) {
  const finding = row.data.finding;
  const layout = row.data._layout;
  if (!layout) return;
  const color = severityColor(finding.severity);
  const panelX = gutterWidth;
  const panelW = width - gutterWidth - 14;
  ctx.fillStyle = cssVar("--panel", "#161b22");
  roundRect(panelX, y + 2, panelW, row.height - 4, 8);
  ctx.fill();
  ctx.strokeStyle = color;
  ctx.globalAlpha = 0.45;
  ctx.lineWidth = 1;
  roundRect(panelX + 0.5, y + 2.5, panelW - 1, row.height - 5, 8);
  ctx.stroke();
  ctx.globalAlpha = 1;
  ctx.fillStyle = color;
  ctx.fillRect(panelX, y + 2, 3, row.height - 4);
  const tx = panelX + cardPadding + 8;
  let ty = y + 2 + cardPadding + 9;
  ctx.font = CARD_SANS_BOLD;
  ctx.fillStyle = canvasTheme.text;
  for (const line of layout.titleLines) {
    ctx.fillText(line, tx, ty);
    ty += 18;
  }
  ty += 2;
  ctx.font = CARD_SANS;
  ctx.fillStyle = canvasTheme.text;
  for (const line of layout.bodyLines) {
    ctx.fillText(line, tx, ty);
    ty += cardLineHeight;
  }
  if (layout.suggestionLines.length) {
    const blockH = 14 + layout.suggestionLines.length * 15 + 10;
    const bx = panelX + cardPadding + 4;
    const bw = panelW - cardPadding * 2 - 12;
    ctx.fillStyle = "#0d1117";
    roundRect(bx, ty + 4, bw, blockH, 6);
    ctx.fill();
    ctx.strokeStyle = canvasTheme.border;
    ctx.lineWidth = 1;
    roundRect(bx + 0.5, ty + 4.5, bw - 1, blockH - 1, 6);
    ctx.stroke();
    ctx.font = CARD_MONO;
    ctx.fillStyle = canvasTheme.string;
    let sy = ty + 4 + 15;
    for (const line of layout.suggestionLines) {
      ctx.fillText(line, bx + 10, sy);
      sy += 15;
    }
    ty += 4 + blockH + 4;
  }
  drawActionButton("Copy suggestion", tx - 4, ty + 6, finding.suggestion, { findingId: finding.id, action: "copy" });
  drawActionButton("Dismiss", tx + 128, ty + 6, null, { findingId: finding.id, action: "dismiss" });
}

function drawActionButton(label, x, y, payloadText, payload) {
  ctx.font = CARD_SANS_BOLD;
  const w = ctx.measureText(label).width + 20;
  const h = 20;
  ctx.fillStyle = "#21262d";
  roundRect(x, y, w, h, 5);
  ctx.fill();
  ctx.strokeStyle = canvasTheme.border;
  ctx.lineWidth = 1;
  roundRect(x + 0.5, y + 0.5, w - 1, h - 1, 5);
  ctx.stroke();
  ctx.fillStyle = canvasTheme.text;
  ctx.fillText(label, x + 10, y + h / 2 + 1);
  findingActionRects.push({ x, y, width: w, height: h, payloadText, ...payload });
}

function drawCommentPin(row, y, width) {
  const comment = row.data.comment;
  ctx.fillStyle = "rgba(31, 111, 235, 0.14)";
  ctx.fillRect(0, y, width, row.height);
  ctx.fillStyle = "#1f6feb";
  ctx.fillRect(0, y, 3, row.height);
  ctx.font = CARD_SANS;
  ctx.fillStyle = "#79c0ff";
  const range = comment.startLine === comment.endLine ? `${comment.startLine}` : `${comment.startLine}‑${comment.endLine}`;
  ctx.fillText(`💬 L${range}`, gutterWidth + 8, y + row.height / 2);
  ctx.fillStyle = canvasTheme.text;
  const firstLine = String(comment.body || "").split("\n")[0];
  ctx.fillText(truncateToWidth(firstLine, width - gutterWidth - 110, CARD_SANS), gutterWidth + 78, y + row.height / 2);
}

function truncateToWidth(text, maxWidth, font) {
  ctx.font = font;
  const value = String(text);
  if (ctx.measureText(value).width <= maxWidth) return value;
  let truncated = value;
  while (truncated.length > 1 && ctx.measureText(`${truncated}…`).width > maxWidth) truncated = truncated.slice(0, -1);
  return `${truncated}…`;
}

function drawRow(line, index, y, width) {
  if (line.kind === "padding") {
    ctx.fillStyle = canvasTheme.bg;
    ctx.fillRect(0, y, width, rowHeight);
    return;
  }
  const selected = state.selected.start && index >= Math.min(state.selected.start, state.selected.end) && index <= Math.max(state.selected.start, state.selected.end);
  const bg = line.kind === "add" ? canvasTheme.addBg : line.kind === "del" ? canvasTheme.delBg : line.kind === "hunk" ? canvasTheme.hunkBg : canvasTheme.bg;
  const gutterBg = line.kind === "add" ? canvasTheme.addGutter : line.kind === "del" ? canvasTheme.delGutter : line.kind === "hunk" ? canvasTheme.hunkBg : canvasTheme.gutter;
  ctx.fillStyle = bg;
  ctx.fillRect(0, y, width, rowHeight);
  ctx.fillStyle = gutterBg;
  ctx.fillRect(0, y, gutterWidth, rowHeight);

  if (selected) {
    ctx.fillStyle = canvasTheme.selected;
    ctx.fillRect(0, y, width, rowHeight);
    ctx.fillStyle = canvasTheme.selectedBorder;
    ctx.fillRect(0, y, 3, rowHeight);
  }

  const marker = line.kind === "add" ? "+" : line.kind === "del" ? "-" : " ";
  ctx.fillStyle = line.kind === "add" ? canvasTheme.addText : line.kind === "del" ? canvasTheme.delText : line.kind === "hunk" ? canvasTheme.hunkText : canvasTheme.muted;
  ctx.fillText(marker, gutterWidth + 6, y + rowHeight / 2);

  ctx.fillStyle = line.kind === "hunk" ? canvasTheme.hunkText : canvasTheme.gutterText;
  ctx.textAlign = "right";
  ctx.fillText(String(line.oldNumber || ""), 38, y + rowHeight / 2);
  ctx.fillText(String(line.newNumber || ""), 78, y + rowHeight / 2);
  ctx.textAlign = "left";

  drawHighlightedText(line.text || "", gutterWidth + codePadding, y + rowHeight / 2, line.kind);
}

function drawHighlightedText(text, x, y, kind) {
  const tokens = text.split(/(\s+|[()[\]{}.,;:+\-*/=<>!]+)/);
  tokens.reduce((cursor, token) => {
    ctx.fillStyle = kind === "hunk" ? canvasTheme.hunkText : tokenColor(token);
    ctx.fillText(token, cursor, y);
    return cursor + ctx.measureText(token).width;
  }, x);
}

function selectSession(session) {
  state.activeSession = session;
  const stored = readStoredState();
  state.activeFile = session.files.find((file) => file.path === stored.activeFilePath) || session.files[0] || null;
  state.selected = { start: 0, end: 0 };
  state.inlineReviewOpen = false;
  state.cursorRow = null;
  writeStoredState({ activeSessionID: session.id, activeFilePath: state.activeFile?.path || "" });
  scrollY = state.activeFile ? stored.scrollByFile?.[state.activeFile.path] || 0 : 0;
  renderAll();
}

function selectFile(file) {
  setActiveFile(file);
}

function renderFocusZone() {
  els.diffArea.classList.toggle("keyboard-focus", state.focusZone === "diff");
  els.reviewSection.classList.toggle("keyboard-focus", state.focusZone === "queue");
}

function setFocusZone(zone, options = {}) {
  state.focusZone = zone;
  renderFocusZone();
  if (options.focus) {
    (zone === "queue" ? els.reviewSection : els.diffArea).focus({ preventScroll: true });
  }
}

function toggleFocusZone() {
  setFocusZone(state.focusZone === "diff" ? "queue" : "diff", { focus: true });
}

function renderAll() {
  const data = state.liveData;
  els.title.textContent = data ? "Live: Working Tree" : "Loading...";
  if (els.summary) els.summary.textContent = data ? data.summary : "Fetching diff...";
  els.statFiles.textContent = `${data?.stats?.files || 0} files`;
  els.statAdd.textContent = `+${data?.stats?.additions || 0}`;
  els.statDel.textContent = `-${data?.stats?.deletions || 0}`;
  els.repo.textContent = data?.meta?.repo || "local repo";

  const files = data?.files || [];
  els.files.replaceChildren(...files.map((file) => {
    const button = document.createElement("button");
    button.className = `file ${state.activeFile?.path === file.path ? "active" : ""} ${isFileViewed(file) ? "viewed" : ""}`;
    const icon = file.status === "added" ? "A" : file.status === "deleted" ? "D" : file.status === "renamed" ? "R" : "M";
    const comments = commentCountForFile(file.path);
    button.innerHTML = `<span class="file-status">${isFileViewed(file) ? "✓" : icon}</span><strong>${escapeHtml(file.path)}${comments ? ` <em>(${comments})</em>` : ""}</strong><small>+${file.additions} -${file.deletions}</small>`;
    button.addEventListener("click", () => setActiveFile(file));
    return button;
  }));
  const feedbackCount = state.activeSession?.feedback?.length ?? 0;
  if (feedbackCount !== lastFeedbackCount) {
    rowsDirty = true;
    lastFeedbackCount = feedbackCount;
  }
  if (rowsDirty) {
    const visible = visibleFilesForLayer();
    // Old viewed-file guard, preserved for single-file views: a viewed file
    // alone renders no diff rows — only the "Viewed" overlay in renderDiff.
    const empty = visible.length === 1 && isFileViewed(visible[0]);
    canvasRows = buildRows(empty ? [] : visible, state.walkthrough, state.dismissed, state.expandedFindings);
    syncCursorRow();
    rowsDirty = false;
  }
  syncActiveFileToSelection();
  window.__lr = {
    state,
    rows: canvasRows,
    get scrollY() { return scrollY; },
    actions: () => findingActionRects,
    rerender: () => renderAll(),
  };
  els.activeFile.textContent = state.activeFile ? state.activeFile.path : "No file selected";
  els.viewedFile.checked = Boolean(state.activeFile && isFileViewed(state.activeFile));
  els.viewedFile.disabled = !state.activeFile;
  const hasSelection = Boolean(selectedLineRange());
  const canReviewSelection = Boolean(state.activeFile && hasSelection);
  els.explain.disabled = !canReviewSelection;
  els.saveFeedback.disabled = !canReviewSelection;
  els.clearSession.disabled = !state.activeSession && !sessionStorage.getItem(storageKey("state"));
  renderInlineReview();
  renderReviewPanel();
  renderFocusZone();
  renderTabs();
  renderWalkthroughHeader();
  renderLayersRail();
  renderDiff();
}

function renderInlineReview() {
  const selectedRange = selectedLineRange();
  const hasSelection = Boolean(selectedRange);
  const canComment = Boolean(state.inlineReviewOpen && state.activeFile && hasSelection);
  els.inlineReview.classList.toggle("visible", canComment);
  if (!canComment) return;

  const start = Math.min(state.selected.start, state.selected.end);
  const end = Math.max(state.selected.start, state.selected.end);
  const stage = els.canvas.getBoundingClientRect();
  const firstTop = rowTopForFlatIndex(start);
  const lastTop = rowTopForFlatIndex(end);
  if (firstTop == null || lastTop == null) {
    els.inlineReview.classList.remove("visible");
    return;
  }
  const selTop = firstTop - scrollY;
  const selBottom = lastTop + rowHeight - scrollY;
  const anchorY = selBottom + 6;
  if (selBottom < 0 || selTop > stage.height) {
    els.inlineReview.classList.remove("visible");
    return;
  }
  els.inlineReview.style.top = `${anchorY}px`;
  els.inlineReviewTitle.textContent = `Comment on ${rangeLabel(selectedRange, "line")}`;
  renderCommentList(selectedRange.start, selectedRange.end);
  const exp = explanationsForActiveFile().find((e) => e.startLine === selectedRange.start && e.endLine === selectedRange.end);
  els.explanation.textContent = exp?.body || "Select diff rows, then ask for an explanation.";
  els.feedback.value = sessionStorage.getItem(draftKey()) || "";
}

function clampInlineReview() {
  if (!state.inlineReviewOpen || !state.selected.start) return;
  const start = Math.min(state.selected.start, state.selected.end);
  const end = Math.max(state.selected.start, state.selected.end);
  const stage = els.canvas.getBoundingClientRect();
  const firstTop = rowTopForFlatIndex(start);
  const lastTop = rowTopForFlatIndex(end);
  if (firstTop == null || lastTop == null) return;
  const selTop = firstTop - scrollY;
  const selBottom = lastTop + rowHeight - scrollY;
  const anchorY = selBottom + 6;
  if (selBottom < 0 || selTop > stage.height) {
    els.inlineReview.classList.remove("visible");
    return;
  }
  els.inlineReview.style.top = `${anchorY}px`;
  els.inlineReview.classList.add("visible");
}

function morphReviewComments(nodes) {
  if (window.Idiomorph?.morph) {
    window.Idiomorph.morph(els.reviewCommentList, nodes.map((node) => node.outerHTML).join(""), { morphStyle: "innerHTML" });
    return;
  }
  els.reviewCommentList.replaceChildren(...nodes);
}

function renderCommentList(start, end) {
  const comments = commentsForRange(start, end);
  els.commentList.replaceChildren(...commentNodes(comments));
}

function commentNodes(comments, options = {}) {
  return comments.map((comment, index) => {
    const item = document.createElement("article");
    const resolvedClass = comment.resolved ? " resolved" : "";
    item.className = `comment-item${resolvedClass} ${index === state.focusedCommentIndex ? "focused" : ""}`;
    item.dataset.feedbackId = comment.id;
    const range = rangeLabel({ start: comment.startLine, end: comment.endLine });
    const created = new Date(comment.createdAt).toLocaleString();
    const resolvedBadge = comment.resolved
      ? `<span class="resolved-badge">Resolved</span>`
      : "";
    item.innerHTML = options.legacy ? `
      <div class="comment-meta">
        <div>
          <strong>${escapeHtml(range)}</strong>
          <span>${escapeHtml(created)}</span>
          ${resolvedBadge}
        </div>
        <button class="secondary delete-comment" data-feedback-id="${escapeHtml(comment.id)}">Delete</button>
      </div>
      <p>${escapeHtml(comment.body)}</p>
    ` : `
      <div class="comment-meta">
        <strong>${escapeHtml(range)}</strong>
        <div class="comment-meta-actions">
          ${resolvedBadge}
          <button class="delete-comment icon-delete" data-feedback-id="${escapeHtml(comment.id)}" aria-label="Delete comment">
            <svg xmlns="http://www.w3.org/2000/svg" fill="none" viewBox="0 0 24 24" stroke-width="1.5" stroke="currentColor" aria-hidden="true">
              <path stroke-linecap="round" stroke-linejoin="round" d="m14.74 9-.346 9m-4.788 0L9.26 9m9.968-3.21c.342.052.682.107 1.022.166m-1.022-.165L18.16 19.673a2.25 2.25 0 0 1-2.244 2.077H8.084a2.25 2.25 0 0 1-2.244-2.077L4.772 5.79m14.456 0a48.108 48.108 0 0 0-3.478-.397m-12 .562c.34-.059.68-.114 1.022-.165m0 0a48.11 48.11 0 0 1 3.478-.397m7.5 0v-.916c0-1.18-.91-2.164-2.09-2.201a51.964 51.964 0 0 0-3.32 0c-1.18.037-2.09 1.022-2.09 2.201v.916m7.5 0a48.667 48.667 0 0 0-7.5 0" />
            </svg>
          </button>
        </div>
      </div>
      <p>${escapeHtml(comment.body)}</p>
    `;
    return item;
  });
}

function renderReviewPanel() {
  const files = allFiles();
  const comments = state.activeSession?.feedback || [];
  const selectedRange = selectedLineRange();
  const unresolvedCount = comments.filter(c => !c.resolved).length;
  els.metricComments.textContent = String(comments.length);
  els.metricDrafts.textContent = String(draftCount());
  els.metricViewed.textContent = `${viewedCount(files)}/${files.length}`;
  els.panelAddComment.disabled = !state.activeFile || !selectedRange || state.reviewSubmitted;
  els.panelSubmitReview.disabled = state.reviewSubmitted || unresolvedCount === 0;
  morphReviewComments(commentNodes(comments));
}

function focusComment(comment, options = {}) {
  const rows = rowsForLineRange(comment.startLine, comment.endLine);
  if (!rows) return;
  state.selected = { start: rows.start, end: rows.end };
  const anchorTop = rowTopForFlatIndex(rows.start) ?? (rows.start - 1) * rowHeight;
  scrollY = Math.max(0, anchorTop - 4 * rowHeight);
  state.inlineReviewOpen = true;
  renderAll();
  if (options.focusInput) els.feedback.focus();
}


/* ---------- Project rail, walkthrough header, category chips, grouped file list ---------- */

function riskBadgeMeta(level) {
  return {
    high: ["🔴", "High", "risk-high"],
    medium: ["🟡", "Medium", "risk-medium"],
    low: ["🟢", "Low", "risk-low"],
  }[level] || null;
}

function timeAgo(iso) {
  const seconds = Math.max(0, Math.floor((Date.now() - new Date(iso).getTime()) / 1000));
  if (seconds < 60) return `${seconds}s ago`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m ago`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours}h ago`;
  return `${Math.floor(hours / 24)}d ago`;
}

function analysisPillText() {
  const status = state.activeProject?.walkthrough?.status || "";
  if (state.walkthrough?.truncated && !["running", "scheduled", "failed"].includes(status)) return "truncated ⚠";
  return { running: "analyzing…", scheduled: "scheduled", failed: "failed — retry" }[status] || "";
}

function renderTabs() {
  els.projectTabs.replaceChildren(...state.projects.map((project) => {
    const tab = document.createElement("button");
    tab.className = `project-tab${project.id === state.activeProject?.id ? " active" : ""}`;
    tab.title = project.repoPath || project.repo;
    const stats = project.id === state.activeProject?.id ? state.liveData?.stats : null;
    const badge = project.dirty
      ? `<span class="tab-dirty">${stats ? `+${stats.additions || 0}−${stats.deletions || 0}` : "●"}</span>`
      : "";
    tab.innerHTML = `<span class="tab-repo">${escapeHtml(project.repo)}</span>${badge}`;
    tab.addEventListener("click", () => selectProject(project.id));
    return tab;
  }));
}

function renderWalkthroughHeader() {
  const walkthrough = state.walkthrough;
  const risk = walkthrough?.risk ? riskBadgeMeta(walkthrough.risk.level) : null;
  els.riskBadge.textContent = risk ? `${risk[0]} ${risk[1]}` : "";
  els.riskBadge.className = `risk-badge ${risk ? risk[2] : ""}`.trim();
  els.riskRationale.textContent = walkthrough?.risk?.rationale || "";
  els.riskRationale.title = walkthrough?.risk?.rationale || "";
  els.modelChip.textContent = walkthrough ? `${walkthrough.backend} · ${walkthrough.model}` : "";
  els.generatedAt.textContent = walkthrough?.generatedAt ? `generated ${timeAgo(walkthrough.generatedAt)}` : "";
  const pill = analysisPillText();
  els.analysisPill.textContent = pill;
  els.analysisPill.className = `analysis-pill ${state.activeProject?.walkthrough?.status || ""}`.trim();
}

function renderLayersRail() {
  const findings = state.walkthrough?.findings || [];
  const stats = state.liveData?.stats || { files: 0, additions: 0, deletions: 0 };
  const risk = state.walkthrough?.risk;
  const riskMeta = risk ? { high: ["🔴", "High"], medium: ["🟡", "Medium"], low: ["🟢", "Low"] }[risk.level] || null : null;
  const nodes = [];

  const railEntry = (id, html, title) => {
    const item = document.createElement("li");
    const button = document.createElement("button");
    button.className = `rail-entry${state.activeLayer === id ? " active" : ""}`;
    button.title = title || "";
    button.innerHTML = html;
    button.addEventListener("click", () => {
      if (state.activeLayer === id) return;
      state.activeLayer = id;
      rowsDirty = true;
      scrollY = 0;
      state.cursorRow = null;
      renderAll();
    });
    item.appendChild(button);
    return item;
  };

  const sevChips = (counts) => ["critical", "warning", "nit", "info"]
    .filter((sev) => counts[sev] > 0)
    .map((sev) => `<span class="rail-chip"><span class="sev-dot sev-${sev}"></span>${counts[sev]}</span>`)
    .join("");

  // Overview — fixed entry: risk verdict + diff stats.
  nodes.push(railEntry(
    "overview",
    `<span class="rail-icon">📊</span>
     <span class="rail-main">
       <span class="rail-label">Overview</span>
       <span class="rail-chips">
         <span class="rail-chip">${riskMeta ? `${riskMeta[0]} ${riskMeta[1]}` : "no risk"}</span>
         <span class="rail-chip">+${stats.additions || 0}</span>
         <span class="rail-chip">−${stats.deletions || 0}</span>
         <span class="rail-chip">${stats.files || 0} files</span>
       </span>
     </span>`,
    risk?.rationale || "Whole diff",
  ));

  // Security — fixed entry: security-kind findings + touched permission surfaces.
  const secFindings = findings.filter((f) => f.kind === "security");
  const secSurfaces = allFiles().filter((f) => isSecuritySurface(f.path)).length;
  nodes.push(railEntry(
    "security",
    `<span class="rail-icon">🛡</span>
     <span class="rail-main">
       <span class="rail-label">Security</span>
       <span class="rail-chips">
         <span class="rail-chip"><span class="sev-dot sev-warning"></span>${secFindings.length} security</span>
         <span class="rail-chip">${secSurfaces} surfaces</span>
       </span>
     </span>`,
    "Security findings and touched auth/input/permission surfaces",
  ));

  const divider = document.createElement("li");
  divider.className = "rail-divider";
  nodes.push(divider);

  const layerCounts = new Map();
  for (const layer of state.walkthrough?.layers || []) {
    const files = new Set(layer.patches.map((p) => p.filePath));
    const counts = { critical: 0, warning: 0, nit: 0, info: 0 };
    for (const finding of findings) {
      if (findingLayerKey(finding) === layer.key) counts[finding.severity] = (counts[finding.severity] || 0) + 1;
    }
    layerCounts.set(layer.key, { files: files.size, counts });
    const chips = [
      `<span class="rail-chip">${files.size} files</span>`,
      sevChips(counts),
    ].join("");
    nodes.push(railEntry(
      layer.key,
      `<span class="rail-num">${layer.order}</span>
       <span class="rail-main">
         <span class="rail-label">${escapeHtml(layer.label)}</span>
         <span class="rail-chips">${chips}</span>
       </span>`,
      layer.description,
    ));
  }

  els.fileList.replaceChildren(...nodes);
}

function selectProject(id) {
  if (!MOCK) return; // project switching over real endpoints lands in Task 2.3
  if (state.activeProject?.id === id) return;
  state.activeProject = state.projects.find((project) => project.id === id) || null;
  if (state.activeProject) state.projectID = state.activeProject.id;
  state.selected = { start: 0, end: 0 };
  state.activeLayer = "overview";
  rowsDirty = true;
  const stored = readStoredState();
  state.activeFile = allFiles().find((file) => file.path === stored.activeFilePath) || allFiles()[0] || null;
  scrollY = state.activeFile ? stored.scrollByFile?.[state.activeFile.path] || 0 : 0;
  renderAll();
}

async function saveFeedback() {
  const range = selectedLineRange();
  if (!state.activeFile || !range || !els.feedback.value.trim() || state.reviewSubmitted) return;
  const filePath = state.activeFile.path;
  const session = await ensureReviewSession();
  await api(`/api/sessions/${session.id}/feedback`, {
    method: "POST",
    body: JSON.stringify({ filePath, startLine: range.start, endLine: range.end, body: els.feedback.value }),
  });
  const selected = { ...state.selected };
  const savedScrollY = scrollY;
  sessionStorage.removeItem(draftKey());
  els.feedback.value = "";
  state.inlineReviewOpen = false;
  await refreshSessions();
  state.selected = selected;
  scrollY = savedScrollY;
  renderAll();
}

async function submitReview() {
  if (!state.activeSession || totalCommentCount() === 0) return;
  if (!window.confirm("Submit this review? The agent will receive all comments and may start making changes.")) return;
  await api(`/api/sessions/${state.activeSession.id}/submit-review`, { method: "POST" });
  renderAll();
}

async function deleteComment(feedbackID) {
  if (!feedbackID || !state.activeSession) return;
  await api(`/api/sessions/${state.activeSession.id}/feedback/${feedbackID}`, { method: "DELETE" });
  await refreshSessions();
  if (els.commentsModal.classList.contains("visible")) {
    const comments = visibleComments();
    els.fileCommentList.replaceChildren(...commentNodes(comments));
    els.commentsModal.classList.toggle("visible", comments.length > 0);
  }
}

async function ensureReviewSession() {
  if (state.activeSession) return state.activeSession;
  const storedSessionID = readStoredState().activeSessionID;
  if (storedSessionID) {
    await refreshSessions();
    const restored = state.sessions.find((session) => session.id === storedSessionID);
    if (restored) {
      state.activeSession = restored;
      return restored;
    }
  }
  if (!state.creatingSession) {
    state.creatingSession = api("/api/sessions", {
      method: "POST",
      body: JSON.stringify({ mode: "working" }),
    }).finally(() => {
      state.creatingSession = null;
    });
  }
  const session = await state.creatingSession;
  state.sessions = [session, ...state.sessions.filter((item) => item.id !== session.id)];
  state.activeSession = session;
  writeStoredState({ activeSessionID: session.id });
  return session;
}

function openInlineReviewForSelection(options = {}) {
  if (!state.activeFile || !selectedLineRange() || state.reviewSubmitted) return;
  state.inlineReviewOpen = true;
  renderAll();
  if (options.focusInput) els.feedback.focus();
}

function escapeHtml(value) {
  return String(value).replace(/[&<>"']/g, (char) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[char]));
}

async function refreshSessions() {
  state.sessions = await api("/api/sessions");
  if (state.activeSession) {
    state.activeSession = state.sessions.find((session) => session.id === state.activeSession.id) || state.activeSession;
  } else if (state.sessions[0]) {
    const storedSessionID = readStoredState().activeSessionID;
    const restored = state.sessions.find((session) => session.id === storedSessionID) || state.sessions[0];
    state.activeSession = restored;
  }
  await fetchExplanations();
  renderAll();
}

async function fetchExplanations() {
  if (!state.activeSession) return;
  try {
    state.explanations = await api(`/api/sessions/${state.activeSession.id}/explanations`);
  } catch {
    state.explanations = [];
  }
}

function startExplanationPoll() {
  if (state.explanationPollInterval) return;
  const count = state.explanations.length;
  state.explanationPollInterval = setInterval(async () => {
    await fetchExplanations();
    renderAll();
    if (state.explanations.length > count) {
      clearInterval(state.explanationPollInterval);
      state.explanationPollInterval = null;
    }
  }, 3000);
}

async function fetchLiveDiff() {
  try {
    const previousPath = state.activeFile?.path;
    const data = await api("/api/live");
    const stored = readStoredState();
    state.liveData = data;
    state.activeFile = data.files.find((file) => file.path === previousPath)
      || data.files.find((file) => file.path === stored.activeFilePath)
      || data.files[0]
      || null;
    if (state.activeFile?.path !== previousPath) {
      state.selected = { start: 0, end: 0 };
      scrollY = state.activeFile ? stored.scrollByFile?.[state.activeFile.path] || 0 : 0;
    }
    renderAll();
  } catch (error) {
    if (els.summary) els.summary.textContent = error.message;
  }
}

els.viewedFile.addEventListener("change", () => {
  if (!state.activeFile) return;
  const key = fileViewedKey(state.activeFile);
  if (els.viewedFile.checked) {
    state.viewedFiles.add(key);
    state.selected = { start: 0, end: 0 };
    state.inlineReviewOpen = false;
  } else {
    state.viewedFiles.delete(key);
  }
  scrollY = 0;
  rowsDirty = true;
  renderAll();
});

function scrollDiffBy(deltaY) {
  const max = Math.max(0, canvasRowsHeight - els.canvas.getBoundingClientRect().height);
  scrollY = Math.round(Math.max(0, Math.min(max, scrollY + deltaY)));
  if (state.activeFile) {
    writeStoredState({ scrollByFile: { ...(readStoredState().scrollByFile || {}), [state.activeFile.path]: scrollY } });
  }
  clampInlineReview();
  renderDiff();
}

function shouldKeepLocalWheel(event) {
  const scrollable = event.target.closest("textarea, .comment-list");
  if (!scrollable || !els.inlineReview.contains(scrollable)) return false;
  const canScroll = scrollable.scrollHeight > scrollable.clientHeight;
  if (!canScroll) return false;
  const atTop = scrollable.scrollTop <= 0;
  const atBottom = scrollable.scrollTop + scrollable.clientHeight >= scrollable.scrollHeight - 1;
  return (event.deltaY < 0 && !atTop) || (event.deltaY > 0 && !atBottom);
}

els.canvas.addEventListener("wheel", (event) => {
  event.preventDefault();
  scrollDiffBy(event.deltaY);
}, { passive: false });

els.inlineReview.addEventListener("wheel", (event) => {
  if (shouldKeepLocalWheel(event)) return;
  event.preventDefault();
  scrollDiffBy(event.deltaY);
}, { passive: false });

els.canvas.addEventListener("mousedown", (event) => {
  state.inlineReviewOpen = false;
  state.pendingReviewOpen = true;
  const rect = els.canvas.getBoundingClientRect();
  const viewX = event.clientX - rect.left;
  const viewY = event.clientY - rect.top;
  const marker = commentMarkers.find((item) => (
    viewX >= item.x
    && viewX <= item.x + item.width
    && viewY >= item.y
    && viewY <= item.y + item.height
  ));
  if (marker) {
    const exp = explanationsForActiveFile().find((e) => e.startLine === marker.start);
    if (exp) {
      els.explanation.textContent = exp.body;
      state.selected = { start: marker.rowStart, end: marker.rowEnd };
    }
    renderAll();
    return;
  }

  const actionButton = findingActionFromEvent(viewX, viewY);
  if (actionButton) {
    state.pendingReviewOpen = false;
    if (actionButton.action === "copy") {
      if (actionButton.payloadText && navigator.clipboard) void navigator.clipboard.writeText(actionButton.payloadText);
    } else {
      toggleFindingDismissed(actionButton.findingId);
    }
    return;
  }

  const rowIndex = rowAt(viewY);
  const row = canvasRows[rowIndex];
  if (row && (row.type === "finding-collapsed" || row.type === "finding-expanded")) {
    state.pendingReviewOpen = false;
    state.cursorRow = rowIndex;
    if (row.data.dismissed) toggleFindingDismissed(row.data.finding.id);
    else toggleFindingExpanded(row.data.finding.id);
    return;
  }
  if (row && row.type === "comment-pin") {
    const comment = row.data.comment;
    const range = rowsForLineRange(Math.min(comment.startLine, comment.endLine), Math.max(comment.startLine, comment.endLine));
    if (range) {
      state.selected = { start: range.start, end: range.end };
      renderAll();
      els.inlineReview.classList.remove("visible");
    }
    return;
  }

  const targetRow = nearestDiffLineRowIndex(rowIndex);
  state.cursorRow = targetRow;
  const flatIndex = targetRow != null && canvasRows[targetRow].type === "diff-line" ? canvasRows[targetRow].data.flatIndex : clampToCodeLines(1);
  state.selected = { start: flatIndex, end: flatIndex };
  renderAll();
  els.inlineReview.classList.remove("visible");
});

els.canvas.addEventListener("mousemove", (event) => {
  if (event.buttons !== 1 || !state.selected.start) return;
  const rect = els.canvas.getBoundingClientRect();
  const target = nearestDiffLineRowIndex(rowAt(event.clientY - rect.top));
  if (target != null && canvasRows[target].type === "diff-line") {
    state.selected.end = canvasRows[target].data.flatIndex;
    renderAll();
  }
});

els.canvas.addEventListener("mouseup", () => {
  if (!state.pendingReviewOpen) return;
  state.pendingReviewOpen = false;
  openInlineReviewForSelection();
});

els.explain.addEventListener("click", async () => {
  const range = selectedLineRange();
  if (!state.activeFile || !range) return;
  const filePath = state.activeFile.path;
  const session = await ensureReviewSession();
  const result = await api(`/api/sessions/${session.id}/explain`, {
    method: "POST",
    body: JSON.stringify({ filePath, startLine: range.start, endLine: range.end }),
  });
  els.explanation.textContent = result.summary || "Explanation requested — waiting for agent response.";
  startExplanationPoll();
});

els.saveFeedback.addEventListener("click", async () => {
  await saveFeedback();
});

els.panelSubmitReview.addEventListener("click", submitReview);
els.panelAddComment.addEventListener("click", openInlineReviewForSelection);

els.closeAgentPayload.addEventListener("click", () => {
  els.agentPayloadModal.classList.remove("visible");
});

els.clearSession.addEventListener("click", () => {
  if (!window.confirm("Clear all data for this session? This removes comments, viewed state, drafts, active file, and scroll position.")) return;
  clearProjectStorage();
  window.location.reload();
});

els.closeCommentsModal.addEventListener("click", () => {
  els.commentsModal.classList.remove("visible");
});

els.showShortcuts.addEventListener("click", () => {
  els.shortcutsModal.classList.add("visible");
});

els.analyzeBtn.addEventListener("click", () => {
  if (!MOCK) return; // real analyze route lands in Task 4.2
  els.analysisPill.textContent = "analyzing…";
  els.analysisPill.className = "analysis-pill running";
  setTimeout(renderWalkthroughHeader, 1200);
});

els.closeShortcuts.addEventListener("click", () => {
  els.shortcutsModal.classList.remove("visible");
});

els.commentList.addEventListener("click", async (event) => {
  const button = event.target.closest(".delete-comment");
  await deleteComment(button?.dataset.feedbackId);
});

els.fileCommentList.addEventListener("click", async (event) => {
  const button = event.target.closest(".delete-comment");
  await deleteComment(button?.dataset.feedbackId);
});

els.reviewCommentList.addEventListener("click", async (event) => {
  const button = event.target.closest(".delete-comment");
  if (button) {
    event.stopPropagation();
    await deleteComment(button.dataset.feedbackId);
    return;
  }
  const item = event.target.closest(".comment-item");
  const comment = (state.activeSession?.feedback || []).find((entry) => entry.id === item?.dataset.feedbackId);
  if (comment) focusComment(comment);
});

els.diffArea.addEventListener("focus", () => setFocusZone("diff"));
els.reviewSection.addEventListener("focus", () => setFocusZone("queue"));

els.feedback.addEventListener("input", () => {
  if (!state.activeFile || !selectedLineRange()) return;
  sessionStorage.setItem(draftKey(), els.feedback.value);
});

els.closeFeedback.addEventListener("click", () => {
  state.selected = { start: 0, end: 0 };
  state.inlineReviewOpen = false;
  renderAll();
});

function isTypingTarget(target) {
  return ["INPUT", "TEXTAREA", "SELECT"].includes(target?.tagName) || target?.isContentEditable;
}

function moveFile(delta) {
  // n/p: jump to the next/previous file's first row within the single scroll.
  if (!canvasRows.length) return;
  const from = state.cursorRow ?? 0;
  let target = -1;
  if (delta > 0) {
    for (let i = from + 1; i < canvasRows.length; i++) {
      if (canvasRows[i].type === "file-header") { target = i; break; }
    }
  } else {
    for (let i = from - 1; i >= 0; i--) {
      if (canvasRows[i].type === "file-header") { target = i; break; }
    }
  }
  if (target < 0) return;
  state.cursorRow = target;
  const firstLine = nearestDiffLineRowIndex(target + 1);
  if (firstLine != null && canvasRows[firstLine].type === "diff-line") {
    state.selected = { start: canvasRows[firstLine].data.flatIndex, end: canvasRows[firstLine].data.flatIndex };
    state.inlineReviewOpen = false;
  }
  scrollCursorIntoView(target);
  if (state.activeFile) {
    writeStoredState({ scrollByFile: { ...(readStoredState().scrollByFile || {}), [state.activeFile.path]: scrollY } });
  }
  renderAll();
}

function hunkRows() {
  return state.flatLines
    .map((line, index) => ({ line, row: index + 1 }))
    .filter((item) => item.line.kind === "hunk")
    .map((item) => item.row);
}

function moveHunk(delta) {
  const rows = hunkRows();
  if (!rows.length) return;
  const current = Math.max(1, Math.floor(scrollY / rowHeight) + 1);
  const previous = rows.reduce((match, row) => (row < current ? row : match), rows[0]);
  const target = delta > 0
    ? rows.find((row) => row > current) || rows[rows.length - 1]
    : previous;
  scrollY = Math.max(0, (target - 1) * rowHeight);
  state.selected = { start: target, end: target };
  renderAll();
}

function clampToCodeLines(line) {
  const max = state.codeLineCount || state.flatLines.length;
  return Math.max(1, Math.min(max, line));
}

function takeMotionCount() {
  const count = Math.max(1, Number.parseInt(state.motionCount || "1", 10));
  state.motionCount = "";
  return count;
}

function moveComment(delta) {
  const comments = state.activeSession?.feedback || [];
  if (!comments.length) return;
  const current = state.focusedCommentIndex < 0 ? (delta > 0 ? -1 : 0) : state.focusedCommentIndex;
  state.focusedCommentIndex = Math.max(0, Math.min(comments.length - 1, current + delta));
  setFocusZone("queue");
  focusComment(comments[state.focusedCommentIndex]);
}

function toggleViewedActiveFile() {
  if (!state.activeFile || els.viewedFile.disabled) return;
  els.viewedFile.checked = !els.viewedFile.checked;
  els.viewedFile.dispatchEvent(new Event("change"));
}

function listenToShiftKey() {
  let pressed = false;
  window.addEventListener("keydown", (e) => { if (e.key === "Shift") pressed = true; });
  window.addEventListener("keyup", (e) => { if (e.key === "Shift") pressed = false; });
  return { isShiftPressed: () => pressed };
}

function registerReviewKeyboardNavigation() {
  const { isShiftPressed } = listenToShiftKey();

  const zoneMotion = (delta) => {
    const count = takeMotionCount();
    if (state.focusZone === "queue") moveComment(delta * count);
    else moveCursor(delta * count);
  };

  const zoneExtend = (delta) => {
    const count = takeMotionCount();
    if (state.focusZone === "queue") { moveComment(delta * count); return; }
    const current = state.selected.end || state.selected.start || Math.max(1, Math.floor(scrollY / rowHeight) + 1);
    const target = clampToCodeLines(current + delta * count);
    state.selected = { start: state.selected.start || target, end: target };
    const rect = els.canvas.getBoundingClientRect();
    const rowTop = rowTopForFlatIndex(target) ?? (target - 1) * rowHeight;
    if (rowTop < scrollY) scrollY = rowTop;
    if (rowTop + rowHeight > scrollY + rect.height) scrollY = rowTop + rowHeight - rect.height;
    state.inlineReviewOpen = false;
    renderAll();
  };

  const actions = {
    "?": () => els.shortcutsModal.classList.add("visible"),
    enter: () => {
      const row = canvasRows[state.cursorRow];
      if (row && (row.type === "finding-collapsed" || row.type === "finding-expanded")) {
        toggleFindingExpanded(row.data.finding.id);
      }
    },
    tab: () => toggleFocusZone(),
    " ": () => openInlineReviewForSelection({ focusInput: state.focusZone === "diff" }),
    arrowdown: () => isShiftPressed() ? zoneExtend(1) : zoneMotion(1),
    arrowup: () => isShiftPressed() ? zoneExtend(-1) : zoneMotion(-1),
    j: () => isShiftPressed() ? zoneExtend(1) : zoneMotion(1),
    k: () => isShiftPressed() ? zoneExtend(-1) : zoneMotion(-1),
    i: () => {
      if (!state.inlineReviewOpen) openInlineReviewForSelection();
      if (state.inlineReviewOpen) els.feedback.focus();
    },
    n: () => moveFile(1),
    p: () => moveFile(-1),
    v: () => toggleViewedActiveFile(),
    f: () => els.fileList.querySelector("button")?.focus(),
    escape: () => {
      state.motionCount = "";
      els.shortcutsModal.classList.remove("visible");
      els.commentsModal.classList.remove("visible");
      state.inlineReviewOpen = false;
      renderAll();
    },
  };

  window.addEventListener("keydown", async (event) => {
    if (event.key === "Escape" && isTypingTarget(event.target)) {
      event.preventDefault();
      event.target.blur();
      setFocusZone("diff");
      return;
    }
    if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
      event.preventDefault();
      if (isTypingTarget(event.target)) await saveFeedback();
      else await submitReview();
      return;
    }
    if (isTypingTarget(event.target) || event.metaKey || event.ctrlKey || event.altKey) return;

    const key = event.key.toLowerCase();
    if (/^[0-9]$/.test(key)) {
      if (key !== "0" || state.motionCount) {
        event.preventDefault();
        state.motionCount = `${state.motionCount}${key}`.slice(0, 3);
      }
      return;
    }

    const action = actions[key];
    if (!action) {
      state.motionCount = "";
      return;
    }
    event.preventDefault();
    action(event);
  });
}

registerReviewKeyboardNavigation();

window.addEventListener("resize", resizeCanvas);

async function boot() {
  if (MOCK) {
    state.projects = window.MOCK_PROJECTS || [];
    state.activeProject = state.projects[0] || null;
    if (state.activeProject) state.projectID = state.activeProject.id;
    state.walkthrough = await fetch("fixtures/walkthrough.json").then((response) => response.json());
    state.liveData = window.MOCK_SESSION || null;
    state.activeFile = state.liveData?.files[0] || null;
  } else {
    refreshSessions();
    fetchLiveDiff();
    state.pollInterval = setInterval(async () => {
      await Promise.all([fetchLiveDiff(), refreshSessions()]);
    }, 2000);
  }
  renderAll();
  resizeCanvas();
}

boot();

{
  const sessionID = new URLSearchParams(window.location.search).get("session");
  if (sessionID && !MOCK) {
    const check = async () => {
      await refreshSessions();
      const found = state.sessions.find((s) => s.id === sessionID);
      if (found) {
        selectSession(found);
      }
    };
    check();
  }
}
