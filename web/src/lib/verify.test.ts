import { describe, expect, it } from "vitest";
import type { ActivityItem, VerifyCheck, VerifyRecord } from "./api";
import { byHash, forActivity, forEpisodes, forMovie, headline, hrefOf, isBlocking, isFlagged, orphans, outcome, problems, tag } from "./verify";

const rec = (over: Partial<VerifyRecord>): VerifyRecord => ({
  hash: "aa",
  source: "sonarr",
  kind: "tv",
  title: "Show",
  release: "Show.S01E01",
  added: "2026-10-01T00:00:00Z",
  state: "done",
  ...over,
});
const verdict = (level: "pass" | "warn" | "fail" | "skip", checks: VerifyCheck[] = []) => ({
  level,
  summary: `summary ${level}`,
  checks,
  at: "2026-10-01T00:00:00Z",
  tookMs: 1,
});
const act = (downloadId?: string): ActivityItem => ({ id: "x", source: "sonarr", kind: "tv", title: "Show", subtitle: "", release: "", status: "downloading", progress: 0, size: 0, sizeLeft: 0, downloadId });

describe("outcome", () => {
  it("asks for a decision on an undismissed failure", () => {
    expect(outcome(rec({ verdict: verdict("fail") }))).toBe("fail");
    expect(isBlocking(rec({ verdict: verdict("fail") }))).toBe(true);
  });
  it("flags a warning without blocking", () => {
    const r = rec({ verdict: verdict("warn") });
    expect(outcome(r)).toBe("warn");
    expect(isFlagged(r)).toBe(true);
    expect(isBlocking(r)).toBe(false);
  });
  it("offers a recheck for a pending native probe without calling the release bad", () => {
    const r = rec({ source: "roarr", state: "pending", verdict: verdict("skip") });
    expect(isFlagged(r)).toBe(true);
    expect(tag(r)).toBe("Check pending");
    expect(isBlocking(r)).toBe(false);
    expect(isFlagged({ ...r, source: "sonarr" })).toBe(false);
    expect(isFlagged({ ...r, state: "done" })).toBe(false);
  });
  it("is settled once kept or re-grabbed", () => {
    expect(outcome(rec({ verdict: verdict("fail"), dismissed: true }))).toBe("ok");
    expect(outcome(rec({ verdict: verdict("fail"), rejected: true, regrab: { at: "", auto: false, message: "ok" } }))).toBe("ok");
  });
  it("blocks when the re-grab failed, and shows its error", () => {
    const r = rec({ verdict: verdict("fail"), rejected: true, regrab: { at: "", auto: true, message: "", error: "no release left" } });
    expect(outcome(r)).toBe("regrabFailed");
    expect(isBlocking(r)).toBe(true);
    expect(headline(r)).toBe("no release left");
  });
  it("keeps exhausted replacements visible even when the request succeeded", () => {
    const result = { missing: [22], grabs: null, waitedMs: 2, message: "No suitable release found for this selection." };
    const r = rec({ rejected: true, regrab: { at: "", auto: true, message: "", result } });
    expect(outcome(r)).toBe("regrabFailed");
    expect(orphans([r], [])).toEqual([r]);
    expect(headline(r)).toBe(result.message);
  });
  it("distinguishes an uncertain push from a successful no-op", () => {
    const result = { grabs: null, waitedMs: 0, message: "Nothing is missing." };
    const regrab = { at: "", auto: false, message: result.message, result };
    expect(outcome(rec({ rejected: true, regrab }))).toBe("ok");
    const grabs = [{ release: "Show", fills: 1, result: { ok: true, unconfirmed: true, message: "lost" } }];
    const r = rec({ rejected: true, regrab: { ...regrab, result: { ...result, grabs, message: "Grabbed 1 release" } } });
    expect(isBlocking(r)).toBe(true);
    expect(isFlagged(r)).toBe(true);
    expect(tag(r)).toBe("Replacement unconfirmed");
    expect(headline(r)).toContain("Check your download client");
    expect(outcome({ ...r, rejected: false, dismissed: true })).toBe("ok");
  });
  it("counts a confirmed retry only when it fills the last gap", () => {
    const grabs = [
      { release: "First", fills: 1, result: { ok: false, retryable: true, message: "rejected" } },
      { release: "Second", fills: 1, result: { ok: true, message: "sent" } },
    ];
    const result = { grabs, waitedMs: 1, message: "Grabbed 1 release" };
    const regrab = { at: "", auto: false, message: result.message, result };
    const r = rec({ rejected: true, regrab });
    expect(outcome(r)).toBe("regrabbed");
    expect(isFlagged(r)).toBe(false);
    expect(isBlocking({ ...r, regrab: { ...regrab, result: { ...result, missing: [2] } } })).toBe(true);
  });
  it("waits while not judged; pass and skip need nothing", () => {
    expect(outcome(rec({ rejected: true, verdict: verdict("fail") }))).toBe("checking");
    expect(outcome(rec({ state: "checking" }))).toBe("checking");
    expect(outcome(rec({ state: "done" }))).toBe("checking");
    expect(outcome(rec({ verdict: verdict("pass") }))).toBe("ok");
    expect(outcome(rec({ verdict: verdict("skip") }))).toBe("ok");
  });
});

describe("problems", () => {
  it("lists failures first, then warnings, in their own order, without passes", () => {
    const r = rec({
      verdict: verdict("fail", [
        { name: "payload", level: "pass", reason: "ok" },
        { name: "audio", level: "warn", reason: "a" },
        { name: "picture", level: "fail", reason: "b" },
        { name: "subtitles", level: "warn", reason: "c" },
        { name: "duration", level: "fail", reason: "d" },
        { name: "hdr", level: "skip", reason: "e" },
      ]),
    });
    expect(problems(r).map((c) => c.name)).toEqual(["picture", "duration", "audio", "subtitles"]);
  });
  it("copes with no checks", () => {
    expect(problems(rec({ verdict: { ...verdict("fail"), checks: null } }))).toEqual([]);
    expect(problems(rec({}))).toEqual([]);
  });
});

describe("matching", () => {
  it("finds a queue item's record by download id, case-insensitively", () => {
    const idx = byHash([rec({ hash: "abcdef" })]);
    expect(forActivity(idx, act("ABCDEF"))?.hash).toBe("abcdef");
    expect(forActivity(idx, act())).toBeUndefined();
  });
  it("follows the current files of a native pack, even on a Sonarr page", () => {
    const pack = rec({ source: "roarr", tvdbId: 7, hash: "aa12", verdict: verdict("warn") });
    const old = rec({ seriesId: 1, episodeIds: [11, 12, 13, 14], verdict: verdict("fail") });
    const file = { id: 0, path: "pack.mkv", size: 100, downloadId: "AA12" };
    const episodes = [{ id: 11, file }, { id: 12, file }, { id: 13, file: { ...file, downloadId: "new" } }, { id: 14 }];
    const show = { id: 1, tvdbId: 7, source: "roarr" };
    const checks = forEpisodes([old, pack], show, episodes);
    expect([...checks.keys()]).toEqual([11, 12]);
    expect(checks.get(11)).toBe(pack);
    expect(forEpisodes([old, pack], { ...show, source: "sonarr" }, episodes).get(13)).toBeUndefined();
    expect(forEpisodes([{ ...pack, dismissed: true }], show, episodes).size).toBe(0);
    expect(hrefOf(pack)).toBe("/tv/tvdb/7");
    expect(hrefOf({ ...pack, tvdbId: undefined, tmdbId: 8 })).toBe("/tv/tvdb/0?tmdb=8");
  });
  it("shows a native pack warning only on the file that earned it", () => {
    const warn = verdict("warn");
    const pack = rec({ source: "roarr", state: "pending", verdict: verdict("skip"), fileVerdicts: { "Show - S01E02-E03.mkv": warn } });
    const one = { id: 0, path: "/tv/Show - S01E01.mkv", size: 100, downloadId: "AA" };
    const combined = { ...one, path: "Season 01\\Show - S01E02-E03.mkv" };
    const checks = forEpisodes([pack], { id: 1 }, [{ id: 1, file: one }, { id: 2, file: combined }, { id: 3, file: combined }]);
    expect([...checks.keys()]).toEqual([2, 3]);
    expect(checks.get(2)?.verdict).toBe(warn);
    expect(checks.get(2)?.fileName).toBe("Show - S01E02-E03.mkv");
    expect(outcome(checks.get(3)!)).toBe("warn");
    const replaced = { ...pack, rejected: true, verdict: { ...verdict("fail"), file: "E01.mkv" } };
    expect(outcome(forEpisodes([replaced], { id: 1 }, [{ id: 2, file: combined }]).get(2)!)).toBe("warn");
  });
  it("keeps movie warnings separate across library and download changes", () => {
    const film = rec({ source: "roarr", kind: "movie", tmdbId: 42, hash: "ab34", verdict: verdict("warn") });
    const old = rec({ source: "radarr", kind: "movie", movieId: 42, verdict: verdict("fail") });
    const file = { id: 0, path: "film.mkv", size: 100, downloadId: "AB34" };
    const movie = { id: 42, tmdbId: 42, source: "roarr", file };
    expect(forMovie([old, film], movie)).toBe(film);
    expect(forMovie([old, film], { ...movie, file: undefined })).toBeUndefined();
    expect(forMovie([old, film], { ...movie, tmdbId: 7 })).toBeUndefined();
    expect(forMovie([old, film], { ...movie, source: "radarr", file: { ...file, downloadId: "new" } })).toBeUndefined();
    expect(hrefOf(film)).toBe("/movie/tmdb/42");
  });
  it("lets a newer Sonarr pass clear just the episode it covers", () => {
    const old = rec({ hash: "old", seriesId: 1, episodeIds: [10, 11], verdict: verdict("warn") });
    const rs = [
      old,
      rec({ hash: "new", seriesId: 1, episodeIds: [11], added: "2026-10-05T00:00:00Z", verdict: verdict("pass") }),
      rec({ hash: "other", seriesId: 2, episodeIds: [12], added: "2026-10-09T00:00:00Z", verdict: verdict("warn") }),
    ];
    const checks = forEpisodes(rs, { id: 1 }, [{ id: 10 }, { id: 11 }, { id: 12 }]);
    expect([...checks]).toEqual([[10, old]]);
  });
  it("takes the newest record of a movie", () => {
    const rs = [
      rec({ hash: "a", kind: "movie", movieId: 5, added: "2026-10-05T00:00:00Z" }),
      rec({ hash: "b", kind: "movie", movieId: 5, added: "2026-10-01T00:00:00Z" }),
      rec({ hash: "c", kind: "tv", seriesId: 5 }),
    ];
    expect(forMovie(rs, { id: 5 })?.hash).toBe("a");
  });
  it("lists blocking records that left the queue", () => {
    const rs = [
      rec({ hash: "inqueue", verdict: verdict("fail") }),
      rec({ hash: "gone", verdict: verdict("fail") }),
      rec({ hash: "warned", verdict: verdict("warn") }),
      rec({ hash: "kept", verdict: verdict("fail"), dismissed: true }),
    ];
    expect(orphans(rs, [act("INQUEUE")]).map((r) => r.hash)).toEqual(["gone"]);
  });
});
