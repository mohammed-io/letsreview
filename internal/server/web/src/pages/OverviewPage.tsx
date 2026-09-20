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
