import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

export default defineConfig({
  plugins: [react()],
  experimental: {
    renderBuiltUrl(filename, { hostType }) {
      if (hostType === "js") {
        return {
          runtime: `((window.__AXON_BASE_PATH__||"")+"/"+${JSON.stringify(filename)})`,
        };
      }
      if (hostType === "css") {
        return { relative: true };
      }
      return { relative: false };
    },
  },
  server: {
    port: 5173,
    proxy: {
      "/healthz": "http://127.0.0.1:7788",
      "/api": "http://127.0.0.1:7788",
      "/ws": {
        target: "ws://127.0.0.1:7788",
        ws: true
      }
    }
  }
});
