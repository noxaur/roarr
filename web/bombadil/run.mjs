import { spawn } from "node:child_process";
import { once } from "node:events";
import { globSync } from "node:fs";
import { homedir } from "node:os";
import { delimiter, dirname } from "node:path";
import { parseArgs } from "node:util";
import { preview } from "vite";
import { server as api } from "../mock/server.mjs";

const suite = process.env.BOMBADIL_SUITE === "1";
const path = process.env.BOMBADIL_PATH ?? "/";
if (!path.startsWith("/") || path.startsWith("//")) throw new Error("Use a local path such as /tv/1");

const ui = await preview({
  configFile: false,
  build: { outDir: "../internal/webui/dist" },
  preview: { host: "127.0.0.1", port: 0 },
  plugins: [{
    name: "roarr-mock",
    configurePreviewServer({ httpServer, middlewares }) {
      httpServer.on("upgrade", (...args) => api.emit("upgrade", ...args));
      middlewares.use((req, res, next) => {
        if (req.url.startsWith("/api/")) api.emit("request", req, res);
        else next();
      });
    },
  }],
});

try {
  const url = `http://127.0.0.1:${ui.httpServer.address().port}${path}`;
  const args = process.argv.slice(2);
  const { values } = parseArgs({
    args,
    strict: false,
    options: { "chrome-variant": { type: "string" }, "time-limit": { type: "string" }, reproduce: { type: "string" } },
  });
  if (!values.headless) args.push("--headless");
  const variant = values["chrome-variant"];
  if (variant === undefined || variant === "headless-shell") {
    const cache = process.env.PLAYWRIGHT_BROWSERS_PATH || `${homedir()}/.cache/ms-playwright`;
    const shell = globSync(`${cache}/chromium_headless_shell-*/*/chrome-headless-shell`).sort().at(-1);
    if (shell) {
      process.env.PATH += delimiter + dirname(shell);
      if (variant === undefined) args.push("--chrome-variant", "headless-shell");
    }
  }
  if (values.reproduce === undefined) {
    if (!values["exit-on-violation"]) args.push("--exit-on-violation");
    const limit = values["time-limit"] ?? process.env.BOMBADIL_TIME ?? "1m";
    // Bombadil exits successfully if the run ends before a pending deadline.
    if (suite && typeof limit === "string" && limit.endsWith("s") && Number(limit.slice(0, -1)) < 7) {
      throw new Error("Use at least 7s per scenario so the startup and search checks can expire.");
    }
    if (values["time-limit"] === undefined) args.push("--time-limit", limit);
  }
  const spec = suite ? "bombadil/suite.ts" : "bombadil/roarr.ts";
  const child = spawn("bombadil", ["browser", "test", url, spec, ...args], { stdio: "inherit" });
  const [code] = await once(child, "exit");
  process.exitCode = code ?? 1;
} finally {
  await ui.close();
}
