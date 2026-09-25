import { useQuery } from "@tanstack/react-query";
import { keys, queryClient } from "./query";

/**
 * The registry of projects this server is reviewing. There is no default
 * project — the bare URL shows this list; every review lives under its own
 * #/project/<id>/… route. Closed projects drop their in-memory review state
 * (the repo's on-disk history is untouched).
 */

export interface ProjectInfo {
  id: string;
  repoPath: string;
  repo: string;
  createdAt: string;
  lastPing: string;
  pinned?: boolean;
}

interface ProjectsState {
  projects: ProjectInfo[];
  loaded: boolean;
}

async function fetchProjects(): Promise<ProjectInfo[]> {
  const res = await fetch("/api/projects");
  if (!res.ok) throw new Error(`projects: ${res.status}`);
  return (await res.json()) as ProjectInfo[];
}

/** Deregister a project — drops its in-memory review state. */
export async function closeProject(projectID: string): Promise<void> {
  const res = await fetch(`/api/projects/${projectID}`, { method: "DELETE" });
  if (!res.ok) throw new Error(`close: ${res.status}`);
  await queryClient.invalidateQueries({ queryKey: keys.projects });
}

/** Live project list, polling every 2s like the review views. */
export function useProjects(): ProjectsState {
  const query = useQuery({
    queryKey: keys.projects,
    refetchInterval: 2000,
    queryFn: fetchProjects,
  });
  return { projects: query.data ?? [], loaded: query.isSuccess };
}
