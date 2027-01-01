import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, readdirSync, renameSync, rmSync, statSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { dirname, join } from "node:path";

const dist = "../internal/webui/dist";
const deps = "node_modules/.roarr-deps";
const bundle = "node_modules/.roarr-bundle";

function fingerprint(paths, env = []) {
  const hash = createHash("sha256").update(JSON.stringify(env));
  function add(path) {
    if (statSync(path).isDirectory()) {
      for (const name of readdirSync(path).sort()) add(join(path, name));
    } else {
      const data = readFileSync(path);
      hash.update(JSON.stringify([path, data.length])).update(data);
    }
  }
  for (const path of paths) if (existsSync(path)) add(path);
  return hash.digest("hex");
}

function matches(path, key) {
  return existsSync(path) && readFileSync(path, "utf8") === key;
}

function installKey() {
  // npm's hidden lockfile survives a deleted module file. Check the paths
  // too, excluding generated caches and our own markers.
  const installed = readdirSync("node_modules", { recursive: true })
    .filter(name => !name.startsWith(".") || name.startsWith(".bin/")).sort();
  return fingerprint(
    ["package.json", "package-lock.json", ".npmrc", "node_modules/.package-lock.json"],
    [process.version, process.platform, process.arch, process.env.NODE_ENV, installed],
  );
}

// Only seed a new checkout. A deleted marker or damaged install still
// requests a real npm ci. Never share writable files between worktrees.
function seedArchive() {
  if (process.env.CI || process.env.ESBUILD_BINARY_PATH || existsSync("node_modules") || process.platform !== "linux") return;
  const root = process.env.XDG_CACHE_HOME || join(homedir(), ".cache");
  const config = execFileSync("npm", ["config", "list", "--json"], { encoding: "utf8" });
  const key = fingerprint(["package.json", "package-lock.json", ".npmrc"], [
    "v2", process.version, process.arch, process.env.NODE_ENV, config,
  ]);
  return join(root, "roarr", "npm", key + ".tar");
}

if (!existsSync(deps) || !matches(deps, installKey())) {
  const archive = seedArchive();
  let restored = false;
  if (archive && existsSync(archive)) {
    try {
      execFileSync("tar", ["-xf", archive, "node_modules"]);
      restored = matches(deps, installKey());
    } catch {
      // npm ci replaces an incomplete extraction.
    }
  }
  if (!restored) {
    execFileSync("npm", ["ci", "--prefer-offline", "--no-audit", "--no-fund"], { stdio: "inherit" });
    writeFileSync(deps, installKey());
    if (archive) {
      const temp = archive + "." + process.pid;
      try {
        const dir = dirname(archive);
        mkdirSync(dir, { recursive: true, mode: 0o700 });
        execFileSync("tar", ["-cf", temp, "node_modules"]);
        renameSync(temp, archive);
        // One snapshot is ~200 MiB. Keep only the latest dependency set.
        for (const name of readdirSync(dir)) {
          const path = join(dir, name);
          if (/^[a-f0-9]{64}\.tar$/.test(name) && path !== archive) rmSync(path, { force: true });
        }
      } catch {
        rmSync(temp, { force: true });
      }
    }
  }
}

// Include paths as well as contents so deleting a source or a built asset invalidates the bundle.
const sources = readdirSync(".").filter(name => !["node_modules", "dist", "tsconfig.tsbuildinfo"].includes(name));
const env = Object.entries(process.env).filter(([key]) => key.startsWith("VITE_")).sort();
// Tailwind also consults the repository's ignore rules when scanning web/.
const input = fingerprint(["../.gitignore", ...sources.sort()], env);
if (!matches(bundle, input + fingerprint([dist]))) {
  execFileSync("npm", ["run", "build"], { stdio: "inherit" });
  writeFileSync(join(dist, ".keep"), "");
  writeFileSync(bundle, input + fingerprint([dist]));
}
