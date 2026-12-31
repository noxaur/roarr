import { expect, it, vi } from "vitest";
import { cached, peek, put } from "./cache";
import { keys, updateTitleLanguages } from "./prefetch";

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
