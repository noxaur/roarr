// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ConfirmProvider } from "@/components/Confirm";
import * as checkbox from "@/components/ui/checkbox";
import { api, type SeriesDetail, type TranscodeStatus } from "@/lib/api";
import { forget } from "@/lib/cache";
import { Router } from "@/lib/router";
import { StoreProvider } from "@/lib/store";
import { SeriesPage } from "./Series";

const show: SeriesDetail = {
  key: "tv:1", id: 1, kind: "tv", title: "Show", inLibrary: true, monitored: true, have: 1, total: 5,
  audioLanguages: null, subtitleLanguages: null,
  seasons: [{ number: 1, monitored: true, episodes: [1, 2, 3, 4, 5].map((id) => ({
    id, number: id, season: 1, title: "Episode " + id, aired: true, monitored: true, queued: id === 2,
    hasFile: id === 1, file: id === 1 ? { id, path: "/shows/one.mkv", size: 42 } : undefined,
  })) }],
};
const socket = { onmessage: vi.fn(), close: vi.fn() };
const row = (id: number) => document.querySelector<HTMLElement>(`div[data-sel="${id}"]`)!;
const cell = (id: number) => document.querySelector<HTMLButtonElement>(`button[data-sel="${id}"]`)!;
const item = (text: string) => [...document.querySelectorAll<HTMLElement>("[role=menuitem]")].find((el) => el.textContent?.trim() === text)!;
let root: ReturnType<typeof createRoot>;
let conversions: (status: TranscodeStatus) => void;

beforeEach(async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("WebSocket", vi.fn(() => socket));
  vi.spyOn(api, "series").mockResolvedValue(show);
  vi.spyOn(api, "settings").mockRejectedValue(new Error("offline"));
  vi.spyOn(api, "transcodeFor").mockReturnValue(new Promise((resolve) => { conversions = resolve; }));
  vi.spyOn(api, "auto").mockResolvedValue({ grabs: [], message: "No releases", waitedMs: 0 });
  root = createRoot(document.body.appendChild(document.createElement("div")));
  await act(async () => root.render(
    <Router><StoreProvider><ConfirmProvider><SeriesPage id={1} /></ConfirmProvider></StoreProvider></Router>,
  ));
});

afterEach(() => {
  act(() => root.unmount());
  document.body.replaceChildren();
  forget("");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it("renders only the changed detail row and extends the latest selection from an unchanged row", async () => {
  const check = vi.spyOn(checkbox, "Checkbox");
  await act(async () => cell(3).click());
  expect(check.mock.calls.map(([props]) => props["aria-label"])).toEqual(["Select S01E03"]);
  expect(row(3).querySelector("[role=checkbox]")?.getAttribute("aria-checked")).toBe("false");
  await act(async () => row(4).click());
  expect(cell(3).getAttribute("aria-pressed")).toBe("false");
  expect(cell(4).getAttribute("aria-pressed")).toBe("false");
  await act(async () => { row(2).dispatchEvent(new MouseEvent("click", { bubbles: true, shiftKey: true })); });
  expect(document.querySelectorAll('div[data-sel] [aria-checked=true]')).toHaveLength(4);
  await act(async () => document.querySelector<HTMLButtonElement>("aside button[data-size=lg]")!.click());
  expect(api.auto).toHaveBeenCalledWith(expect.objectContaining({ episodeIds: [3, 4, 5] }));
});

it("uses the current selection for right-click and just the episode for its actions button", async () => {
  await act(async () => cell(3).click());
  await act(async () => { row(5).dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, button: 2 })); });
  await act(async () => item("Get 2 missing episodes").click());
  expect(api.auto).toHaveBeenCalledWith(expect.objectContaining({ episodeIds: [4, 5] }));
  await act(async () => {
    row(5).querySelector('[aria-label="S01E05 actions"]')!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
  });
  await act(async () => item("Deselect").click());
  expect(cell(4).getAttribute("aria-pressed")).toBe("true");
  expect(cell(5).getAttribute("aria-pressed")).toBe("false");
});

it("keeps the new bulk menu when the previous one finishes closing", async () => {
  await act(async () => cell(3).click());
  const open = (id: number) => act(() => {
    row(id).dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, button: 2 }));
  });
  await open(4);
  await act(() => { document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
  await open(5);
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
  expect(document.querySelectorAll("[role=menu]")).toHaveLength(1);
  expect(item("Get 2 missing episodes")).toBeDefined();
});

it("rolls back a failed monitoring change without toggling the episode", async () => {
  let reject!: () => void;
  vi.spyOn(api, "episodes").mockReturnValue(new Promise((_, fail) => { reject = fail; }));
  const monitor = row(4).querySelector<HTMLButtonElement>('[aria-label="Stop monitoring S01E04"]')!;
  await act(async () => monitor.click());
  expect(api.episodes).toHaveBeenCalledWith(show, "unmonitor", [4]);
  expect(monitor.getAttribute("aria-pressed")).toBe("false");
  await act(async () => reject());
  expect(monitor.getAttribute("aria-pressed")).toBe("true");
  expect(cell(4).getAttribute("aria-pressed")).toBe("true");
});

it("updates conversion, verification and download progress without a selection change", async () => {
  await act(async () => conversions({
    enabled: true, jobs: [{ kind: "tv", titleId: 1, path: "/encode/one.mkv", state: "running", encoder: "av1", percent: 36 }],
  } as TranscodeStatus));
  expect(row(1).textContent).toContain("AV1 36%");
  const send = (type: string, items: object[]) => act(() => {
    socket.onmessage({ data: JSON.stringify({ type, items, enabled: true }) });
  });
  await send("verify", [{ kind: "tv", seriesId: 1, episodeIds: [1], state: "done", verdict: { level: "fail" } }]);
  expect(row(1).textContent).toContain("Failed check");
  await send("activity", [{ id: "a", href: "/tv/1", subtitle: "S01E02", progress: 0.25, eta: "3 min" }]);
  expect(row(2).textContent).toContain("25%·3 min");
  await send("activity", []);
  await send("verify", []);
  expect(row(2).textContent).toContain("downloading");
  expect(row(1).textContent).not.toContain("Failed check");
});
