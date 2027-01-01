import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { routes, selectScenarios } from "./routes.mjs";

const categories = ["performance", "accessibility", "best-practices", "seo", "agentic-browsing"];
const metrics = ["first-contentful-paint", "largest-contentful-paint", "speed-index", "total-blocking-time", "cumulative-layout-shift", "mainthread-work-breakdown", "total-byte-weight"];

function median(values) {
  if (!values.length || !values.every(Number.isFinite)) return null;
  const sorted = values.toSorted((a, b) => a - b);
  const mid = Math.floor(sorted.length / 2);
  return sorted.length % 2 ? sorted[mid] : (sorted[mid - 1] + sorted[mid]) / 2;
}

export function pageEvidence({ audits, runtimeError }) {
  const page = audits["roarr-page"];
  if (runtimeError || !page?.displayValue || page.errorMessage) {
    throw new Error(runtimeError?.message ?? page?.errorMessage ?? "Missing page evidence");
  }
  return page.displayValue;
}

export function summarize(reports) {
  const issues = new Set();
  const coverage = new Set();
  for (const report of reports) {
    pageEvidence(report);
    const { audits, categories, runWarnings } = report;
    for (const warning of runWarnings) issues.add(warning);
    for (const a of Object.values(audits)) {
      if (a.scoreDisplayMode === "error") issues.add(`${a.id} unavailable (${a.errorMessage})`);
      if (a.score === 0 && a.scoreDisplayMode === "binary") issues.add(a.id);
    }
    const refs = categories["agentic-browsing"]?.auditRefs ?? [];
    const scored = refs.filter(({ id }) => Number.isFinite(audits[id]?.score));
    coverage.add(scored.length ? `${scored.length}/${refs.length} (${scored.map(ref => ref.id).join(", ")})` : "N/A");
  }
  const scores = categories.map(id => {
    const samples = reports.map(r => {
      const category = r.categories[id];
      if (!category?.auditRefs.some(ref => ref.weight > 0 && Number.isFinite(r.audits[ref.id]?.score))) return null;
      return category.score;
    });
    const score = median(samples);
    if (score === null) return "N/A";
    const lo = Math.min(...samples), hi = Math.max(...samples);
    const range = lo === hi ? "" : ` (${Math.round(lo * 100)}–${Math.round(hi * 100)})`;
    return Number((score * 100).toFixed(1)) + range;
  });
  const values = metrics.map(id => {
    const value = median(reports.map(r => r.audits[id]?.numericValue));
    if (value === null) return "N/A";
    if (id === "cumulative-layout-shift") return value.toFixed(4);
    return Math.round(id === "total-byte-weight" ? value / 1024 : value);
  });
  return { scores, values, issues: [...issues], coverage: [...coverage].join(" or ") };
}

export function report(dir) {
  const read = file => JSON.parse(readFileSync(join(dir, file), "utf8"));
  const { builds, runs, chrome, node, scenarios } = read("run.json");
  const rows = [], findings = [], sources = [];
  let version;
  for (const { name, mobile, large, id: scenario } of selectScenarios(scenarios)) {
    const title = `${mobile ? "Mobile" : "Desktop"} \`${routes[name]}\`${large ? " (2,000)" : ""}`;
    const summaries = builds.map((_, i) => {
      const files = Array.from({ length: runs }, (_, k) => `${scenario}.${i}.${k + 1}.json`);
      const reports = files.map(read);
      for (const r of reports) {
        version ??= r.lighthouseVersion;
        const url = new URL(r.requestedUrl);
        if (version !== r.lighthouseVersion || r.configSettings.formFactor !== (mobile ? "mobile" : "desktop") ||
            url.pathname + url.hash !== routes[name]) throw new Error(`Mismatched reports for ${scenario}`);
      }
      const summary = summarize(reports);
      const label = `${title} · ${i + 1}`;
      const links = files.map((f, j) => `[${j + 1}](${f})`).join(" ");
      sources.push(`| ${label} | ${pageEvidence(reports[0])} | ${summary.coverage} | ${links} |`);
      if (summary.issues.length) findings.push(`- ${label} — ${summary.issues.join(", ")}`);
      return summary;
    });
    const compare = key => summaries[0][key].map((_, n) => summaries.map(s => s[key][n]).join(" → ")).join(" | ");
    rows.push({ title, scores: compare("scores"), values: compare("values") });
  }
  writeFileSync(join(dir, "report.md"), [
    "# roarr Lighthouse navigation", "",
    `Lighthouse ${version} · ${chrome} · Node ${node} · ${runs} cold run${runs === 1 ? "" : "s"} per page and build.`,
    ...(scenarios === undefined ? [] : [`Selected scenarios only: ${scenarios}.`, ""]),
    "Each run uses a fresh browser context. Paired builds alternate order. Tables show medians in build order and score ranges in parentheses. N/A means at least one measurement was unavailable.", "",
    ...builds.map(({ dir, index }, i) => `${i + 1}. \`${dir}\` · index.html SHA-256 \`${index}\``), "",
    "## Scores", "",
    "| Route | Performance | Accessibility | Best practices | SEO | Agentic browsing |",
    "|---|---|---|---|---|---|",
    ...rows.map(r => `| ${r.title} | ${r.scores} |`), "",
    "## Metrics", "",
    "Times in ms. Transfer size includes HTTP resources, excluding WebSocket frames.", "",
    "| Route | FCP | LCP | Speed index | Blocking | CLS | Main thread | KiB |",
    "|---|---|---|---|---|---|---|---|",
    ...rows.map(r => `| ${r.title} | ${r.values} |`), "",
    "## Failed binary audits, audit errors and run warnings", "",
    ...(findings.length ? findings : ["None."]), "",
    "## Page evidence and raw reports", "",
    "Compare Agentic Browsing scores only where the same checks were scored. See each JSON for unscored checks and performance diagnostics.", "",
    "| Route · build | Verified content | Agentic checks scored | Runs |", "|---|---|---|---|", ...sources, "",
  ].join("\n"));
}
