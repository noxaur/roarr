import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, readFileSync, readdirSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";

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

if (!existsSync(deps) || !matches(deps, installKey())) {
  execFileSync("npm", ["ci", "--no-audit", "--no-fund"], { stdio: "inherit" });
  writeFileSync(deps, installKey());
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
