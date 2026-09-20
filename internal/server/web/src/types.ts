// ---------- domain types ----------
// These mirror the Go view model in internal/changestack exactly; the server
// builds the stack from the live working-tree diff (optionally merged with the
// review pipeline's layers-output.json / findings-output.json).

export type Severity = "critical" | "major" | "minor" | "trivial";

export type FileStatus = "added" | "modified" | "renamed" | "deleted" | "no-diff";

export interface CommitChip {
  author: string;
  date: string;
}

export interface DiffComment {
  author: string;
  avatarText: string;
  date: string;
  body: string;
  labels: string[];
}

export interface GutterChip {
  kind: "add" | "del";
  text: string; // e.g. `type DeviceFallbackKind`
  range: string; // e.g. `59-59`
}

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
      chips?: GutterChip[];
      comment?: DiffComment;
    }
  | {
      type: "del";
      oldNo: number;
      oldCode: string;
      delNewNo?: number;
      delNewCode?: string;
      chips?: GutterChip[];
      comment?: DiffComment;
    };

export type DiffSection =
  | { type: "collapsed"; count: number }
  | { type: "rows"; rows: DiffRow[] };

export interface LayerFile {
  path: string;
  lang: string;
  status: FileStatus;
  added: number;
  deleted: number;
  binary?: boolean;
  whitespaceOnly?: boolean;
  summary?: string;
  sections: DiffSection[];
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
}

export interface BlastEdge {
  from: string;
  to: string;
  kind: "changed" | "upstream" | "downstream" | "impacted";
  label?: string;
  badge?: string;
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
}

export interface ReviewSession {
  id: string;
  title: string;
  createdAt: string;
}

// ---------- app routes (hash based, per project) ----------
// Hashes carry the project ID so a review session is a shareable URL:
//   #/project/<id>/overview
//   #/project/<id>/blast-radius
//   #/project/<id>/layers/<n>[?view=files|diagrams][&fileIndex=<i> | &file=<path>]
// Project-less forms (#/overview, #/layers/1) resolve to the default project.

export type Route =
  | { name: "overview"; projectID?: string }
  | { name: "blast"; projectID?: string }
  | { name: "layer"; layerId: number; view?: "files" | "diagrams"; fileIndex?: number; projectID?: string }
  | { name: "files"; layerId: number; file?: string; projectID?: string };

// Fallback project used by routeToHash when a route doesn't carry one; set by
// the data layer once the server's default project is known.
let fallbackProjectID = "";

export function setDefaultProjectID(id: string) {
  if (id) fallbackProjectID = id;
}

function projectSegment(projectID?: string): string {
  const id = projectID || fallbackProjectID;
  return id ? `project/${id}` : "";
}

export function routeToHash(r: Route): string {
  const base = `#/${projectSegment(r.projectID)}`;
  const sep = base.endsWith("/") ? "" : "/";
  switch (r.name) {
    case "overview":
      return `${base}${sep}overview`;
    case "blast":
      return `${base}${sep}blast-radius`;
    case "layer": {
      const params: string[] = [];
      if (r.view) params.push(`view=${r.view}`);
      if (r.fileIndex != null) params.push(`fileIndex=${r.fileIndex}`);
      const q = params.length ? `?${params.join("&")}` : "";
      return `${base}${sep}layers/${r.layerId}${q}`;
    }
    case "files":
      return `${base}${sep}layers/${r.layerId}?view=files${r.file ? `&file=${encodeURIComponent(r.file)}` : ""}`;
  }
}

export function parseHash(hash: string): Route {
  const h = hash.replace(/^#\/?/, "");
  // With a project segment: project/<id>/rest
  const projectMatch = h.match(/^project\/([^/]+)\/?(.*)$/);
  const projectID = projectMatch ? projectMatch[1] : undefined;
  const rest = projectMatch ? projectMatch[2] : h;

  if (rest === "" || rest.includes("overview")) return { name: "overview", projectID };
  if (rest.includes("blast-radius")) return { name: "blast", projectID };
  const m = rest.match(/layers\/(\d+)/);
  if (m) {
    const layerId = Number(m[1]);
    const query = rest.split("?")[1] ?? "";
    const params = new URLSearchParams(query);
    const view = params.get("view");
    const file = params.get("file");
    // URLSearchParams.get already percent-decodes values (incl. %2F), so do
    // NOT decode again — a second decode corrupts names containing "%".
    if (view === "files")
      return { name: "files", layerId, file: file ?? undefined, projectID };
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
