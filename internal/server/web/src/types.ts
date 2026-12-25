// ---------- domain types ----------
// These mirror the Go view model in internal/changestack exactly; the server
// builds the stack from the live working-tree diff (optionally merged with the
// review pipeline's layers-output.json / findings-output.json).

export type Severity = "critical" | "major" | "minor" | "trivial";

export type FileStatus = "added" | "modified" | "renamed" | "deleted" | "no-diff";

export type DiffRow =
  | {
      type: "ctx";
      oldNo: number;
      newNo: number;
      oldCode: string;
      newCode: string;
    }
  | {
      type: "add";
      newNo: number;
      newCode: string;
    }
  | {
      type: "del";
      oldNo: number;
      oldCode: string;
      delNewNo?: number;
      delNewCode?: string;
    };

export type DiffSection =
  | { type: "collapsed"; count: number }
  | { type: "rows"; rows: DiffRow[] };

/** One per-hunk change summary from the layering pass. */
export interface HunkSummary {
  /** New-file line range this summary describes (start === end: one line). */
  start: number;
  end: number;
  /** Attention-worthiness for a human reviewer. */
  severity: "high" | "medium" | "low" | string;
  text: string;
}

export interface LayerFile {
  path: string;
  lang: string;
  status: FileStatus;
  added: number;
  deleted: number;
  binary?: boolean;
  whitespaceOnly?: boolean;
  summary?: string;
  /** Changed hunks of this file in new-file line numbers (server-derived). */
  hunks?: Array<{ newStart: number; newEnd: number }>;
  /** Heuristic-only gitignore match inside the "Should be git ignored" layer. */
  maybeIgnored?: boolean;
  /** Raw unified diff for this file — the frontend parses and renders it. */
  diff: string;
  /**
   * Per-hunk change summaries from the layering pass (attention severity +
   * new-file line range each). Absent until the layers artifact lands.
   */
  hunkSummaries?: HunkSummary[];
}

export interface DiagramParticipant {
  name: string;
}

export interface DiagramMessage {
  from: number; // participant index
  to: number;
  label: string;
  self?: boolean;
}

export interface Diagram {
  title: string;
  participants: DiagramParticipant[];
  messages: DiagramMessage[];
}

export interface Layer {
  id: number;
  title: string;
  shortTitle: string;
  description: string;
  findings: number; // total finding count
  critical?: number;
  major?: number;
  minor?: number;
  trivial?: number;
  additions: number; // lines added across the layer's files
  deletions: number; // lines removed across the layer's files
  files: LayerFile[];
  diagrams: Diagram[];
}

export interface SecurityConcern {
  id: string; // F1, F2 ...
  title: string;
  detail: string;
  severity: "High" | "Critical";
  status: "Observed";
  files: string[];
  layerId: number;
  extra?: string;
  evidence: string[];
}

export interface BlastStat {
  label: string;
  count: number;
}

export interface BlastNode {
  id: string;
  kind: "layer" | "file";
  title: string;
  sub?: string;
  x: number;
  y: number;
  w?: number;
  lines?: number;
  tags?: string[];
  dependents?: number;
  security?: string[];
  impact?: "changed" | "upstream" | "downstream" | "impacted";
  stack?: number;
  filePath?: string;
  layerId?: number;
  why?: string;
}

export interface BlastEdge {
  from: string;
  to: string;
  kind: "changed" | "upstream" | "downstream" | "impacted";
  label?: string;
  badge?: string;
  confidence?: string;
  detail?: string;
}

// ---------- overview payload (GET /api/.../change-stack/overview) ----------

export interface PR {
  title: string;
  stackTitle: string;
  repo: string;
  number: number;
  owner: string;
  branch: string;
  totalFiles: number;
  openedBy: string;
  updated: string;
  state: string;
}

export interface OverviewStats {
  layers: { count: number; note: string; active: number };
  files: { count: number; added: string; removed: string };
  severity: {
    count: number;
    critical: number;
    major: number;
    minor: number;
    trivial: number;
  };
}

export interface Summary {
  whatChanged: string;
  whyItMatters: string;
  chips: Array<{ label: string; tone: "red" | "neutral" | "orange" }>;
}

export interface ReviewFinding {
  id: string;
  severity: string;
  file: string;
  line: number;
  title: string;
  detail: string;
  status: string;
  labels: string[];
  layerId: number;
}

export interface PreMergeChecks {
  severity: string;
  heading: string;
  sub: string;
  failed: Array<string | { name: string; status: string }>;
  passing: number;
}

export interface SecurityReview {
  risk: string;
  assessment: string;
  scope: string;
}

export interface Activity {
  counts: { comments: number; coderabbit: number; commits: number; housekeeping: number };
  items: Array<{ kind: string; title: string; when: string }>;
}

/** The whole stack view model served by the Go server (internal/changestack). */
export interface Stack {
  pr: PR;
  overviewStats: OverviewStats;
  summary: Summary;
  findings: ReviewFinding[];
  preMergeChecks: PreMergeChecks;
  securityReview: SecurityReview;
  activity: Activity;
  layers: Layer[];
  securityConcerns: SecurityConcern[];
  blastStats: BlastStat[];
  blastNodes: BlastNode[];
  blastEdges: BlastEdge[];
}

// ---------- review pipeline (POST /api/.../change-stack/pipeline) ----------

export type PipelinePassStatus = "idle" | "pending" | "running" | "done" | "failed";

export interface PipelinePass {
  name: "layers" | "describe" | "security" | "review" | "diagrams";
  title: string;
  status: Exclude<PipelinePassStatus, "idle">;
  harness: string;
  model: string;
  attempt: number;
  startedAt?: string;
  finishedAt?: string;
  durationMs: number;
  error?: string;
}

export interface PipelineSnapshot {
  overall: PipelinePassStatus;
  passes: PipelinePass[];
  updatedAt: string;
  /** Hash of the diff this run was generated from (provenance). */
  diffHash?: string;
  /** True when the live diff no longer matches diffHash — artifacts are from a previous run. */
  stale?: boolean;
}

// ---------- review feedback (server sessions + comments) ----------

export interface Feedback {
  id: string;
  sessionId: string;
  filePath: string;
  startLine: number;
  endLine: number;
  body: string;
  createdAt: string;
  resolved: boolean;
  resolvedAt?: string;
  /** Set once the comment was sent to the review agent ("Send to agent" gate). */
  sentAt?: string;
}

export interface ReviewSession {
  id: string;
  title: string;
  createdAt: string;
}

// ---------- app routes (hash based, per project) ----------
// Hashes carry the project ID so a review session is a shareable URL:
//   #/projects
//   #/project/<id>/overview
//   #/project/<id>/blast-radius
//   #/project/<id>/layers/<n>[?view=files|diagrams][&fileIndex=<i> | &file=<path>]
// Project-less forms (#/overview, #/layers/1) only exist in static demo
// preview; with a server the app redirects them to #/projects.

export type Route =
  | { name: "projects"; projectID?: string }
  | { name: "overview"; projectID?: string }
  | { name: "blast"; projectID?: string }
  | { name: "pipeline"; pass?: string; projectID?: string }
  | { name: "layer"; layerId: number; view?: "files" | "diagrams"; fileIndex?: number; projectID?: string }
  | { name: "files"; file?: string; /** Diff line to scroll to on arrival. */ line?: number; projectID?: string }
  | { name: "comments"; projectID?: string }
  | { name: "history"; projectID?: string }
  | { name: "settings"; projectID?: string };

/**
 * A route that always renders a project-scoped hash — what navigation uses.
 * Server-side pages pass their route's projectID explicitly: there is NO
 * fallback lookup, so a missing ID can only produce a project-less hash,
 * which on a server redirects to the projects list. Demo preview (no server)
 * navigates with project-less hashes by design.
 */
export function routeToHash(r: Route): string {
  const base = r.projectID ? `#/project/${r.projectID}` : "";
  const sep = base ? "/" : "/";
  switch (r.name) {
    case "projects":
      return "#/projects";
    case "overview":
      return `${base}${sep}overview`;
    case "blast":
      return `${base}${sep}blast-radius`;
    case "pipeline":
      return `${base}${sep}pipeline${r.pass ? `/${r.pass}` : ""}`;
    case "layer": {
      const params: string[] = [];
      if (r.view) params.push(`view=${r.view}`);
      if (r.fileIndex != null) params.push(`fileIndex=${r.fileIndex}`);
      const q = params.length ? `?${params.join("&")}` : "";
      return `${base}${sep}layers/${r.layerId}${q}`;
    }
    case "files": {
      const params: string[] = [];
      if (r.file) params.push(`file=${encodeURIComponent(r.file)}`);
      if (r.line) params.push(`line=${r.line}`);
      const q = params.length ? `?${params.join("&")}` : "";
      return `${base}${sep}files${q}`;
    }
    case "comments":
      return `${base}${sep}comments`;
    case "history":
      return `${base}${sep}history`;
    case "settings":
      return "#/settings";
  }
}

export function projectsHash(): string {
  return "#/projects";
}

export function parseHash(hash: string): Route {
  const h = hash.replace(/^#\/?/, "");
  if (h === "projects") return { name: "projects" };  // With a project segment: project/<id>/rest
  if (h === "settings") return { name: "settings" };
  const projectMatch = h.match(/^project\/([^/]+)\/?(.*)$/);
  const projectID = projectMatch ? projectMatch[1] : undefined;
  const rest = projectMatch ? projectMatch[2] : h;

  if (rest === "" || rest.includes("overview")) return { name: "overview", projectID };
  if (rest.includes("blast-radius")) return { name: "blast", projectID };
  if (rest === "pipeline" || rest.startsWith("pipeline/")) {
    const seg = rest.split("/")[1] ?? "";
    const pass = ["layers", "describe", "security", "review", "diagrams"].includes(seg) ? seg : undefined;
    return { name: "pipeline", pass, projectID };
  }
  if (rest === "settings") return { name: "settings", projectID };
  if (rest === "comments") return { name: "comments", projectID };
  if (rest === "history") return { name: "history", projectID };
  if (rest === "files" || rest.startsWith("files?")) {
    const params = new URLSearchParams(rest.split("?")[1] ?? "");
    const line = params.get("line");
    return {
      name: "files",
      file: params.get("file") ?? undefined,
      line: line ? Number(line) : undefined,
      projectID,
    };
  }
  const m = rest.match(/layers\/(\d+)/);
  if (m) {
    const layerId = Number(m[1]);
    const query = rest.split("?")[1] ?? "";
    const params = new URLSearchParams(query);
    const view = params.get("view");
    const file = params.get("file");
    // URLSearchParams.get already percent-decodes values (incl. %2F), so do
    // NOT decode again — a second decode corrupts names containing "%".
    if (view === "files") {
      const line = params.get("line");
      return { name: "files", file: file ?? undefined, line: line ? Number(line) : undefined, projectID };
    }
    if (view === "diagrams") return { name: "layer", layerId, view: "diagrams", projectID };
    const fileIndex = params.get("fileIndex");
    return {
      name: "layer",
      layerId,
      fileIndex: fileIndex != null ? Number(fileIndex) : undefined,
      projectID,
    };
  }
  return { name: "overview", projectID };
}
