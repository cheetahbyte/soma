import { resolve } from "node:path"
import tailwindcss from "@tailwindcss/vite"
import react from "@vitejs/plugin-react"
import { defineConfig } from "vitest/config"

// Soma serves the build from its binary at /dashboard; see ../docs/web.md.
export default defineConfig({
  base: "/dashboard/",
  plugins: [react(), tailwindcss()],
  resolve: { alias: { "@": resolve(import.meta.dirname, "./src") } },
  build: { outDir: "dist/app", emptyOutDir: true },
  // Its CSS imports only load through Vite.
  test: { server: { deps: { inline: [/@scritto/] } } },
  server: {
    // cmd/dashboard-dev serves mock data here.
    // Keep the browser's Host: changes must come from the same origin.
    proxy: { "/dashboard/api": { target: "http://127.0.0.1:7700", changeOrigin: false } },
  },
})
