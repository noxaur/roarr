import assert from "node:assert/strict";
import test from "node:test";
import { scenarios, selectScenarios } from "./routes.mjs";
import { summarize } from "./report.mjs";

function sample(score, ms) {
  return {
    runWarnings: [],
    categories: {
      performance: { score, auditRefs: [{ id: "first-contentful-paint", weight: 10 }] },
      "agentic-browsing": { score: 1, auditRefs: [{ id: "llms-txt", weight: 1 }] },
    },
    audits: {
      "roarr-page": { displayValue: "Severance, Season 1" },
      "first-contentful-paint": { score: 1, numericValue: ms },
      "llms-txt": { score: null, scoreDisplayMode: "notApplicable" },
    },
  };
}

test("uses per-metric medians, shows the score range and preserves unavailable results", () => {
  const result = summarize([sample(1, 150), sample(0.9, 100), sample(0, 2000)]);
  assert.deepEqual(result.scores, ["90 (0–100)", "N/A", "N/A", "N/A", "N/A"]);
  assert.equal(result.coverage, "N/A");
  assert.equal(result.values[0], 150);
  assert.equal(result.values[1], "N/A");
  assert.equal(summarize([sample(1, 100), sample(1, 200)]).values[0], 150);
  assert.equal(summarize([sample(1, 100), sample(1, null)]).values[0], "N/A");
});

test("keeps unweighted failures and errors even when the score is perfect", () => {
  const report = sample(1, 100);
  report.audits.labels = { id: "labels", score: 0, scoreDisplayMode: "binary" };
  report.audits.tree = { id: "tree", scoreDisplayMode: "error", errorMessage: "timeout" };
  assert.deepEqual(summarize([report]).issues, ["labels", "tree unavailable (timeout)"]);
});

test("refuses to report scores for an unverified page", () => {
  const report = sample(1, 100);
  report.audits["roarr-page"] = { errorMessage: "wrong tab" };
  assert.throws(() => summarize([report]), /wrong tab/);
});

test("identifies a change in the checks contributing to Agentic Browsing", () => {
  const before = sample(1, 100);
  const after = sample(1, 100);
  for (const r of [before, after]) {
    r.categories["agentic-browsing"].auditRefs.push({ id: "agent-accessibility-tree", weight: 1 });
    r.audits["agent-accessibility-tree"] = { score: 1 };
  }
  before.audits["llms-txt"] = { id: "llms-txt", score: 0, scoreDisplayMode: "binary" };
  assert.equal(summarize([before]).coverage, "2/2 (llms-txt, agent-accessibility-tree)");
  assert.equal(summarize([after]).coverage, "1/2 (agent-accessibility-tree)");
});

test("focused runs retain suite order and reject missing or unknown scenarios", () => {
  assert.deepEqual(selectScenarios(undefined), scenarios);
  assert.deepEqual(selectScenarios("mobile-home-large,desktop-tv,desktop-tv").map(s => s.id),
    ["desktop-tv", "mobile-home-large"]);
  for (const ids of ["", "desktop-tv,typo"]) assert.throws(() => selectScenarios(ids), /Unknown scenario/);
});
