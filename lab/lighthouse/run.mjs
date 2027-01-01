import { spawn } from "node:child_process";
import { createHash } from "node:crypto";
import { once } from "node:events";
import { globSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { resolve } from "node:path";
import { createInterface } from "node:readline";
import lighthouse, { Audit, desktopConfig, Gatherer } from "lighthouse";
import puppeteer from "puppeteer-core";
import { pageEvidence, report } from "./report.mjs";
import { checkPage, routes, selectScenarios } from "./routes.mjs";

const [output, ...builds] = process.argv.slice(2);
const scenarios = selectScenarios(process.env.SCENARIOS);
const runs = Number(process.env.RUNS ?? 3);
if (!output || builds.length > 2 || !Number.isInteger(runs) || runs < 1) {
  throw new Error("Usage: RUNS=3 node lab/lighthouse/run.mjs OUTPUT [DIST [OTHER_DIST]]");
}
if (!builds.length) builds.push("internal/webui/dist");
const pages = builds.map(dir => ({
  dir: resolve(dir),
  index: createHash("sha256").update(readFileSync(resolve(dir, "index.html"))).digest("hex"),
}));
mkdirSync(output);

const cache = process.env.PLAYWRIGHT_BROWSERS_PATH || `${homedir()}/.cache/ms-playwright`;
const executablePath = process.env.CHROME_PATH ||
  globSync(`${cache}/chromium_headless_shell-*/*/chrome-headless-shell`).sort().at(-1);
if (!executablePath) throw new Error("Set CHROME_PATH to a Chrome or Chromium executable.");

// Collect on the audited document before Lighthouse's back/forward cache test
// navigates away. An informative audit keeps the evidence in each raw report.
class PageCheck extends Audit {
  static meta = {
    id: "roarr-page", title: "Rendered page", description: "Expected populated mock route and tab.",
    scoreDisplayMode: "informative", requiredArtifacts: ["RoarrPage"],
  };
  static audit({ RoarrPage }) {
    return { score: null, displayValue: RoarrPage };
  }
}

async function measure(browser, url, name, mobile, large, file) {
  const context = await browser.createBrowserContext();
  try {
    const page = await context.newPage();
    class Content extends Gatherer {
      meta = { supportedModes: ["navigation"] };
      getArtifact() {
        if (page.url() !== url) throw new Error(`Expected ${url}, got ${page.url()}`);
        return page.evaluate(checkPage, name, large);
      }
    }
    const config = {
      extends: "lighthouse:default", ...(mobile ? {} : desktopConfig),
      artifacts: [{ id: "RoarrPage", gatherer: Content }],
      audits: [PageCheck],
      categories: { performance: { auditRefs: [{ id: "roarr-page", weight: 0 }] } },
    };
    const { lhr } = await lighthouse(url, { output: "json" }, config, page);
    writeFileSync(file, JSON.stringify(lhr));
    console.log(file, pageEvidence(lhr), Object.values(lhr.categories).map(c => c.score ?? "N/A").join(" "));
  } finally {
    await context.close();
  }
}

async function suite(browser, large) {
  const selected = scenarios.filter(s => s.large === large);
  if (!selected.length) return;
  process.env.MOCK_LIBRARY_SIZE = large ? "2000" : "9";
  process.env.MOCK_REQUESTS = "1";
  delete process.env.MOCK_LATENCY;
  delete process.env.MOCK_SEARCH_ERROR;
  const { server } = await import(`../../web/mock/server.mjs?large=${large}`);
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  const child = spawn("go", ["run", "./lab/lighthouse", server.address().port, ...builds],
    { stdio: ["pipe", "pipe", "inherit"] });
  try {
    const lines = createInterface({ input: child.stdout })[Symbol.asyncIterator]();
    const origins = [];
    for (const _ of builds) {
      const { value } = await lines.next();
      if (!value) throw new Error("UI server failed to start");
      origins.push(value);
    }
    for (const { name, mobile, id } of selected) {
      for (let run = 1; run <= runs; run++) {
        const order = [...origins.keys()];
        if (run % 2 === 0) order.reverse();
        for (const i of order) {
          const file = `${output}/${id}.${i}.${run}.json`;
          await measure(browser, origins[i] + routes[name], name, mobile, large, file);
        }
      }
    }
  } finally {
    child.stdin.end();
    server.close();
  }
}

const browser = await puppeteer.launch({
  executablePath, headless: "shell", defaultViewport: null,
  args: ["--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1"],
});
try {
  writeFileSync(`${output}/run.json`, JSON.stringify({
    builds: pages, runs, scenarios: process.env.SCENARIOS, chrome: await browser.version(), node: process.version,
  }, null, 2));
  await suite(browser, false);
  await suite(browser, true);
} finally {
  await browser.close();
}
report(output);
