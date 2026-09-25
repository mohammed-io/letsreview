import { useMemo, useState, type ReactNode } from "react";
import type { DiffRow, DiffSection, LayerFile, ReviewFinding } from "../../types";
import { useStack } from "../../lib/api";
import { IconBtn } from "../../ui/kit";
import {
  IconCheckCircle,
  IconChevronRight,
  IconComment,
  IconCopy,
  IconFile,
} from "../../ui/icons";
import { FindingBlock } from "../layer/DiffRow";
import { FileHighlightProvider, type SideName } from "../../lib/gpu-highlight";
import { Code } from "./highlight";
import { parseUnifiedDiff } from "./parseDiff";

// ---------- shared bits ----------

function basename(path: string): string {
  const i = path.lastIndexOf("/");
  return i === -1 ? path : path.slice(i + 1);
}

function FilePath({ path }: { path: string }) {
  const i = path.lastIndexOf("/");
  const dir = i === -1 ? "" : path.slice(0, i + 1);
  return (
    <span className="min-w-0 truncate font-mono text-[13px] text-txt-hi">
      {dir && <span className="text-txt-faint">{dir}</span>}
      {basename(path)}
    </span>
  );
}

function CopyBtn({ path }: { path: string }) {
  const [copied, setCopied] = useState(false);
  const copy = () => {
    try {
      void navigator.clipboard?.writeText(path);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1200);
    } catch {
      setCopied(false);
    }
  };
  return (
    <IconBtn label={copied ? "Copied" : "Copy path"} onClick={copy}>
      {copied ? (
        <IconCheckCircle className="h-4 w-4 text-acc-green" />
      ) : (
        <IconCopy className="h-4 w-4" />
      )}
    </IconBtn>
  );
}

// ---------- split diff rows ----------

interface Half {
  tone: "plain" | "add" | "del" | "hatch";
  no?: number;
  code?: string;
}

function halvesOf(row: DiffRow): [Half, Half] {
  switch (row.type) {
    case "ctx":
      return [
        { tone: "plain", no: row.oldNo, code: row.oldCode },
        { tone: "plain", no: row.newNo, code: row.newCode },
      ];
    case "add":
      return [{ tone: "hatch" }, { tone: "add", no: row.newNo, code: row.newCode }];
    case "del":
      return row.delNewCode != null
        ? [
            { tone: "del", no: row.oldNo, code: row.oldCode },
            { tone: "add", no: row.delNewNo, code: row.delNewCode },
          ]
        : [{ tone: "del", no: row.oldNo, code: row.oldCode }, { tone: "hatch" }];
  }
}

const HATCH =
  "repeating-linear-gradient(45deg, rgba(255,255,255,0.028) 0px, rgba(255,255,255,0.028) 3px, transparent 3px, transparent 7px)";

function HalfCell({
  half,
  highlightWs,
  side,
}: {
  half: Half;
  highlightWs?: boolean;
  side: SideName;
}) {
  const tone = half.tone;
  const bg =
    tone === "add"
      ? "border-l-2 border-diff-addBar bg-diff-addBg"
      : tone === "del"
        ? "border-l-2 border-diff-delBar bg-diff-delBg"
        : "border-l-2 border-transparent";
  if (tone === "hatch") {
    return (
      <div className="flex min-h-[22px] border-l-2 border-transparent" style={{ backgroundImage: HATCH }}>
        <div className="w-10 shrink-0" />
        <div className="pl-3" />
      </div>
    );
  }
  return (
    <div className={`flex min-h-[22px] ${bg}`}>
      <div className="w-10 shrink-0 select-none pr-2 pt-px text-right font-mono text-xs leading-[22px] text-[#6e7681]">
        {half.no ?? ""}
      </div>
      <div className="min-w-0 flex-1 whitespace-pre-wrap [overflow-wrap:break-word] pl-3 font-mono text-[13px] leading-[22px]">
        <Code code={half.code ?? ""} highlightWs={highlightWs} side={side} no={half.no} />
      </div>
    </div>
  );
}

function SplitRow({
  left,
  right,
  highlightWs,
}: {
  left: Half;
  right: Half;
  highlightWs?: boolean;
}) {
  return (
    <div className="grid grid-cols-2">
      <HalfCell half={left} highlightWs={highlightWs} side="old" />
      <HalfCell half={right} highlightWs={highlightWs} side="new" />
    </div>
  );
}

function CollapsedBar({ count }: { count: number }) {
  return (
    <div className="flex h-8 items-center gap-2 border-y border-ink-700 bg-ink-850 px-3 text-xs text-txt-lo">
      <IconChevronRight className="h-3 w-3 shrink-0 text-txt-faint" />
      <span>{count} unmodified lines</span>
    </div>
  );
}

function RowsGrid({ rows, findingsByLine }: { rows: DiffRow[]; findingsByLine: Map<number, ReviewFinding[]> }) {
  return (
    <div className="overflow-x-auto">
      {rows.map((row, i) => {
        const [left, right] = halvesOf(row);
        // A finding anchors under its line: the new-file number on the right
        // pane for added lines, the old-file number for deletions.
        const line = right.tone === "add" ? right.no : left.tone === "del" ? left.no : undefined;
        const lineFindings = line != null ? findingsByLine.get(line) : undefined;
        return (
          <div key={i}>
            <SplitRow left={left} right={right} />
            {lineFindings?.map((f) => (
              <FindingBlock key={f.id} finding={f} />
            ))}
          </div>
        );
      })}
    </div>
  );
}

// ---------- whitespace-only body ----------

function whitespacePairs(
  sections: DiffSection[],
): Array<{ left: Half; right: Half }> {
  const out: Array<{ left: Half; right: Half }> = [];
  for (const section of sections) {
    if (section.type !== "rows") continue;
    for (const row of section.rows) {
      if (row.type === "ctx" && row.oldCode !== row.newCode) {
        out.push({
          left: { tone: "plain", no: row.oldNo, code: row.oldCode },
          right: { tone: "plain", no: row.newNo, code: row.newCode },
        });
      } else if (
        row.type === "del" &&
        row.delNewCode != null &&
        row.delNewCode !== row.oldCode
      ) {
        out.push({
          left: { tone: "del", no: row.oldNo, code: row.oldCode },
          right: { tone: "add", no: row.delNewNo, code: row.delNewCode },
        });
      }
    }
  }
  return out;
}

function WhitespaceBody({
  file,
  sections,
  showWs,
  onToggle,
}: {
  file: LayerFile;
  sections: DiffSection[];
  showWs: boolean;
  onToggle: () => void;
}) {
  if (!showWs) {
    return (
      <div className="flex flex-col items-center rounded-b-lg border border-t-0 border-ink-700 bg-[#131316] py-16 text-center">
        <IconFile className="h-8 w-8 text-txt-faint" />
        <div className="mt-3 font-mono text-sm text-txt-hi">Whitespace changes only</div>
        <div className="mt-1 text-xs leading-5 text-txt-lo">
          This file's only changes are whitespace, hidden by
          <br />
          your Hide whitespace setting.
        </div>
        <button
          onClick={onToggle}
          className="mt-3 text-xs text-acc-orange transition-colors hover:text-[#fdba74]"
        >
          Show whitespace
        </button>
      </div>
    );
  }
  const pairs = whitespacePairs(sections);
  return (
    <div className="rounded-b-lg border border-t-0 border-ink-700">
      {pairs.length === 0 ? (
        <div className="py-10 text-center text-xs text-txt-faint">
          No whitespace-only lines recorded.
        </div>
      ) : (
        pairs.map((pair, i) => (
          <SplitRow key={i} left={pair.left} right={pair.right} highlightWs />
        ))
      )}
    </div>
  );
}

// ---------- file diff card ----------

export function FileCard({ file }: { file: LayerFile }) {
  const [collapsed, setCollapsed] = useState(false);
  const [showWs, setShowWs] = useState(false);
  const [viewed, setViewed] = useState(false);
  const sections = useMemo(() => parseUnifiedDiff(file.diff), [file.diff]);

  // Pipeline findings for this file, anchored at their reported line.
  const stackEntry = useStack();
  const fileFindings = useMemo(
    () =>
      stackEntry.status === "ready"
        ? stackEntry.stack.findings.filter((f) => f.file === file.path)
        : [],
    [stackEntry, file.path],
  );
  const findingsByLine = useMemo(() => {
    const map = new Map<number, ReviewFinding[]>();
    for (const f of fileFindings) {
      if (!f.line) continue;
      map.set(f.line, [...(map.get(f.line) ?? []), f]);
    }
    return map;
  }, [fileFindings]);
  const claimable = useMemo(() => {
    const set = new Set<number>();
    for (const section of sections) {
      if (section.type !== "rows") continue;
      for (const row of section.rows) {
        if (row.type === "add") set.add(row.newNo);
        else if (row.type === "del") set.add(row.oldNo);
      }
    }
    return set;
  }, [sections]);
  const unanchoredFindings = useMemo(
    () => fileFindings.filter((f) => f.line === 0 || !claimable.has(f.line)),
    [fileFindings, claimable],
  );

  const header: ReactNode = (
    <div className="flex h-10 items-center gap-2 rounded-t-lg border-b border-ink-700 bg-[#17171a] px-3">
      <button
        onClick={() => setCollapsed((c) => !c)}
        aria-label={collapsed ? "Expand file" : "Collapse file"}
        className="shrink-0 text-txt-faint transition-colors hover:text-txt-mid"
      >
        <IconChevronRight
          className={`h-3.5 w-3.5 transition-transform ${collapsed ? "" : "rotate-90"}`}
        />
      </button>
      <FilePath path={file.path} />
      <div className="ml-auto flex shrink-0 items-center gap-2">
        {file.whitespaceOnly ? (
          <CopyBtn path={file.path} />
        ) : (
          <>
            <span className="font-mono text-2xs text-acc-green">+{file.added}</span>
            <span className="font-mono text-2xs text-crit">−{file.deleted}</span>
            <IconBtn label="Add comment">
              <IconComment className="h-4 w-4" />
            </IconBtn>
            <button
              onClick={() => setViewed((v) => !v)}
              className={`flex h-7 items-center gap-1.5 rounded-md border px-2 text-xs transition-colors ${
                viewed
                  ? "border-acc-green/40 text-acc-green"
                  : "border-ink-600 text-txt-mid hover:bg-ink-700"
              }`}
            >
              <IconCheckCircle className="h-3.5 w-3.5" />
              Mark viewed
            </button>
            <CopyBtn path={file.path} />
          </>
        )}
      </div>
    </div>
  );

  if (file.whitespaceOnly) {
    return (
      <div>
        {header}
        {!collapsed && (
          <WhitespaceBody file={file} sections={sections} showWs={showWs} onToggle={() => setShowWs((s) => !s)} />
        )}
      </div>
    );
  }

  return (
    <div className="rounded-lg">
      {header}
      {!collapsed && (
        <FileHighlightProvider path={file.path} sections={sections}>
          <div className="rounded-b-lg border border-t-0 border-ink-700 bg-[#131316]">
            {unanchoredFindings.map((f) => (
              <FindingBlock key={f.id} finding={f} showLine={f.line !== 0} />
            ))}
            {sections.map((section, i) =>
              section.type === "collapsed" ? (
                <CollapsedBar key={i} count={section.count} />
              ) : (
                <RowsGrid key={i} rows={section.rows} findingsByLine={findingsByLine} />
              ),
            )}
          </div>
        </FileHighlightProvider>
      )}
    </div>
  );
}
