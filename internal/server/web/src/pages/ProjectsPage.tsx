import { useState } from "react";
import { useQueries } from "@tanstack/react-query";
import { navigate } from "../router";
import { projectsHash, type PipelineSnapshot, type Stack } from "../types";
import { closeProject, useProjects, type ProjectInfo } from "../lib/projects";
import { keys } from "../lib/query";
import { IconX } from "../ui/icons";

type Progress = { pipeline?: PipelineSnapshot; files?: number; findings?: number };

function relative(iso: string): string {
  const minutes = Math.max(0, Math.round((Date.now() - new Date(iso).getTime()) / 60_000));
  if (minutes < 1) return "just now";
  if (minutes < 90) return `${minutes}m ago`;
  const hours = Math.round(minutes / 60);
  return hours < 36 ? `${hours}h ago` : `${Math.round(hours / 24)}d ago`;
}

function presence(project: ProjectInfo): string {
  if (project.pinned) return "MCP session";
  return Date.now() - new Date(project.lastPing).getTime() < 30_000 ? "Live" : "Waiting for CLI";
}

function progressLabel(progress?: Progress): string {
  const pipeline = progress?.pipeline;
  if (!progress) return "Loading review status";
  if (!pipeline) return "Review status unavailable";
  if (pipeline.stale) return "Review from an earlier change";
  if (pipeline.overall === "failed") return "Review needs attention";
  if (pipeline.overall === "running" || pipeline.overall === "pending") {
    const running = pipeline.passes.find((pass) => pass.status === "running");
    return running ? `${running.title} in progress` : "Review in progress";
  }
  return pipeline.overall === "done" ? "Review complete" : "Review not started";
}

function useProgress(projects: ProjectInfo[]): Record<string, Progress> {
  const ids = projects.map((project) => project.id);
  const results = useQueries({
    queries: ids.map((id) => ({
      queryKey: keys.progress(id),
      refetchInterval: 10_000,
      queryFn: async (): Promise<Progress> => {
        const [pipeline, stack] = await Promise.allSettled([
          fetch(`/api/projects/${id}/change-stack/pipeline`).then((res) => {
            if (!res.ok) throw new Error(String(res.status));
            return res.json() as Promise<PipelineSnapshot>;
          }),
          fetch(`/api/projects/${id}/change-stack/overview`).then((res) => {
            if (!res.ok) throw new Error(String(res.status));
            return res.json() as Promise<Stack>;
          }),
        ]);
        return {
          pipeline:
            pipeline.status === "fulfilled" ? pipeline.value : undefined,
          files:
            stack.status === "fulfilled"
              ? stack.value.overviewStats.files.count
              : undefined,
          findings:
            stack.status === "fulfilled"
              ? stack.value.overviewStats.severity.count
              : undefined,
        };
      },
    })),
  });
  const out: Record<string, Progress> = {};
  results.forEach((result, i) => {
    if (result.data) out[ids[i]] = result.data;
  });
  return out;
}

function CloseButton({ project }: { project: ProjectInfo }) {
  const [armed, setArmed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  return <div className="flex flex-wrap items-center gap-2">
    {armed ? <>
      <span className="text-xs text-txt-mid">Close this project?</span>
      <button type="button" disabled={busy} className="text-xs font-semibold text-crit hover:underline focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring" onClick={() => {
        setBusy(true);
        setError(null);
        closeProject(project.id).then(() => navigate(projectsHash())).catch((e: Error) => {
          setError(e.message); setBusy(false);
        });
      }}>{busy ? "Closing…" : "Close project"}</button>
      <button type="button" disabled={busy} className="text-xs text-txt-lo hover:text-txt-hi focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring" onClick={() => setArmed(false)}>Cancel</button>
    </> : <button type="button" className="inline-flex items-center gap-1 text-xs text-txt-lo hover:text-txt-hi focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring" onClick={() => setArmed(true)} aria-label={`Close ${project.repo}`}><IconX size={12} /> Close</button>}
    {error ? <span role="alert" className="text-xs text-crit">{error}</span> : null}
  </div>;
}

function ProjectCard({ project, progress }: { project: ProjectInfo; progress?: Progress }) {
  const status = presence(project);
  const stages = progress?.pipeline?.passes ?? [];
  const complete = stages.filter((stage) => stage.status === "done").length;
  return <article className="rounded-xl border border-border bg-card p-[18px] transition-colors hover:border-ink-500 hover:bg-ink-850 sm:p-6 motion-reduce:transition-none">
    <div className="flex min-w-0 flex-wrap items-start justify-between gap-4">
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-2.5">
          <h2 className="truncate text-lg font-semibold tracking-tight text-txt-hi">{project.repo}</h2>
          <span className="inline-flex items-center gap-2 whitespace-nowrap rounded-full border border-border px-2 py-0.5 text-xs text-txt-mid"><span className={`h-1.5 w-1.5 rounded-full ${status === "Live" ? "bg-acc-green" : "bg-txt-lo"}`} />{status}</span>
        </div>
        <p className="mt-1 truncate font-mono text-xs text-txt-lo" title={project.repoPath}>{project.repoPath}</p>
      </div>
      <button type="button" className="inline-flex min-h-9 items-center gap-3 whitespace-nowrap rounded-md border border-ink-500 px-3 py-1.5 text-xs font-semibold text-primary transition-colors hover:border-primary hover:bg-accent focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring" onClick={() => navigate(`#/project/${project.id}/overview`)}>Open review <span aria-hidden="true">↗</span></button>
    </div>
    <div className="mt-6 grid grid-cols-2 gap-5 border-t border-border pt-5 sm:grid-cols-[minmax(0,2fr)_minmax(100px,.7fr)_minmax(100px,.7fr)] sm:gap-6">
      <div className="col-span-2 min-w-0 sm:col-span-1">
        <span className="font-mono text-[11px] tracking-wide text-txt-lo">Review progress</span>
        <strong className="mt-1 block text-sm font-medium text-txt-hi">{progressLabel(progress)}</strong>
        <div className="my-3 flex h-[5px] max-w-80 gap-[3px]" aria-label={stages.length ? `${complete} of ${stages.length} review stages complete` : "Review stages unavailable"}>
          {stages.length ? stages.map((stage) => <span key={stage.name} className={`min-w-0 flex-1 rounded-full ${stage.status === "done" ? "bg-acc-green" : stage.status === "running" ? "bg-primary" : stage.status === "failed" ? "bg-crit" : "bg-ink-500"}`} />) : <span className="flex-1 rounded-full bg-ink-500" />}
        </div>
        <span className="text-xs text-txt-lo">{stages.length ? `${complete} of ${stages.length} stages complete` : "Waiting for review details"}</span>
      </div>
      <div className="border-l border-border pl-4 sm:pl-6"><span className="font-mono text-[11px] tracking-wide text-txt-lo">Files changed</span><strong className="mt-1 block text-2xl font-semibold tabular-nums text-txt-hi">{progress?.files ?? "—"}</strong></div>
      <div className="border-l border-border pl-4 sm:pl-6"><span className="font-mono text-[11px] tracking-wide text-txt-lo">Findings</span><strong className="mt-1 block text-2xl font-semibold tabular-nums text-txt-hi">{progress?.findings ?? "—"}</strong></div>
    </div>
    <div className="mt-6 flex flex-col items-start justify-between gap-3 text-[11px] text-txt-lo sm:flex-row sm:items-center"><span>Started {relative(project.createdAt)} · Last seen {relative(project.lastPing)}</span><CloseButton project={project} /></div>
  </article>;
}

export default function ProjectsPage() {
  const { projects, loaded } = useProjects();
  const progress = useProgress(projects);
  const liveCount = projects.filter((project) => presence(project) === "Live").length;
  return <div className="h-full overflow-y-auto bg-ink-950"><div className="mx-auto w-full max-w-[1120px] px-5 py-8 sm:px-8 sm:py-12">
    <header className="flex flex-col items-start justify-between gap-6 sm:flex-row sm:items-end"><div><p className="font-mono text-[11px] uppercase tracking-[.13em] text-txt-lo">Local review workspace</p><h1 className="mt-3 text-[clamp(30px,4vw,42px)] font-semibold tracking-[-0.04em] text-txt-hi">Your projects</h1><p className="mt-2 max-w-[600px] text-sm leading-6 text-txt-mid">See where each review stands, then pick up in the change stack.</p></div><div className="inline-flex items-center gap-2 whitespace-nowrap rounded-full border border-border bg-card px-3 py-2 text-xs text-txt-mid"><span className="h-1.5 w-1.5 rounded-full bg-acc-green" />{liveCount} live <span className="text-txt-faint">/ {projects.length} open</span></div></header>
    <div className="mt-10 flex items-center justify-between gap-4 border-b border-ink-600 pb-3"><h2 className="text-sm font-medium text-txt-hi">Open projects</h2><span className="text-xs text-txt-lo">Run <code className="font-mono text-txt-mid">letsreview &lt;repo&gt;</code> to add one</span></div>
    <div className="mt-4 grid gap-3">{!loaded ? <div className="rounded-xl border border-border bg-card p-6" role="status"><div className="h-5 w-48 animate-pulse rounded bg-muted motion-reduce:animate-none" /><div className="mt-4 h-3 w-72 max-w-full animate-pulse rounded bg-muted motion-reduce:animate-none" /><p className="mt-7 text-sm text-txt-lo">Loading projects…</p></div> : projects.length === 0 ? <div className="rounded-xl border border-dashed border-ink-500 px-6 py-12 text-center"><h3 className="text-base font-medium text-txt-hi">No open projects</h3><p className="mt-2 text-sm text-txt-mid">Start a review from your terminal:</p><code className="mt-4 inline-block rounded-md border border-ink-600 bg-ink-850 px-3 py-2 font-mono text-xs text-txt-hi">letsreview ~/path/to/repo</code></div> : projects.map((project) => <ProjectCard key={project.id} project={project} progress={progress[project.id]} />)}</div>
  </div></div>;
}
