// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { api, type Settings } from "@/lib/api";
import { TranscodeTab } from "./AdminMedia";

it("shows effective hardware thresholds and keeps the saved software settings", async ({ onTestFinished }) => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const host = document.body.appendChild(document.createElement("div"));
  const root = createRoot(host);
  const poll = vi.spyOn(api, "transcodeSummary").mockResolvedValue({
    enabled: true, mode: "hevc", available: false, error: "Check render device access", concurrency: 1,
    counts: { running: 0, queued: 0, done: 0, failed: 0, skipped: 0 }, bytesSaved: 0, jobs: [],
  });
  onTestFinished(() => {
    act(() => root.unmount());
    host.remove();
    poll.mockRestore();
    vi.unstubAllGlobals();
  });
  const render = (mode: string, minSavings: number) => {
    const s = { jellyfin: {}, transcode: { mode, minSavings, crf: 28, preset: 8, filmGrain: 0, nice: 10, concurrency: 3 } } as Settings;
    return act(async () => root.render(<TranscodeTab s={s} locked={{ TRANSCODE_MODE: true }} update={vi.fn()} />));
  };
  await render("hevc", 15);
  expect(host.querySelector<HTMLButtonElement>('[role="combobox"]')?.disabled).toBe(true);
  expect(host.textContent).toContain("Check render device access");
  expect(host.textContent).toMatch(/predict at least 35%.*shrink by at least 25%/);
  expect(host.querySelector('[aria-label="CRF"]')).toBeNull();
  expect(host.querySelector('[aria-label="Concurrency"]')).toBeNull();
  await render("hevc", 48);
  expect(host.textContent).toMatch(/predict at least 48%.*shrink by at least 48%/);
  await render("software", 15);
  expect(host.textContent).not.toContain("Check render device access");
  expect(host.querySelector<HTMLInputElement>('[aria-label="CRF"]')?.value).toBe("28");
  expect(host.querySelector<HTMLInputElement>('[aria-label="Concurrency"]')?.value).toBe("3");
});
