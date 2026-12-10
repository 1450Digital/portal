import { request } from "node:http";
import { homedir } from "node:os";
import { join } from "node:path";
import react from "@vitejs/plugin-react";
import { defineConfig, type Plugin } from "vite";

// In `vite dev` outside Tauri, /localapi/* goes to the daemon's unix socket
// so the screens can be checked in a plain browser against a real daemon.
// Only requests from this page are forwarded: they must carry the
// Portal-Client header (which a cross-origin page can't send without a
// preflight, and preflights are refused here).
function localapi(): Plugin {
  const home = process.env.PORTAL_HOME || join(process.env.XDG_CONFIG_HOME || join(homedir(), ".config"), "portal");
  const socketPath = process.env.PORTAL_SOCKET || join(home, "daemon.sock");
  return {
    name: "portal-localapi",
    configureServer(server) {
      server.middlewares.use("/localapi", (req, res) => {
        const origin = req.headers.origin;
        if (req.method === "OPTIONS" || !req.headers["portal-client"] || (origin && origin !== `http://${req.headers.host}`)) {
          res.statusCode = 403;
          res.end("forbidden");
          return;
        }
        const up = request(
          {
            socketPath,
            path: req.url,
            method: req.method,
            headers: { "Portal-Client": "desktop-dev", "Content-Type": "application/json" },
          },
          (r) => {
            res.statusCode = r.statusCode ?? 502;
            res.setHeader("Content-Type", r.headers["content-type"] ?? "application/json");
            r.pipe(res);
          },
        );
        up.on("error", () => {
          res.statusCode = 502;
          res.end(JSON.stringify({ error: "daemon not running" }));
        });
        req.pipe(up);
      });
    },
  };
}

// Tauri expects a fixed dev port and does not want Vite to clear its output.
export default defineConfig({
  plugins: [react(), localapi()],
  clearScreen: false,
  server: {
    port: 1420,
    strictPort: true,
    watch: { ignored: ["**/src-tauri/**"] },
  },
  build: {
    target: "safari16",
    outDir: "dist",
  },
});
