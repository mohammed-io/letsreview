import { useMemo, useState } from "react";
import { useLayer } from "../lib/layer-api";
import { useRoute, navigate } from "../router";
import { routeToHash } from "../types";
import {
  IconChevronRight,
  IconFile,
  IconFolder,
  IconSearch,
} from "../ui/icons";
import {
  ancestorFolders,
  buildTree,
  filterTree,
  firstFolderPath,
  type FileNode,
  type TreeNode,
} from "./files/tree";
import { FileCard } from "./files/DiffCard";

// ---------- tree rows ----------

function Chevron({ open }: { open: boolean }) {
  return (
    <IconChevronRight
      className={`h-3 w-3 shrink-0 text-txt-faint transition-transform ${open ? "rotate-90" : ""}`}
    />
  );
}

function FileRow({
  node,
  depth,
  selected,
  onSelect,
}: {
  node: FileNode;
  depth: number;
  selected: boolean;
  onSelect: () => void;
}) {
  const { file } = node;
  const stripe =
    file.status === "added" || file.status === "renamed"
      ? "#e3b341"
      : file.status === "modified"
        ? "#8b8b94"
        : "transparent";
  const badge =
    file.status === "added"
      ? { text: "A", cls: "border-acc-green/40 text-acc-green" }
      : file.status === "modified"
        ? { text: "M", cls: "border-major/40 text-major" }
        : file.status === "renamed"
          ? { text: "R", cls: "border-acc-blue/40 text-acc-blue" }
          : null;
  const chip = file.whitespaceOnly
    ? "No diff"
    : file.binary || (file.added === 0 && file.deleted === 0)
      ? "0 diff"
      : null;
  return (
    <div
      role="button"
      onClick={onSelect}
      style={{ paddingLeft: 24 + depth * 16 }}
      className={`flex h-7 cursor-pointer items-center gap-1.5 rounded-md pr-2 ${
        selected ? "bg-ink-800 text-txt-hi" : "text-txt-mid hover:bg-ink-850"
      }`}
    >
      <span className="h-4 w-[3px] shrink-0 rounded-full" style={{ background: stripe }} />
      <span className="min-w-0 flex-1 truncate">{node.name}</span>
      {chip && (
        <span className="shrink-0 rounded border border-ink-600 px-1 text-[9px] text-txt-faint">
          {chip}
        </span>
      )}
      {badge && (
        <span
          className={`flex h-4 w-4 shrink-0 items-center justify-center rounded border text-[10px] font-semibold ${badge.cls}`}
        >
          {badge.text}
        </span>
      )}
    </div>
  );
}

function TreeRows({
  nodes,
  depth,
  openSet,
  selected,
  layerId,
  onToggle,
}: {
  nodes: TreeNode[];
  depth: number;
  openSet: Set<string> | null; // null → all folders open (search filtering)
  selected?: string;
  layerId: number;
  onToggle: (path: string) => void;
}) {
  if (nodes.length === 0) {
    return <div className="px-3 py-4 text-xs text-txt-faint">No matching files</div>;
  }
  return (
    <>
      {nodes.map((node) =>
        node.kind === "folder" ? (
          <div key={node.path}>
            <div
              role="button"
              onClick={() => onToggle(node.path)}
              style={{ paddingLeft: 8 + depth * 16 }}
              className="flex h-7 cursor-pointer items-center gap-1.5 rounded-md pr-2 text-txt-mid hover:bg-ink-850"
            >
              <Chevron open={openSet === null || openSet.has(node.path)} />
              <IconFolder className="h-3.5 w-3.5 shrink-0 text-txt-faint" />
              <span className="min-w-0 flex-1 truncate">{node.name}</span>
              <span className="ml-auto shrink-0 text-2xs text-txt-faint">{node.count}</span>
            </div>
            {(openSet === null || openSet.has(node.path)) && (
              <TreeRows
                nodes={node.children}
                depth={depth + 1}
                openSet={openSet}
                selected={selected}
                layerId={layerId}
                onToggle={onToggle}
              />
            )}
          </div>
        ) : (
          <FileRow
            key={node.path}
            node={node}
            depth={depth}
            selected={node.path === selected}
            onSelect={() =>
              navigate(routeToHash({ name: "files", layerId, file: node.path }))
            }
          />
        ),
      )}
    </>
  );
}

// ---------- page ----------

export default function FilesPage({
  layerId: layerIdProp,
  file: fileProp,
}: {
  layerId?: number;
  file?: string;
} = {}) {
  const route = useRoute();
  const layerId = layerIdProp ?? (route.name === "files" ? route.layerId : 0);
  const selected = fileProp ?? (route.name === "files" ? route.file : undefined);
  const layerEntry = useLayer(layerId);
  const layer = layerEntry.status === "ready" ? layerEntry.layer : undefined;
  const files = layer?.files ?? [];

  const [query, setQuery] = useState("");
  const [open, setOpen] = useState<Set<string>>(() => {
    const first = firstFolderPath(buildTree(files));
    return new Set(first ? [first] : []);
  });

  const tree = useMemo(() => buildTree(files), [files]);
  const filtered = useMemo(() => filterTree(tree, query), [tree, query]);
  const searching = query.trim() !== "";

  // Derived visibility: search forces every folder open; the selected file's
  // ancestors are always revealed so the selection is never hidden.
  const visibleOpen = useMemo(() => {
    if (searching) return null;
    const set = new Set(open);
    if (selected) {
      for (const folder of ancestorFolders(selected)) set.add(folder);
    }
    return set;
  }, [open, selected, searching]);

  const selectedFile = useMemo(
    () => (selected ? files.find((f) => f.path === selected) : undefined),
    [files, selected],
  );

  const toggle = (path: string) => {
    setOpen((prev) => {
      const next = new Set(prev);
      if (next.has(path)) next.delete(path);
      else next.add(path);
      return next;
    });
  };

  return (
    <div className="flex h-full min-w-0 flex-1">
      {/* left inner panel: file tree */}
      <div className="flex w-[300px] shrink-0 flex-col border-r border-ink-700 bg-[#0d0d0f]">
        <div className="p-2">
          <div className="relative">
            <IconSearch className="pointer-events-none absolute left-2.5 top-1/2 h-4 w-4 -translate-y-1/2 text-txt-faint" />
            <input
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              autoFocus
              placeholder="Search files…"
              className="h-8 w-full rounded-md border border-ink-600 bg-ink-850 pl-8 pr-2 text-sm text-txt-hi outline-none placeholder:text-txt-faint focus:border-acc-blue/50"
            />
          </div>
        </div>
        <div className="flex-1 overflow-y-auto py-1 text-[13px]">
          <TreeRows
            nodes={filtered}
            depth={0}
            openSet={visibleOpen}
            selected={selected}
            layerId={layerId}
            onToggle={toggle}
          />
        </div>
      </div>

      {/* right main: diff */}
      <div className="min-w-0 flex-1 overflow-y-auto bg-[#0d0d0f] p-4">
        {!layer ? (
          <div className="flex h-full items-center justify-center text-sm text-txt-faint">
            Layer not found
          </div>
        ) : !selectedFile ? (
          <div className="flex h-full flex-col items-center justify-center text-txt-faint">
            <IconFile className="h-8 w-8" />
            <div className="mt-3 text-sm">Select a file</div>
          </div>
        ) : (
          <div className="space-y-3">
            <FileCard file={selectedFile} />
          </div>
        )}
      </div>
    </div>
  );
}
