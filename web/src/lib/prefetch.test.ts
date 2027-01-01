import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cached, forget, peek, put } from "./cache";
import { keys, loadMovie, loadMovieByTmdb, loadSeries, loadSeriesByTvdb, pages, prefetch, updateTitleLanguages } from "./prefetch";

describe("title prefetch", () => {
  const request = vi.fn(async (path: string) => Response.json({ path }));
  const paths = () => request.mock.calls.map(([path]) => path);

  beforeEach(() => {
    vi.stubGlobal("location", new URL("http://localhost"));
    vi.stubGlobal("fetch", request);
    vi.spyOn(pages, "movie").mockRejectedValue(new Error("offline"));
    vi.spyOn(pages, "series").mockRejectedValue(new Error("offline"));
  });

  afterEach(() => {
    forget("");
    request.mockReset();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("drops excess hints but still warms code and settings and starts a pressed title immediately", async () => {
    for (const to of ["/movie/1", "/movie/1", "/movie/2", "/movie/3", "/movie/tmdb/4"]) prefetch(to);
    prefetch("/tv/5");
    prefetch("/tv/tvdb/6?tmdb=7");
    expect(pages.series).toHaveBeenCalled();
    expect(paths()).toEqual(["/api/movie/1", "/api/movie/2", "/api/movie/3", "/api/movie/tmdb/4", "/api/settings"]);

    prefetch("/tv/5", "press");
    expect(paths().at(-1)).toBe("/api/tv/5");
    const direct = loadMovie(8);
    expect(paths().at(-1)).toBe("/api/movie/8");
    await Promise.all([loadMovie(1), loadMovie(2), loadMovie(3), loadMovieByTmdb(4), loadSeries(5), direct]);
    await loadSeries(5);
    expect(paths()).toHaveLength(7);

    prefetch("/tv/tvdb/6?tmdb=7");
    expect(paths().at(-1)).toBe("/api/tv/tvdb/6?tmdb=7");
    await loadSeriesByTvdb(6, 7);
  });

  it("releases failed reads for retry and lets a fresh read supersede a hint", async () => {
    request.mockRejectedValueOnce(new Error("offline"));
    for (const id of [1, 2, 3, 4, 5]) prefetch(`/movie/${id}`);
    expect(paths()).toHaveLength(4);
    await expect(loadMovie(1)).rejects.toThrow("offline");
    await Promise.all([loadMovie(2), loadMovie(3), loadMovie(4)]);
    for (const id of [1, 5, 6, 7]) prefetch(`/movie/${id}`);
    expect(paths().slice(4)).toEqual(["/api/movie/1", "/api/movie/5", "/api/movie/6", "/api/movie/7"]);
    await Promise.all([loadMovie(1), loadMovie(5), loadMovie(6), loadMovie(7)]);

    prefetch("/tv/8");
    await loadSeries(8, true);
    expect(paths().slice(-2)).toEqual(["/api/tv/8", "/api/tv/8?fresh=1"]);
    expect(peek(keys.series(8))).toMatchObject({ path: "/api/tv/8?fresh=1" });
  });
});

it("updates language picks across library and discovery links without refreshing the title's age", () => {
  const show = { tvdbId: 23, tmdbId: 7, customAudio: true, audioLanguages: ["French"] };
  const movie = { tmdbId: 23, customSubtitles: true, subtitleLanguages: ["Italian"] };
  const links = [keys.series(1), keys.seriesTvdb(23), keys.seriesTvdb(23, 7), keys.seriesTvdb(0, 7)];
  const saved = { audioLanguages: ["English"], subtitleLanguages: [], customSubtitles: true };
  const now = vi.spyOn(Date, "now").mockReturnValue(100);
  try {
    for (const key of links) put(key, show);
    put(keys.series(10), { tvdbId: 230 });
    put(keys.movie(1), movie);
    put(keys.movieTmdb(23), movie);

    now.mockReturnValue(110);
    updateTitleLanguages("tv", 23, saved);
    for (const key of links) {
      expect(peek(key)).toEqual({ ...show, ...saved, customAudio: false });
      expect(peek(key, 10)).toBeUndefined();
    }
    expect(peek(keys.series(10))).toEqual({ tvdbId: 230 });
    expect(peek(keys.movie(1))).toEqual(movie);
    expect(peek(keys.movieTmdb(23))).toEqual(movie);

    updateTitleLanguages("movie", 23, { audioLanguages: [], customAudio: true, subtitleLanguages: null });
    for (const key of [keys.movie(1), keys.movieTmdb(23)]) {
      expect(peek(key)).toMatchObject({ audioLanguages: [], customAudio: true, subtitleLanguages: null, customSubtitles: false });
    }
  } finally {
    now.mockRestore();
  }
});

it("applies a save to an earlier discovery read even when its TVDB id arrives later", async () => {
  const key = keys.seriesTvdb(0, 91);
  const lookup = cached(key, async () => ({ tvdbId: 31, title: "North", audioLanguages: ["English"] }));
  updateTitleLanguages("tv", 31, { audioLanguages: ["French"], customAudio: true, subtitleLanguages: [] });
  updateTitleLanguages("tv", 32, { audioLanguages: ["Spanish"], customAudio: true, subtitleLanguages: [] });
  const detail = await lookup;
  expect(detail).toMatchObject({ title: "North", audioLanguages: ["French"], customAudio: true });
  expect(peek(key)).toEqual(detail);
});
