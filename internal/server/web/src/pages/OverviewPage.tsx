import { useStack } from "../lib/api";
import StatCards from "./overview/StatCards";
import SummaryCard from "./overview/SummaryCard";

export default function OverviewPage() {
  const entry = useStack();
  const pr = entry.status === "ready" ? entry.stack.pr : undefined;

  if (entry.status === "error") {
    return (
      <div className="flex h-full items-center justify-center text-sm text-txt-faint">
        Could not load the change stack — is the letsreview server running?
      </div>
    );
  }

  if (entry.status === "loading") {
    return (
      <div className="h-full overflow-y-auto" role="status" aria-live="polite" aria-label="Loading review overview">
        <div className="mx-auto w-full max-w-[1180px] px-10 py-8">
          <div className="h-3 w-44 animate-pulse rounded bg-muted motion-reduce:animate-none" />
          <div className="mt-5 h-9 w-[min(580px,85%)] animate-pulse rounded bg-muted motion-reduce:animate-none" />
          <p className="mt-4 text-sm text-txt-lo">Opening the review and checking current changes…</p>
          <div className="mt-8 grid grid-cols-1 gap-4 lg:grid-cols-3" aria-hidden="true">
            {[0, 1, 2].map((item) => <div key={item} className="rounded-xl border border-border bg-card p-5"><div className="h-3 w-24 animate-pulse rounded bg-muted motion-reduce:animate-none" /><div className="mt-7 h-8 w-16 animate-pulse rounded bg-muted motion-reduce:animate-none" /><div className="mt-6 h-2 w-full animate-pulse rounded bg-muted motion-reduce:animate-none" /></div>)}
          </div>
          <div className="mt-4 min-h-48 rounded-xl border border-border bg-card p-5" aria-hidden="true"><div className="h-4 w-40 animate-pulse rounded bg-muted motion-reduce:animate-none" /><div className="mt-6 h-3 w-[75%] animate-pulse rounded bg-muted motion-reduce:animate-none" /><div className="mt-3 h-3 w-[60%] animate-pulse rounded bg-muted motion-reduce:animate-none" /></div>
        </div>
      </div>
    );
  }

  return (
    <div className="h-full overflow-y-auto">
      <div className="mx-auto w-full max-w-[1180px] px-10 py-8">
        <div className="flex items-center gap-1.5 text-xs text-txt-lo">
          <span>Opened by</span>
          <span className="inline-block h-4 w-4 rounded-full bg-gradient-to-br from-blue-400 to-purple-500" />
          <span className="font-semibold text-txt-mid">{pr?.openedBy ?? "…"}</span>
          <span>· updated {pr?.updated ?? "…"}</span>
        </div>

        <h1 className="mt-1 text-[34px] font-bold tracking-tight text-txt-hi">
          {pr?.stackTitle ?? "Loading review…"}
        </h1>

        <StatCards />

        <SummaryCard />
      </div>
    </div>
  );
}
