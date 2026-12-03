import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

export default defineConfig({
  plugins: [react()],
  // Relative asset paths let a proxy serve the page under any prefix.
  base: "./",
  build: {
    // The Go package embeds dist, which keeps a placeholder so it builds
    // before the frontend does. Vite empties only site.
    outDir: "dist/site",
    emptyOutDir: true,
  },
  server: {
    // `pnpm dev` serves the page and sends API calls to a local `spectre serve`.
    proxy: { "/spectre.v1.SpectreService": "http://127.0.0.1:50070" },
  },
});
