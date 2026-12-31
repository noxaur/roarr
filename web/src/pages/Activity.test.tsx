import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, expect, it, vi } from "vitest";
import { ConfirmProvider } from "@/components/Confirm";
import { DownloadsDrawer } from "@/components/Downloads";
import { Router } from "@/lib/router";
import { useActivity } from "@/lib/store";
import { ActivityPage } from "./Activity";

const store = {
  activityErrors: {},
  verify: [
    { hash: "abc", state: "done", verdict: { level: "fail" } },
    { hash: "gone", title: "Nightfall", state: "done", rejected: true,
      regrab: { result: { missing: [22], grabs: null, message: "No suitable release found." } } },
  ],
  activity: [
    { id: "1", source: "roarr", title: "Overgeared", subtitle: "Season 1", status: "stalled", progress: 0.5,
      watch: { files: [{ index: 0, season: 1, episode: 1, imported: true }, { index: 1, season: 1, episode: 2 }] } },
    { id: "2", source: "roarr", title: "Overgeared", subtitle: "S01E08", status: "replacing", downloadId: "abc", progress: 0 },
    { id: "3", source: "sonarr", title: "Overgeared", subtitle: "S01E09", episodeIds: [109], status: "failed", href: "/tv/1",
      messages: ["No video found"], watch: { message: "No video found", files: [] } },
  ],
};
vi.mock("@/lib/store", () => ({ useActivity: vi.fn(() => store), useStore: () => store }));

afterEach(() => vi.unstubAllGlobals());

it("leaves the closed drawer unsubscribed from activity", () => {
  vi.mocked(useActivity).mockClear();
  renderToStaticMarkup(<DownloadsDrawer open={false} onOpenChange={() => {}} />);
  expect(useActivity).not.toHaveBeenCalled();
});

it("asks only for unresolved downloads and shows the reason and a named action together", () => {
  vi.stubGlobal("location", new URL("http://localhost/downloads"));
  const html = renderToStaticMarkup(<Router><ConfirmProvider><ActivityPage /></ConfirmProvider></Router>);
  const [attention, rest] = html.split("In flight");
  expect(attention).toContain("Action needed");
  expect(attention.match(/No video found/g)).toHaveLength(1);
  expect(attention).toContain('aria-label="Try another release for Overgeared S01E09"');
  expect(attention).toContain("Replacement failed");
  expect(attention).toContain("No suitable release found.");
  expect(attention).toContain("Dismiss");
  expect(attention).not.toMatch(/Keep anyway|Re-check/);
  expect(rest).toContain("Finding a replacement");
  expect(rest).toContain("No data is arriving");
  expect(rest).toContain("1 of 2 imported");
  expect(rest).not.toContain("Try another release");
});
