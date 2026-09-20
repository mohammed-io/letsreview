import type { LayerFile } from "../../types";

// ---------- file tree built from flat paths ----------

export interface FileNode {
  kind: "file";
  name: string;
  path: string;
  file: LayerFile;
}

export interface FolderNode {
  kind: "folder";
  name: string;
  path: string;
  children: TreeNode[];
  count: number; // files inside (recursive)
}

export type TreeNode = FileNode | FolderNode;

/** Build a sorted nested tree (folders first, then files) from flat file paths. */
export function buildTree(files: LayerFile[]): TreeNode[] {
  const root: FolderNode = { kind: "folder", name: "", path: "", children: [], count: 0 };
  for (const file of files) {
    const parts = file.path.split("/");
    let node = root;
    for (let i = 0; i < parts.length - 1; i++) {
      const path = parts.slice(0, i + 1).join("/");
      let child = node.children.find(
        (c): c is FolderNode => c.kind === "folder" && c.path === path,
      );
      if (!child) {
        child = { kind: "folder", name: parts[i], path, children: [], count: 0 };
        node.children.push(child);
      }
      node = child;
    }
    node.children.push({ kind: "file", name: parts[parts.length - 1], path: file.path, file });
  }
  sortChildren(root);
  assignCount(root);
  return root.children;
}

function sortChildren(node: FolderNode) {
  node.children.sort((a, b) => {
    if (a.kind !== b.kind) return a.kind === "folder" ? -1 : 1;
    return a.name.localeCompare(b.name);
  });
  for (const child of node.children) {
    if (child.kind === "folder") sortChildren(child);
  }
}

function assignCount(node: FolderNode): number {
  let n = 0;
  for (const child of node.children) {
    n += child.kind === "file" ? 1 : assignCount(child);
  }
  node.count = n;
  return n;
}

function countFilesIn(nodes: TreeNode[]): number {
  let n = 0;
  for (const node of nodes) {
    n += node.kind === "file" ? 1 : countFilesIn(node.children);
  }
  return n;
}

/** Keep only files whose path contains the query (case-insensitive); prunes empty folders. */
export function filterTree(nodes: TreeNode[], query: string): TreeNode[] {
  const q = query.trim().toLowerCase();
  if (!q) return nodes;
  const out: TreeNode[] = [];
  for (const node of nodes) {
    if (node.kind === "file") {
      if (node.path.toLowerCase().includes(q)) out.push(node);
    } else {
      const children = filterTree(node.children, query);
      if (children.length > 0) {
        out.push({ ...node, children, count: countFilesIn(children) });
      }
    }
  }
  return out;
}

/** Path of the first top-level folder, used as the initially-open folder. */
export function firstFolderPath(nodes: TreeNode[]): string | null {
  for (const node of nodes) {
    if (node.kind === "folder") return node.path;
  }
  return null;
}

/** All ancestor folder paths of a file path (for auto-revealing the selection). */
export function ancestorFolders(path: string): string[] {
  const parts = path.split("/");
  const out: string[] = [];
  for (let i = 1; i < parts.length; i++) {
    out.push(parts.slice(0, i).join("/"));
  }
  return out;
}
