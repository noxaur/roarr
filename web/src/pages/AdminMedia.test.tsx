// @vitest-environment happy-dom
import { createAgent } from "@ui-sdk/react/agent";
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { ConfirmProvider } from "@/components/Confirm";
import { api, type Settings, type TranscodeStatus } from "@/lib/api";
import * as format from "@/lib/format";
import { ImportTab, TranscodeTab } from "./AdminMedia";

vi.mock("@/lib/store", () => ({ useStore: () => ({}) }));

it("skips blocklist rendering on edits and unblocks against the latest import poll", async ({ onTestFinished }) => {
  vi.useFakeTimers();
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const host = document.createElement("div");
  const root = createRoot(host);
  onTestFinished(() => {
    act(() => root.unmount());
    vi.restoreAllMocks();
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  const saved = { mode: "native", standalone: true };
  const item = { id: "a", release: "First", reason: "Failed", at: new Date(Date.now() - 58_000).toISOString() };
  const summary = { ...saved, jobs: [], fileCount: 1, takeover: { running: false, shows: 0, movies: 0, files: 0 }, blocklist: [item] };
  const poll = vi.spyOn(api, "imports").mockImplementation(async () => structuredClone(summary));
  const ago = vi.spyOn(format, "ago");
  let finish!: () => void;
  const unblock = vi.spyOn(api, "unblock").mockImplementation(() => new Promise((resolve) => {
    finish = () => resolve({ ok: true });
  }));
  const render = (tvRoot: string) => {
    const s = { import: { ...saved, tvRoot } } as Settings;
    return act(async () => root.render(
      <ConfirmProvider><ImportTab s={s} saved={saved} locked={{}} update={vi.fn()} onTakeover={vi.fn()} /></ConfirmProvider>,
    ));
  };

  await render("/tv");
  expect(host.textContent).toContain("just now");
  ago.mockClear();
  await render("/tv2");
  expect(ago).not.toHaveBeenCalled();
  await act(async () => { vi.advanceTimersByTime(4000); });
  expect(host.textContent).toContain("1 minute ago");

  await act(async () => [...host.querySelectorAll("button")].find((b) => b.textContent === "Unblock")!.click());
  expect(unblock).toHaveBeenCalledWith("a");
  poll.mockResolvedValue({ ...summary, fileCount: 2, blocklist: [item, { ...item, id: "b", release: "Second" }] });
  await act(async () => { vi.advanceTimersByTime(4000); });
  expect(host.textContent).toContain("Second");
  await act(async () => finish());
  expect(host.textContent).not.toContain("First");
  expect(host.textContent).toContain("Second");
  expect(host.textContent).toContain("2 files tracked");
});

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
  expect(host.querySelector('[role="combobox"]')).toBeNull();
  const agent = createAgent();
  await act(async () => {
    const result = await agent.act({ steps: [{ ref: "Advanced settings", action: "setOpen", args: [true] }] });
    expect(result.ok, JSON.stringify(result)).toBe(true);
  });
  expect(host.querySelector<HTMLButtonElement>('[role="combobox"]')?.disabled).toBe(true);
  expect(host.textContent).toContain("Check render device access");
  expect(host.textContent).toMatch(/predict at least 35%.*shrink by at least 25%/);
  expect(host.querySelector('[aria-label="CRF"]')).toBeNull();
  expect(host.querySelector('[aria-label="Concurrency"]')).toBeNull();
  await render("hevc", 48);
  expect(host.textContent).toMatch(/predict at least 48%.*shrink by at least 48%/);
  await render("software", 15);
  expect(host.textContent).toContain("Check render device access"); // The saved queue still runs on hardware until Save.
  expect(host.querySelector<HTMLInputElement>('[aria-label="CRF"]')?.value).toBe("28");
  expect(host.querySelector<HTMLInputElement>('[aria-label="Concurrency"]')?.value).toBe("3");
});

it("keeps history out of the queue and rejects a pre-pause poll that finishes late", async ({ onTestFinished }) => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const host = document.body.appendChild(document.createElement("div"));
  const root = createRoot(host);
  onTestFinished(() => {
    act(() => root.unmount());
    host.remove();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });
  const past: TranscodeStatus = {
    enabled: true, available: true, concurrency: 1, paused: true, held: true,
    counts: { running: 0, queued: 0, done: 1, failed: 1, skipped: 1 }, bytesSaved: 4e9,
    jobs: (["failed", "skipped", "done"] as const).map((state) => ({
      id: state, path: state + ".mkv", state, percent: 0, queuedAt: "", message: "Past " + state,
    })),
  };
  const before: TranscodeStatus = {
    ...past, paused: false, held: false, counts: { ...past.counts, queued: 1 },
    jobs: [{ id: "1", state: "queued", path: "waiting.mkv", percent: 0, queuedAt: "" }, ...past.jobs],
  };
  const paused = { ...past, jobs: [] };
  let late!: (st: TranscodeStatus) => void;
  const get = vi.spyOn(api, "transcodeSummary").mockResolvedValueOnce(before)
    .mockReturnValueOnce(new Promise((resolve) => { late = resolve; })).mockResolvedValue(paused);
  const pause = vi.spyOn(api, "transcodePause").mockResolvedValue(paused);
  const full = vi.spyOn(api, "transcode").mockResolvedValue(past);
  vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
  const s = { jellyfin: {}, transcode: { enabled: true } } as Settings;
  await act(async () => root.render(<TranscodeTab s={s} locked={{}} update={vi.fn()} />));
  expect(host.textContent).toContain("waiting.mkv");
  expect(host.textContent).not.toContain("Past failed");
  await act(async () => { vi.advanceTimersByTime(6000); });
  expect(get).toHaveBeenCalledTimes(2);
  await act(async () => host.querySelector<HTMLButtonElement>('button[aria-label="Pause"]')!.click());
  expect(pause).toHaveBeenCalledWith(true, { summary: true });
  await act(async () => late(before));
  expect(host.textContent).toContain("Queue is empty");
  expect(host.textContent).not.toContain("waiting.mkv");
  expect(host.querySelector('[aria-label="Resume"]')).not.toBeNull();
  expect(full).not.toHaveBeenCalled();
  const history = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("History"))!;
  await act(async () => history.click());
  expect(full).toHaveBeenCalledOnce();
  expect(host.textContent).toContain("Past skipped");
  expect(host.textContent).toContain("Past done");
  await act(async () => [...host.querySelectorAll("button")].find((b) => b.textContent === "1 failed")!.click());
  expect(host.textContent).toContain("Past failed");
  expect(host.textContent).not.toContain("Past done");
  expect(host.textContent).toContain("4.0 GB saved");
});
