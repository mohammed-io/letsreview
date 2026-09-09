import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// Development: `npm run dev` serves the SPA on :5173 with HMR and proxies
// /api and /fixtures to the Go server on :55492 (two-terminal workflow —
// see HANDBOOK.md Development).
// Production: `npm run build` writes dist/, which the Go binary embeds.
export default defineConfig({
  plugins: [react()],
  server: {
    proxy: {
      "/api": "http://127.0.0.1:55492",
      "/fixtures": "http://127.0.0.1:55492",
    },
  },
  build: {
    outDir: "dist",
  },
});
