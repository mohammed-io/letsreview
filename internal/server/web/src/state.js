// Mock-mode state + computed layer statistics (spec v3 §5: counts are always
// computed client-side from patches+findings, never taken from fixtures).

import { fetchWalkthrough, mockSession } from "./api.js";
import { MOCK_PROJECTS } from "./mocks.js";

export async function loadMockState() {
  const walkthrough = await fetchWalkthrough();
  return {
    mock: true,
    projects: MOCK_PROJECTS,
    activeProject: MOCK_PROJECTS[0] || null,
    walkthrough,
    session: mockSession(),
  };
}

// Session diff stats (mock mode reads window.MOCK_SESSION.stats).
export function sessionStats() {
  const stats = window.MOCK_SESSION?.stats || {};
  return {
    files: stats.files ?? 0,
    additions: stats.additions ?? 0,
    deletions: stats.deletions ?? 0,
  };
}

// Per-layer computed stats: files touched, patch count, per-severity findings.
// A finding belongs to the layer of the patch whose new-side range contains
// its start line (nearest preceding patch of the same file as fallback).
export function layerStats(walkthrough) {
  const stats = new Map();
  const patchLayer = new Map();
  for (const layer of walkthrough?.layers || []) {
    for (const p of layer.patches) patchLayer.set(`${p.filePath}#${p.hunkIndex}`, layer.key);
    stats.set(layer.key, {
      files: new Set(layer.patches.map((p) => p.filePath)).size,
      patchCount: layer.patches.length,
      counts: { critical: 0, warning: 0, nit: 0, info: 0 },
    });
  }
  for (const finding of walkthrough?.findings || []) {
    let best = null;
    for (const p of walkthrough?.patches || []) {
      if (p.filePath !== finding.filePath || p.startLine <= 0) continue;
      if (p.startLine <= finding.startLine && (!best || p.startLine > best.startLine)) best = p;
    }
    if (!best) best = (walkthrough?.patches || []).find((p) => p.filePath === finding.filePath);
    if (!best) continue;
    const layerKey = patchLayer.get(`${best.filePath}#${best.hunkIndex}`);
    const entry = layerKey ? stats.get(layerKey) : null;
    if (entry) entry.counts[finding.severity] = (entry.counts[finding.severity] || 0) + 1;
  }
  return stats;
}

export function securitySummary(walkthrough) {
  const findings = (walkthrough?.findings || []).filter((f) => f.kind === "security");
  const surfaces = new Set((walkthrough?.patches || [])
    .filter((p) => /\/(access|auth|security)\//.test(p.filePath) || p.filePath.includes("authorize") || p.filePath.includes("share-links") || p.filePath.includes("rate-limit"))
    .map((p) => p.filePath));
  return { count: findings.length, surfaces: surfaces.size };
}
