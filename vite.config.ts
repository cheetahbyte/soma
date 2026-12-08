import { resolve } from "node:path"
import tailwindcss from "@tailwindcss/vite"
import react from "@vitejs/plugin-react"
import { defineConfig } from "vite"

// Soma serves the build from its binary at /dashboard; see docs/web.md.
export default defineConfig({
  base: "/dashboard/",
  plugins: [react(), tailwindcss()],
  resolve: { alias: { "@": resolve(import.meta.dirname, "./src") } },
  build: { outDir: "server/webdist/app", emptyOutDir: true },
  server: {
    // scripts/dashboard-dev serves mock data here.
    proxy: { "/dashboard/api": "http://127.0.0.1:7700" },
  },
})
