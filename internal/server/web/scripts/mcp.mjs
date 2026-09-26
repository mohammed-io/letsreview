#!/usr/bin/env node
// Dev-only playground for the MCP server: `npm run mcp` builds the Go
// binary (unless LETSREVIEW_BIN points at one) and launches the official
// MCP Inspector against `letsreview mcp` — the stdio MCP server. The
// Inspector UI opens on http://localhost:6274 (proxy on :6277); the MCP
// server joins whatever answers at LETSREVIEW_ADDR (default
// 127.0.0.1:55492) or boots an embedded one owning the configured
// database, so this works standalone too.
//
// Headless checks — everything after `--cli` is forwarded verbatim to the
// inspector's CLI mode:
//   npm run mcp -- --cli --method tools/list
//   npm run mcp -- --cli --method tools/call --tool-name get_pending_events \
//       --tool-arg sessionId=example
//
// The production binary never ships this file: it is referenced only from
// package.json scripts and is not part of the vite build.
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const webDir = path.dirname(fileURLToPath(import.meta.url));

function fail(message) {
  console.error(`letsreview mcp: ${message}`);
  process.exit(1);
}

// -a takes host:port (the CLI's resolveAddr spelling), so a URL-valued
// LETSREVIEW_ADDR works too.
const addr = (
  process.env.LETSREVIEW_ADDR ?? "127.0.0.1:55492"
)
  .replace(/^https?:\/\//, "")
  .replace(/\/+$/, "");

let bin = process.env.LETSREVIEW_BIN;
if (!bin) {
  bin = path.join(os.tmpdir(), "letsreview-dev", "letsreview");
  fs.mkdirSync(path.dirname(bin), { recursive: true });
  const build = spawnSync("go", ["build", "-o", bin, "."], {
    cwd: path.resolve(webDir, "..", "..", "..", ".."),
    stdio: "inherit",
  });
  if (build.status !== 0) {
    fail(
      `go build failed (exit ${build.status}) — set LETSREVIEW_BIN to a prebuilt binary to skip the build`,
    );
  }
}

const args = process.argv.slice(2);
const cli = args[0] === "--cli";
const forwarded = cli ? args.slice(1) : [];

// Prefer the locally installed inspector (pinned via package-lock when it
// is a devDependency); fall back to npx so a bare checkout works.
const localBin = path.resolve(
  webDir,
  "..",
  "node_modules",
  ".bin",
  "mcp-inspector",
);
const runner = fs.existsSync(localBin)
  ? [localBin]
  : ["npx", "-y", "@modelcontextprotocol/inspector"];

const argv = [
  ...runner,
  ...(cli ? ["--cli"] : []),
  bin,
  "mcp",
  "-a",
  addr,
  ...forwarded,
];
const res = spawnSync(argv[0], argv.slice(1), { stdio: "inherit" });
process.exit(res.status ?? 1);
