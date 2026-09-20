import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// Development: `npm run dev` serves the SPA with HMR and proxies /api to the
// Go server (default 127.0.0.1:55492; override with LETSREVIEW_ADDR, e.g.
// when a second letsreview instance runs on another port). When the Go server
// is unreachable the app falls back to the bundled demo stack
// (public/demo.json), so the UI can be styled standalone.
// Production: `npm run build` writes dist/, which the Go binary embeds.
const proxyTarget = process.env.LETSREVIEW_ADDR ?? "http://127.0.0.1:55492";

export default defineConfig({
  plugins: [react()],
  // public/demo.json (the offline demo stack) is served natively by vite in
  // dev and copied into dist by the build; the Go binary also embeds
  // web/public and serves /demo.json itself, so the fallback always works.
  server: {
    proxy: {
      "/api": proxyTarget,
    },
  },
  build: {
    outDir: "dist",
  },
});
