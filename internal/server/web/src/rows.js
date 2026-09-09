// Pure row model for the React diff column (spec v3 §11 layer-view anatomy).
// One flat row list per filtered diff: file-header -> (file comments) ->
// per hunk [patch-card, hunk-header, line rows, finding rows, comment pins].
// Selection/cursor are flat row indexes handled by the keybinding layer.

export function lineNumberOf(line) {
  return line.newNumber || line.oldNumber || 0;
}

export function walkthroughPatches(walkthrough) {
  return walkthrough?.patches || [];
}

export function isSecuritySurface(path) {
  return /\/(access|auth|security)\//.test(path) || path.includes("authorize") || path.includes("share-links") || path.includes("rate-limit");
}

export function visibleFilesForLayer(walkthrough, files, activeLayer) {
  if (activeLayer === "overview") return files;
  if (activeLayer === "security") {
    const surfaces = new Set(files.filter((f) => isSecuritySurface(f.path)).map((f) => f.path));
    for (const f of walkthrough?.findings || []) {
      if (f.kind === "security") surfaces.add(f.filePath);
    }
    return files.filter((f) => surfaces.has(f.path));
  }
  const paths = new Set(walkthroughPatches(walkthrough).filter((p) => p.layerKey === activeLayer).map((p) => p.filePath));
  return files.filter((f) => paths.has(f.path));
}

export function hunkVisible(walkthrough, file, hunkIndex, activeLayer) {
  if (activeLayer === "overview" || activeLayer === "security") return true;
  const patch = walkthroughPatches(walkthrough).find((p) => p.filePath === file.path && p.hunkIndex === hunkIndex);
  return patch?.layerKey === activeLayer;
}

export function fileLayers(walkthrough) {
  const map = new Map();
  for (const p of walkthroughPatches(walkthrough)) {
    if (!map.has(p.filePath)) map.set(p.filePath, new Set());
    map.get(p.filePath).add(p.layerKey);
  }
  return map;
}

export function fileLayersCount(walkthrough, filePath) {
  return fileLayers(walkthrough).get(filePath)?.size || 0;
}

export function fileLayerNames(walkthrough, filePath) {
  const keys = [...(fileLayers(walkthrough).get(filePath) || [])];
  const byKey = new Map((walkthrough?.layers || []).map((l) => [l.key, l]));
  return keys.map((key) => byKey.get(key)?.label || key);
}

// comments: array of { id, filePath, startLine, endLine, body, fileLevel }
export function buildRows({ files, walkthrough, dismissed, expanded, collapsedFiles, comments, activeLayer }) {
  const rows = [];
  const patchByKey = new Map(walkthroughPatches(walkthrough).map((p) => [p.filePath + "#" + p.hunkIndex, p]));
  const findingsByPath = new Map();
  for (const finding of walkthrough?.findings || []) {
    if (!findingsByPath.has(finding.filePath)) findingsByPath.set(finding.filePath, []);
    findingsByPath.get(finding.filePath).push(finding);
  }

  for (const file of files) {
    if (!file) continue;
    rows.push({ type: "file-header", id: `fh:${file.path}`, file, viewed: false });
    for (const comment of comments.filter((c) => c.filePath === file.path && c.fileLevel)) {
      rows.push({ type: "comment-pin", id: `pin:${comment.id}`, file, comment });
    }
    if (collapsedFiles.has(file.path)) continue;

    const findingsByStart = new Map();
    for (const finding of findingsByPath.get(file.path) || []) {
      if (!findingsByStart.has(finding.startLine)) findingsByStart.set(finding.startLine, []);
      findingsByStart.get(finding.startLine).push(finding);
    }
    const pinAfter = new Map();
    for (const comment of comments.filter((c) => c.filePath === file.path && !c.fileLevel)) {
      const end = Math.max(comment.startLine, comment.endLine);
      if (!pinAfter.has(end)) pinAfter.set(end, []);
      pinAfter.get(end).push(comment);
    }

    for (let hunkIndex = 0; hunkIndex < file.hunks.length; hunkIndex++) {
      const hunk = file.hunks[hunkIndex];
      if (!hunkVisible(walkthrough, file, hunkIndex, activeLayer)) continue;
      const patch = patchByKey.get(file.path + "#" + hunkIndex);
      if (patch) {
        rows.push({ type: "patch-card", id: `pc:${file.path}#${hunkIndex}`, file, patch });
      }
      rows.push({ type: "hunk-header", id: `hh:${file.path}#${hunkIndex}`, file, header: hunk.header });
      for (const line of hunk.lines) {
        const number = lineNumberOf(line);
        rows.push({ type: "diff-line", id: `dl:${file.path}:${number}:${line.kind}`, file, line, hunkIndex });
        for (const finding of findingsByStart.get(number) || []) {
          if (dismissed.has(finding.id)) {
            rows.push({ type: "finding-stub", id: `fs:${finding.id}`, file, finding, dismissed: true });
          } else if (expanded.has(finding.id)) {
            rows.push({ type: "finding-expanded", id: `fx:${finding.id}`, file, finding, dismissed: false });
          } else {
            rows.push({ type: "finding-collapsed", id: `fc:${finding.id}`, file, finding, dismissed: false });
          }
        }
        for (const comment of pinAfter.get(number) || []) {
          rows.push({ type: "comment-pin", id: `pin:${comment.id}`, file, comment });
        }
      }
    }
  }
  return rows;
}

export function rowCountByType(rows) {
  const counts = {};
  for (const row of rows) counts[row.type] = (counts[row.type] || 0) + 1;
  return counts;
}

export function nearestLineRowIndex(rows, fromIndex) {
  if (!rows.length) return null;
  const start = Math.max(0, Math.min(rows.length - 1, fromIndex));
  for (let i = start; i < rows.length; i++) if (rows[i].type === "diff-line") return i;
  for (let i = start - 1; i >= 0; i--) if (rows[i].type === "diff-line") return i;
  return null;
}

export function fileHeaderRows(rows) {
  return rows.reduce((acc, row, index) => {
    if (row.type === "file-header") acc.push(index);
    return acc;
  }, []);
}

export function fileTypeIcon(path) {
  if (path.endsWith(".tsx")) return "⚛️";
  if (path.endsWith(".ts") || path.endsWith(".mts")) return "🟦";
  if (path.endsWith(".js") || path.endsWith(".mjs") || path.endsWith(".jsx")) return "🟨";
  if (path.endsWith(".json") || path.endsWith(".jsonc")) return "⚙️";
  if (path.endsWith(".md")) return "📝";
  if (path.endsWith(".erb")) return "🎨";
  if (path.endsWith(".toml") || path.endsWith(".yaml") || path.endsWith(".yml")) return "🔧";
  return "📄";
}

export function statusColor(status) {
  return { added: "#3fb950", deleted: "#f85149", renamed: "#58a6ff", modified: "#d29922" }[status] || "#8b949e";
}
