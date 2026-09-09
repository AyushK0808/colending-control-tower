import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// The build output is committed and embedded into the Go binary, so a clean
// clone can `go build` and serve the whole product without a Node toolchain.
//
// In development, `npm run dev` proxies the API to a locally running
// `go run ./cmd/ctl serve`, so the session cookie is same-origin in both modes
// and the SameSite=Strict cookie behaves identically.
export default defineConfig({
  plugins: [react()],
  server: {
    port: 5173,
    proxy: {
      "/api": { target: "http://localhost:8080", changeOrigin: false },
      "/healthz": { target: "http://localhost:8080", changeOrigin: false },
    },
  },
  build: {
    outDir: "dist",
    emptyOutDir: true,
    // Content-hashed asset names let the server cache them immutably.
    assetsDir: "assets",
    sourcemap: false,
  },
});
