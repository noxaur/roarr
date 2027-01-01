import { createHash } from "node:crypto";
import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { availableParallelism } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { brotliCompressSync, brotliDecompressSync, constants, gzipSync } from "node:zlib";
import type { Plugin } from "vite";
import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

const target = process.env.ROARR_API ?? "http://localhost:3999";
const outDir = fileURLToPath(new URL("../internal/webui/dist", import.meta.url));

// The fonts the first screen paints with. Preloading them starts the download
// with the HTML instead of after the CSS has been parsed.
const FIRST_FONTS = [/^assets\/inter-latin-opsz-normal-.*\.woff2$/, /^assets\/dm-mono-latin-400-normal-.*\.woff2$/];

function preloadFonts(): Plugin {
  return {
    name: "roarr-preload-fonts",
    apply: "build",
    transformIndexHtml: {
      order: "post",
      handler(_html, ctx) {
        const files = Object.keys(ctx.bundle ?? {});
        return FIRST_FONTS.flatMap((re) => files.filter((f) => re.test(f))).map((f) => ({
          tag: "link",
          attrs: { rel: "preload", href: `/${f}`, as: "font", type: "font/woff2", crossorigin: "" },
          injectTo: "head" as const,
        }));
      },
    },
  };
}

// roarr serves these files from the binary as they are. Compressing them once
// at build time costs nothing per request (see server.static).
function precompress(): Plugin {
  const previous = new Map<string, Buffer>();
  const digest = (raw: Buffer) => createHash("sha256").update(raw).digest("hex");
  return {
    name: "roarr-precompress",
    apply: "build",
    buildStart() {
      // Vite empties outDir before writing. Index the last build by decoded
      // content so a changed filename or a damaged sidecar cannot give a stale hit.
      previous.clear();
      if (!existsSync(outDir)) return;
      for (const entry of readdirSync(outDir, { recursive: true, withFileTypes: true })) {
        if (!entry.isFile() || !entry.name.endsWith(".br")) continue;
        try {
          const data = readFileSync(join(entry.parentPath, entry.name));
          // Node's types omit the info overload. Decoding alone accepts trailing junk.
          const decoded = brotliDecompressSync(data, { info: true }) as unknown as {
            engine: { bytesWritten: number }; buffer: Buffer;
          };
          if (decoded.engine.bytesWritten === data.length) previous.set(digest(decoded.buffer), data);
        } catch {
          // Rebuild missing or corrupt entries.
        }
      }
    },
    closeBundle() {
      for (const entry of readdirSync(outDir, { recursive: true, withFileTypes: true })) {
        if (!entry.isFile()) continue;
        const f = join(entry.parentPath, entry.name);
        if (!/\.(js|css|html|svg|json)$/.test(f)) continue;
        const raw = readFileSync(f);
        if (raw.length < 1024) continue;
        writeFileSync(`${f}.br`, previous.get(digest(raw)) ?? brotliCompressSync(raw, { params: { [constants.BROTLI_PARAM_QUALITY]: 11, [constants.BROTLI_PARAM_SIZE_HINT]: raw.length } }));
        writeFileSync(`${f}.gz`, gzipSync(raw, { level: 9 }));
      }
    },
  };
}

// Built assets go straight into the Go embed directory.
export default defineConfig({
  test: { minWorkers: 1, maxWorkers: Math.min(4, availableParallelism()) },
  plugins: [react(), tailwindcss(), preloadFonts(), precompress()],
  resolve: { alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) } },
  build: {
    outDir,
    emptyOutDir: true,
    target: "es2022",
    chunkSizeWarningLimit: 500,
    rollupOptions: {
      output: {
        // Libraries change less often than roarr: a release that only
        // touches roarr's code leaves this chunk in the browser cache.
        // React only: other libraries are split by the pages that use them.
        manualChunks: (id) => (/\/node_modules\/(\.pnpm\/)?(react|react-dom|scheduler)\//.test(id) ? "vendor" : undefined),
      },
    },
  },
  server: {
    proxy: {
      // Go checks the browser's Origin against Host during the upgrade.
      "/api/live": { target, ws: true },
      "/api": { target, changeOrigin: true },
    },
  },
});
