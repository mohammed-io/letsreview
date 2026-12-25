import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { navigate } from "../router";

type HarnessStatus = {
  id: string;
  name: string;
  description: string;
  binary: string;
  binaryPath?: string;
  adapter: string;
  adapterPath?: string;
  version?: string;
  installed: boolean;
  adapterFound: boolean;
  authenticated: boolean;
  ready: boolean;
  status: "ready" | "needs-auth" | "needs-setup" | string;
  statusDetail: string;
  setupInstructions: string[];
};

type HarnessesResponse = { harnesses: HarnessStatus[] };

async function fetchHarnesses(): Promise<HarnessesResponse> {
  const res = await fetch("/api/harnesses");
  if (!res.ok) throw new Error(`harnesses: ${res.status}`);
  return (await res.json()) as HarnessesResponse;
}

function statusLabel(h: HarnessStatus): string {
  if (h.status === "ready") return "Ready";
  if (h.status === "needs-auth") return "Not authenticated";
  return "Needs setup";
}

function statusColor(h: HarnessStatus): string {
  if (h.status === "ready") return "bg-acc-green";
  if (h.status === "needs-auth") return "bg-yellow-500";
  return "bg-crit";
}

function ProviderMark({ id }: { id: string }) {
  const letter = id === "claude" ? "✳" : id === "codex" ? "◉" : id === "opencode" ? "▣" : "✦";
  return (
    <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-border bg-ink-900 text-sm text-txt-hi">
      {letter}
    </span>
  );
}

export default function ProvidersPage() {
  const query = useQuery({
    queryKey: ["harnesses"],
    queryFn: fetchHarnesses,
    refetchInterval: 30_000,
  });
  const harnesses = query.data?.harnesses ?? [];
  const [selectedId, setSelectedId] = useState<string>("opencode");
  const selected = harnesses.find((h) => h.id === selectedId) ?? harnesses[0];

  return (
    <div className="min-h-full overflow-y-auto bg-ink-950 px-6 py-8 text-txt-hi">
      <div className="mx-auto max-w-6xl">
        <div className="mb-6 flex items-center justify-between gap-4">
          <div className="flex items-center gap-3">
            <button
              type="button"
              onClick={() => navigate("#/projects")}
              className="rounded-md border border-border px-2 py-1 text-xs text-txt-mid hover:border-ink-500 hover:text-txt-hi"
            >
              ← Back
            </button>
            <h1 className="text-2xl font-semibold tracking-tight">Providers</h1>
          </div>
          <button
            type="button"
            onClick={() => void query.refetch()}
            className="inline-flex items-center gap-2 rounded-md border border-border px-3 py-1.5 text-xs text-txt-mid hover:border-ink-500 hover:text-txt-hi"
          >
            {query.isFetching ? "Checking…" : "Refresh status"}
          </button>
        </div>

        {query.isError ? (
          <div role="alert" className="rounded-xl border border-crit/50 bg-ink-900 p-4 text-sm text-crit">
            Could not check providers: {query.error instanceof Error ? query.error.message : "unknown error"}
          </div>
        ) : null}

        <div className="grid gap-5 lg:grid-cols-[minmax(280px,360px)_minmax(0,1fr)]">
          <div className="overflow-hidden rounded-xl border border-border bg-card">
            {query.isPending ? (
              <div className="p-5 text-sm text-txt-lo">Checking installed providers…</div>
            ) : harnesses.length === 0 ? (
              <div className="p-5 text-sm text-txt-lo">No supported providers found.</div>
            ) : (
              <ul className="divide-y divide-border">
                {harnesses.map((h) => {
                  const active = selected?.id === h.id;
                  return (
                    <li key={h.id}>
                      <button
                        type="button"
                        onClick={() => setSelectedId(h.id)}
                        className={`flex w-full items-start gap-3 px-4 py-4 text-left transition-colors ${
                          active ? "bg-ink-850" : "hover:bg-ink-900"
                        }`}
                      >
                        <ProviderMark id={h.id} />
                        <span className="min-w-0 flex-1">
                          <span className="flex items-center gap-2">
                            <span className="truncate text-sm font-semibold text-txt-hi">{h.name}</span>
                            {h.version ? <span className="font-mono text-[11px] text-txt-faint">{h.version}</span> : null}
                          </span>
                          <span className="mt-1 flex items-center gap-2 text-xs text-txt-mid">
                            <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${statusColor(h)}`} />
                            <span className="truncate">{statusLabel(h)} · {h.statusDetail}</span>
                          </span>
                        </span>
                      </button>
                    </li>
                  );
                })}
              </ul>
            )}
          </div>

          {selected ? (
            <section className="rounded-xl border border-border bg-card p-5">
              <div className="flex items-start justify-between gap-4 border-b border-border pb-4">
                <div className="flex items-center gap-3">
                  <ProviderMark id={selected.id} />
                  <div>
                    <h2 className="text-lg font-semibold text-txt-hi">{selected.name}</h2>
                    <p className="mt-0.5 text-xs text-txt-lo">{selected.description}</p>
                  </div>
                </div>
                <span className="rounded-full border border-border px-2.5 py-1 font-mono text-[11px] text-txt-mid">
                  {selected.version ?? "version unknown"}
                </span>
              </div>

              <div className="mt-5">
                <h3 className="text-sm font-semibold text-txt-hi">Status</h3>
                <p className="mt-1 flex items-center gap-2 text-sm text-txt-mid">
                  <span className={`h-2 w-2 rounded-full ${statusColor(selected)}`} />
                  {statusLabel(selected)} · {selected.statusDetail}
                </p>
              </div>

              <div className="mt-5 grid gap-3 sm:grid-cols-2">
                <div className="rounded-lg border border-border bg-ink-900 p-3">
                  <div className="text-[11px] uppercase tracking-wide text-txt-faint">CLI binary</div>
                  <div className="mt-1 break-all font-mono text-xs text-txt-hi">{selected.binary}</div>
                  <div className="mt-1 break-all font-mono text-[11px] text-txt-lo">
                    {selected.binaryPath ?? "not found on PATH"}
                  </div>
                </div>
                <div className="rounded-lg border border-border bg-ink-900 p-3">
                  <div className="text-[11px] uppercase tracking-wide text-txt-faint">ACP adapter</div>
                  <div className="mt-1 break-all font-mono text-xs text-txt-hi">{selected.adapter}</div>
                  <div className="mt-1 break-all font-mono text-[11px] text-txt-lo">
                    {selected.adapterPath ?? "not found on PATH"}
                  </div>
                </div>
              </div>

              {selected.status !== "ready" ? (
                <div className="mt-5 rounded-lg border border-yellow-500/40 bg-ink-900 p-4">
                  <h3 className="text-sm font-semibold text-txt-hi">Setup instructions</h3>
                  <ol className="mt-2 list-decimal space-y-1.5 pl-5 text-sm text-txt-mid">
                    {selected.setupInstructions.map((step) => (
                      <li key={step}>
                        <span className="break-words font-mono text-xs text-txt-hi">{step}</span>
                      </li>
                    ))}
                  </ol>
                </div>
              ) : (
                <div className="mt-5 rounded-lg border border-acc-green/30 bg-ink-900 p-4 text-sm text-txt-mid">
                  {selected.name} is installed and authenticated. It is ready to run review passes through ACP.
                </div>
              )}
            </section>
          ) : null}
        </div>
      </div>
    </div>
  );
}
