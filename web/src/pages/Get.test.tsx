// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { toast } from "sonner";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ConfirmProvider } from "@/components/Confirm";
import * as kit from "@/components/kit";
import { api, type AutoResult, type MovieDetail, type Release, type SeriesDetail } from "@/lib/api";
import { forget, forgetTitles, peek, put } from "@/lib/cache";
import { Router } from "@/lib/router";
import * as search from "@/lib/useSearch";
import { MoviePage } from "./Movie";
import { SeriesPage } from "./Series";

const reloadActivity = vi.fn(forgetTitles);
vi.mock("@/lib/store", () => ({
  useKeeper: () => ({ app: "Sonarr", roarr: false }),
  useStore: () => ({
    library: [], verify: [], reloadLibrary: vi.fn(), reloadActivity,
  }),
  useActivity: () => ({
    activity: [
      { href: "/movie/3", source: "roarr", status: "downloading" },
      { href: "/movie/4", source: "radarr", status: "warning" },
    ],
  }),
}));

const show = {
  id: 1, kind: "tv", key: "tv:1", title: "Show", inLibrary: true,
  seasons: [{ number: 1, episodes: [1, 2, 3, 4].map((id) => ({
    id, season: 1, number: id, title: String(id), aired: true, queued: id === 2, hasFile: id === 1,
  })) }],
} as SeriesDetail;
const movie = { id: 2, kind: "movie", tmdbId: 22, title: "Film", inLibrary: true } as MovieDetail;
const single = { key: "single", title: "Single", covers: [3], indexers: ["indexer"], info: { title: "Show" }, score: 99, size: 800e6 } as Release;
const fourth = { ...single, key: "fourth", title: "Fourth", covers: [4], score: 90 };
const success = { ok: true, message: "sent" };
const button = (selector: string) => document.querySelector<HTMLButtonElement>(selector)!;
const get = () => button("aside button[data-size=lg]");
const click = (b: HTMLButtonElement) => act(async () => b.click());

let root: ReturnType<typeof createRoot>;
beforeEach(() => {
  vi.useFakeTimers();
  reloadActivity.mockClear();
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  root = createRoot(document.body.appendChild(document.createElement("div")));
  vi.spyOn(api, "series").mockResolvedValue(show);
  vi.spyOn(api, "movie").mockResolvedValue(movie);
  vi.spyOn(api, "settings").mockRejectedValue(new Error("offline"));
  vi.spyOn(api, "transcodeFor").mockRejectedValue(new Error("offline"));
  vi.spyOn(api, "grab").mockResolvedValue(success);
  vi.spyOn(api, "refreshActivity").mockResolvedValue({ ok: true });
  vi.spyOn(api, "episodes").mockResolvedValue(success);
  vi.spyOn(api, "auto").mockResolvedValue({ grabs: [{ release: "pack", fills: 2, result: success }], message: "sent", waitedMs: 0 });
});
afterEach(() => {
  act(() => root.unmount());
  document.body.replaceChildren();
  forget("");
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

async function render(done: boolean, releases = [single], film = false) {
  vi.spyOn(search, "useSearch").mockReturnValue({
    done, errored: false, retry: vi.fn(), version: releases.length, releases: new Map(releases.map((r) => [r.key, r])), indexers: new Map(),
  });
  await act(async () => root.render(
    <Router><ConfirmProvider>{film ? <MoviePage id={2} /> : <SeriesPage id={1} />}</ConfirmProvider></Router>,
  ));
}

it("keeps the full Auto request across a press while the final result is published", async () => {
  await render(false);
  const b = get();
  expect(b.disabled).toBe(false);
  expect(b.textContent).toBe("Get S01E03–E04");
  act(() => { b.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, button: 0 })); });
  act(() => { b.dispatchEvent(new PointerEvent("pointerout", { bubbles: true, pointerType: "mouse", buttons: 1 })); });
  await render(true);
  expect(get()).toBe(b);
  expect(b.textContent).toBe("Get S01E03–E04");
  await click(b);
  expect(api.auto).toHaveBeenCalledWith(expect.objectContaining({ episodeIds: [3, 4] }));
  expect(api.grab).not.toHaveBeenCalled();
  expect(b.textContent).toBe("Got S01E03–E04");
  expect(b.disabled).toBe(true);
  expect(document.querySelector("aside [role=status]")).toBeNull();
});

it("offers and confirms only the settled subset and excludes queued episodes", async () => {
  await render(true, [single, { ...single, key: "queued", covers: [2] }]);
  await click(button("button[data-sel='2']"));
  expect(get().firstElementChild?.textContent).toBe("Get 1 of 2 episodes");
  expect(get().lastElementChild?.textContent).toBe("800 MB");
  await click(get());
  expect(api.grab).toHaveBeenCalledTimes(1);
  expect(api.grab).toHaveBeenCalledWith(expect.objectContaining({ episodeIds: [3], release: single }));
  expect(get().textContent).toBe("Got 1 of 2 episodes");
  await click(get());
  expect(api.grab).toHaveBeenCalledTimes(1);
  expect(reloadActivity).toHaveBeenCalledTimes(1);
  act(() => { vi.advanceTimersByTime(500); });
  expect(api.refreshActivity).not.toHaveBeenCalled();
});

it("refreshes immediately for two independent Get presses on the same title", async () => {
  await render(true, [single, fourth]);
  await click(button("button[data-sel='4']"));
  await click(get());
  expect(reloadActivity).toHaveBeenCalledTimes(1);
  act(() => { vi.advanceTimersByTime(150); });
  await click(button("button[data-sel='4']"));
  await click(get());
  expect(api.grab).toHaveBeenCalledTimes(2);
  expect(reloadActivity).toHaveBeenCalledTimes(2);
});

it("refreshes activity on the first and last successes of a run of single episodes", async () => {
  const episodes = Array.from({ length: 24 }, (_, i) => ({ ...show.seasons[0].episodes[2], id: i + 1, number: i + 1 }));
  vi.mocked(api.series).mockResolvedValue({ ...show, seasons: [{ ...show.seasons[0], episodes }] });
  await render(true, episodes.map(({ id }) => ({ ...single, key: String(id), covers: [id] })));
  await click(get());
  expect(api.grab).toHaveBeenCalledTimes(24);
  expect(reloadActivity).toHaveBeenCalledTimes(1);
  expect(api.refreshActivity).not.toHaveBeenCalled();
  put("movie:2", movie);
  act(() => { vi.advanceTimersByTime(300); });
  expect(peek("movie:2")).toBe(movie);
  expect(api.refreshActivity).toHaveBeenCalledTimes(1);
  expect(api.series).toHaveBeenCalledTimes(1);
  await act(async () => { vi.advanceTimersByTime(1000); });
  expect(api.series).toHaveBeenCalledTimes(2);
  expect(api.refreshActivity).toHaveBeenCalledTimes(1);
});

it("invalidates cached titles on a successful retry and refreshes activity even after leaving", async () => {
  await render(true, [single, fourth, { ...fourth, key: "fallback", score: 80 }]);
  let finish!: (result: typeof success) => void;
  vi.mocked(api.grab).mockResolvedValueOnce(success)
    .mockResolvedValueOnce({ ok: false, retryable: true, message: "expired" })
    .mockReturnValueOnce(new Promise((resolve) => { finish = resolve; }));
  await click(get());
  expect(reloadActivity).toHaveBeenCalledTimes(1);
  act(() => { vi.advanceTimersByTime(150); });
  put("tv:1", show);
  await act(async () => finish(success));
  expect(peek("tv:1")).toBeUndefined();
  act(() => root.render(null));
  act(() => { vi.advanceTimersByTime(150); });
  expect(api.refreshActivity).not.toHaveBeenCalled();
  act(() => { vi.advanceTimersByTime(1500); });
  expect(api.refreshActivity).toHaveBeenCalledTimes(1);
  expect(api.series).toHaveBeenCalledTimes(1);
});

it("does not guess which episode Auto filled from a partial count", async () => {
  vi.mocked(api.auto).mockResolvedValue({ grabs: [{ release: "one", fills: 1, result: success }], message: "sent", waitedMs: 0 });
  await render(false);
  await click(get());
  expect(get().textContent).toBe("Got 1 of 2 episodes");
  expect(button("button[data-sel='3']").getAttribute("aria-label")).toContain("missing");
  expect(button("button[data-sel='4']").getAttribute("aria-label")).toContain("missing");
});

it("drops a canceled press and submits the next settled movie pick", async () => {
  const releases = [{ ...single, movieTmdb: 22, size: 6.2e9 }];
  await render(false, releases, true);
  act(() => { get().dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, button: 0 })); });
  await render(true, releases, true);
  act(() => { get().dispatchEvent(new PointerEvent("pointercancel", { bubbles: true })); });
  expect(get().lastElementChild?.textContent).toBe("6.2 GB");
  await click(get());
  expect(api.auto).not.toHaveBeenCalled();
  expect(api.grab).toHaveBeenCalledWith(expect.objectContaining({ tmdbId: 22, release: releases[0] }));
  expect(get().textContent).toBe("Got Film");
});

it("does not show a late movie pick while Auto is pending or confirmed", async () => {
  const releases = [{ ...single, movieTmdb: 22, size: 6.2e9 }];
  let finish!: (res: AutoResult) => void;
  vi.mocked(api.auto).mockReturnValue(new Promise((resolve) => { finish = resolve; }));
  await render(false, releases, true);
  await click(get());
  await render(true, releases, true);
  expect(api.auto).toHaveBeenCalledWith({ kind: "movie", movies: [22] });
  expect(get().textContent).toBe("Get Film");
  await act(async () => finish({ grabs: [{ release: "movie", fills: 1, result: success }], message: "sent", waitedMs: 0 }));
  expect(get().textContent).toBe("Got Film");
  expect(get().disabled).toBe(true);
});

it("redraws only changed coverage when a later batch replaces a pick", async () => {
  const strips = vi.spyOn(kit, "CellStrip");
  await render(false, [single, fourth]);
  await click(button("aside button[data-variant=outline][data-size=default]"));
  expect(button('[aria-label="Select Fourth"]').getAttribute("aria-checked")).toBe("true");
  strips.mockClear();

  const pack = { ...single, covers: [3, 4], score: 110 };
  const other = { ...single, key: "other", title: "Other", score: 70 };
  await render(true, [pack, fourth, other]);
  const rendered = strips.mock.calls.map(([{ cells }]) => cells);
  expect(rendered).toContainEqual(["none", "none", "miss", "miss"]);
  expect(rendered).not.toContainEqual(["none", "none", "none", "miss"]);
  expect(button('[aria-label="Select Fourth"]').getAttribute("aria-checked")).toBe("false");
  await click(button('[aria-label="Select Other"]'));
  await click(button("[role=dialog] button[data-size=lg]"));
  expect(vi.mocked(api.grab).mock.calls.map(([body]) => body.release)).toEqual([pack, other]);
});

it("skips rendering unchanged release coverage when changing a manual pick", async () => {
  const strips = vi.spyOn(kit, "CellStrip");
  await render(true, [single, fourth]);
  await click(button("aside button[data-variant=outline][data-size=default]"));
  const renderedFourthEpisode = () => strips.mock.calls.some(([{ cells }]) => cells[3] === "miss");
  expect(renderedFourthEpisode()).toBe(true);
  strips.mockClear();

  await click(button('[aria-label="Select Single"]'));
  expect(renderedFourthEpisode()).toBe(false);
  const footer = button("[role=dialog] button[data-size=lg]");
  expect(footer.textContent).toContain("Get 1 release");
  await click(footer);
  expect(api.grab).toHaveBeenCalledTimes(1);
  expect(api.grab).toHaveBeenCalledWith(expect.objectContaining({ release: fourth, episodeIds: [4], force: false }));
});

it("forces only the declined release whose Download anyway button was pressed", async () => {
  await render(true, [single, fourth]);
  await click(button("aside button[data-variant=outline][data-size=default]"));
  vi.mocked(api.grab).mockResolvedValue({ ok: false, message: "Declined", rejections: ["quality"], canForce: true });
  await click(button("[role=dialog] button[data-size=lg]"));
  const retries = [...document.querySelectorAll<HTMLButtonElement>("[role=dialog] button")].filter((b) => b.textContent === "Download anyway");
  expect(retries).toHaveLength(2);
  await click(retries[1]);
  expect(api.grab).toHaveBeenCalledTimes(3);
  expect(api.grab).toHaveBeenLastCalledWith(expect.objectContaining({ release: fourth, episodeIds: [4], force: true, watchFirst: true }));
});

it("checks the TV sheet's actual fills before deleting and grabbing", async () => {
  await render(true, [{ ...single, covers: [1] }]);
  await click(button("button[data-sel='1']"));
  await click(button("aside button[data-variant=outline][data-size=default]"));
  const footer = () => button("[role=dialog] button[data-size=lg]");
  await click(footer());
  expect(document.querySelector("[role=alertdialog]")?.textContent).toContain("S01E01 is already on disk");
  await click(button("[data-slot=alert-dialog-cancel]"));
  expect(api.episodes).not.toHaveBeenCalled();
  expect(api.grab).not.toHaveBeenCalled();
  await click(footer());
  await click(button("[role=alertdialog] button[data-variant=destructive]"));
  expect(api.episodes).toHaveBeenCalledWith(expect.anything(), "delete", [1], { keepMonitored: true });
  expect(api.grab).toHaveBeenCalledWith(expect.objectContaining({ episodeIds: [1] }));
});

it("keeps prior fills out of a retry while pricing only unsent releases", async () => {
  const other = { ...single, key: "other", covers: [4] };
  const pack = { ...single, key: "pack", covers: [3, 4], score: 70 };
  await render(true, [single, other, pack]);
  await click(button("button[data-sel='4']"));
  await click(get());
  await click(button("button[data-sel='4']"));
  expect(get().lastElementChild?.textContent).toBe("800 MB");
  vi.mocked(api.grab).mockResolvedValueOnce({ ok: false, message: "expired", retryable: true });
  await click(get());
  expect(vi.mocked(api.grab).mock.calls.map(([body]) => body.release.key)).toEqual(["single", "other"]);
});

it.each([1, 2])("does not price or confirm an uncertain submission with %i pick(s)", async (count) => {
  const other = { ...single, key: "other", covers: [4] };
  await render(true, [single, other].slice(0, count));
  vi.mocked(api.grab).mockResolvedValueOnce({ ...success, unconfirmed: true });
  await click(get());
  expect(get().textContent).toBe("Check Downloads to confirm");
  expect(get().disabled).toBe(true);
  await click(get());
  expect(api.grab).toHaveBeenCalledTimes(count);
});

it("retains the restart warning when both jobs in the release sheet could not be saved", async () => {
  const warning = "Restarting now could lose this job.";
  const warn = vi.spyOn(toast, "warning");
  const sent = vi.spyOn(toast, "success");
  vi.mocked(api.grab).mockResolvedValue({ ok: true, unconfirmed: true, message: warning, warning });
  await render(true, [single, { ...single, key: "other", covers: [4] }]);
  await click(button("aside button[data-variant=outline][data-size=default]"));
  await click(button("[role=dialog] button[data-size=lg]"));
  expect(api.grab).toHaveBeenCalledTimes(2);
  expect(sent).not.toHaveBeenCalled();
  expect(warn).toHaveBeenCalledWith(expect.stringMatching(/^Check the download queue/), expect.objectContaining({
    action: expect.objectContaining({ label: "Downloads" }), description: warning,
  }));
  expect(get().textContent).toBe("Check Downloads to confirm");
});

it("excludes collection members downloading or still in Radarr's queue with a warning", async () => {
  const part = { title: "Sequel", tmdbId: 33, libraryId: 3, inLibrary: true, hasFile: false };
  vi.mocked(api.movie).mockResolvedValue({ ...movie, collection: {
    title: "Films", tmdbId: 55, movies: [
      { ...part, title: "Film", tmdbId: 22, libraryId: 2 }, part, { ...part, title: "Prequel", tmdbId: 44, libraryId: 4 },
    ],
  } });
  await render(true, [22, 33, 44].map((movieTmdb) => ({ ...single, key: String(movieTmdb), movieTmdb })), true);
  await click(button("[aria-label=Sequel]"));
  await click(button("[aria-label=Prequel]"));
  await click(get());
  expect(vi.mocked(api.grab).mock.calls.map(([body]) => body.tmdbId)).toEqual([22]);
});

it("keeps a review press on the visible release when a filtered pick arrives", async () => {
  const hd = { ...single, movieTmdb: 22, info: { ...single.info, resolution: 1080 } };
  const uhd = { ...hd, key: "uhd", score: 70, info: { ...single.info, resolution: 2160 } };
  await render(false, [hd, uhd], true);
  await click(button("aside button[data-variant=outline][data-size=default]"));
  const filter = Array.from(document.querySelectorAll<HTMLButtonElement>("[role=dialog] button")).find((b) => b.textContent === "1080p")!;
  await click(filter);
  const footer = button("[role=dialog] button[data-size=lg]");
  act(() => { footer.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, button: 0 })); });
  await render(true, [hd, uhd, { ...uhd, key: "new", score: 110 }], true);
  await click(footer);
  expect(api.grab).toHaveBeenCalledWith(expect.objectContaining({ release: hd }));
});

it("keeps an accepted substitute when a new release leads the next selection", async () => {
  const first = { ...single, key: "first", covers: [4], score: 93 };
  const fallback = { ...first, key: "fallback", score: 72 };
  await render(true, [single, first, fallback]);
  vi.mocked(api.grab).mockResolvedValueOnce(success).mockResolvedValueOnce({ ok: false, message: "expired", retryable: true });
  await click(get());
  await click(button("button[data-sel='3']"));
  await render(true, [single, first, fallback, { ...first, key: "new", score: 110 }]);
  expect(get().disabled).toBe(true);
  await click(get());
  expect(vi.mocked(api.grab).mock.calls.map(([body]) => [body.release.key, body.episodeIds])).toEqual([
    ["single", [3]], ["first", [4]], ["fallback", [4]],
  ]);
});

it("keeps the first assignment out of the last row's sheet retry", async () => {
  const refused = { ...single, key: "refused", covers: [4], score: 93 };
  const pack = { ...single, key: "pack", covers: [3, 4], score: 70 };
  await render(true, [single, refused, pack]);
  vi.mocked(api.grab).mockResolvedValueOnce(success).mockResolvedValue({ ok: false, message: "expired", retryable: true });
  await click(get());
  await click(button("aside button[data-variant=outline][data-size=default]"));
  const footer = button("[role=dialog] button[data-size=lg]");
  expect(footer.textContent).toContain("Get 1 release");
  await click(footer);
  expect(vi.mocked(api.grab).mock.calls.map(([body]) => [body.release.key, body.episodeIds])).toEqual([
    ["single", [3]], ["refused", [4]], ["refused", [4]],
  ]);
});
