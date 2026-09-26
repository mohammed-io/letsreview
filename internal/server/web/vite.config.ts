import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// Development: `npm run dev` serves the SPA with HMR on prod-minus-one
// (default 127.0.0.1:55491) and proxies /api to the Go server (default
// 127.0.0.1:55492; override with LETSREVIEW_ADDR, e.g. when a second
// letsreview instance runs on another port). When the Go server
// is unreachable the app falls back to the bundled demo stack
// (public/demo.json), so the UI can be styled standalone.
// Production: `npm run build` writes dist/, which the Go binary embeds.
const proxyTarget = process.env.LETSREVIEW_ADDR ?? "http://127.0.0.1:55492";

// Dev port tracks the Go server: prod port minus one, so the pair never
// collides and a second instance stays paired
// (LETSREVIEW_ADDR=...:55599 -> dev :55598).
function devPortFor(target: string): number {
  const m = target.match(/:(\d+)(?:\/|$)/);
  const prod = m ? parseInt(m[1], 10) : 55492;
  return prod - 1;
}

export default defineConfig({
  plugins: [react()],
  // public/demo.json (the offline demo stack) is served natively by vite in
  // dev and copied into dist by the build; the Go binary also embeds
  // web/public and serves /demo.json itself, so the fallback always works.
  server: {
    host: "127.0.0.1",
    port: devPortFor(proxyTarget),
    strictPort: true,
    proxy: {
      "/api": {
        target: proxyTarget,
        changeOrigin: true,
        // The Go server's CSRF guard rejects state-changing requests whose
        // Origin is not the backend's own host:port (lifecycle.go). The
        // browser sends the vite origin, so the proxy rewrites it to the
        // backend's — the production binary serves same-origin and never
        // takes this path.
        configure: (proxy) => {
          proxy.on("proxyReq", (proxyReq) => {
            // The guard validates Origin AND Referer when present, so the
            // proxy rewrites both to the backend origin.
            proxyReq.setHeader("Origin", proxyTarget);
            if (proxyReq.getHeader("Referer")) {
              proxyReq.setHeader("Referer", proxyTarget);
            }
          });
        },
      },
    },
  },
  build: {
    outDir: "dist",
  },
});
