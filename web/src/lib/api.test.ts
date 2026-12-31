import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, api, setUnauthorizedHandler } from "./api";

const answer = (status: number, body?: unknown, headers?: Record<string, string>) =>
  vi.fn(async (_url: string, _init?: RequestInit) => new Response(body === undefined ? null : JSON.stringify(body), { status, headers }));
const stub = (f: ReturnType<typeof answer>) => {
  vi.stubGlobal("fetch", f);
  return f;
};

afterEach(() => {
  vi.unstubAllGlobals();
  setUnauthorizedHandler(() => {});
});

describe("api.refreshLibrary", () => {
  it("throws on a failure, so the caller can show it", async () => {
    stub(answer(502, { error: "sonarr unreachable" }));
    await expect(api.refreshLibrary()).rejects.toEqual(new ApiError(502, "sonarr unreachable"));
  });

  it("runs the shared sign-out handler on 401", async () => {
    const onUnauthorized = vi.fn();
    setUnauthorizedHandler(onUnauthorized);
    stub(answer(401, { error: "sign in" }));
    await expect(api.refreshLibrary()).rejects.toMatchObject({ status: 401 });
    expect(onUnauthorized).toHaveBeenCalledOnce();
  });
});

it("requests either a title's pending conversions or the full queue", async () => {
  const f = stub(answer(200, { jobs: [] }));
  await api.transcodeFor("tv", 7);
  await api.transcodeFor("movie", 7);
  await api.transcode();
  expect(f.mock.calls.map(([url]) => url)).toEqual(["/api/transcode?kind=tv&titleId=7", "/api/transcode?kind=movie&titleId=7", "/api/transcode"]);
});

it("polls the import summary without requesting the full library", async () => {
  const f = stub(answer(200, { fileCount: 7, jobs: [] }));
  expect((await api.imports()).fileCount).toBe(7);
  expect(f.mock.calls[0][0]).toBe("/api/imports?summary=1");
  expect(f.mock.calls[0][1]?.method).toBe("GET");
});

it("requests a verification summary only when asked", async () => {
  const f = stub(answer(200, { enabled: true, items: [], tools: { ffprobe: "ffprobe", ffmpeg: "ffmpeg" } }));
  await api.verify();
  expect((await api.verify({ summary: true })).tools?.ffprobe).toBe("ffprobe");
  expect(f.mock.calls.map(([url, init]) => [init?.method, url])).toEqual([
    ["GET", "/api/verify"],
    ["GET", "/api/verify?summary=1"],
  ]);
});

describe("api feed refreshes", () => {
  it("posts to each feed and only waits for a library reload when requested", async () => {
    const f = stub(answer(200, { ok: true }));
    await api.refreshLibrary();
    await api.refreshLibrary(true);
    await api.refreshActivity();
    await api.refreshVerify();
    expect(f.mock.calls.map(([url, init]) => `${init?.method} ${url}`)).toEqual([
      "POST /api/library/refresh",
      "POST /api/library/refresh?wait=1",
      "POST /api/activity/refresh",
      "POST /api/verify/refresh",
    ]);
  });
});

it("requests the conversion queue summary for polls and both actions without changing the default", async () => {
  const f = stub(answer(200, { jobs: [] }));
  await api.transcode();
  await api.transcodeSummary();
  await api.transcodePause(true, { summary: true });
  await api.transcodePause(false, { summary: true });
  await api.transcodePause(false);
  expect(f.mock.calls.map(([url, init]) => [init?.method, url])).toEqual([
    ["GET", "/api/transcode"],
    ["GET", "/api/transcode?summary=1"],
    ["POST", "/api/transcode/pause?summary=1"],
    ["POST", "/api/transcode/resume?summary=1"],
    ["POST", "/api/transcode/resume"],
  ]);
});

it("sends the displayed library source with management actions", async () => {
  const f = stub(answer(200, { ok: true }));
  const movie = { kind: "movie", id: 5, source: "previous" } as const;
  await api.removeTitle(movie, true, true);
  await api.deleteMovieFile(movie, { keepMonitored: true });
  await api.episodes({ kind: "tv", id: 7, source: "other" }, "delete", [19], { removeTorrent: true });
  expect(f.mock.calls.map(([url]) => url)).toEqual([
    "/api/movie/5?source=previous&deleteFiles=1&removeTorrent=1",
    "/api/movie/5/file?source=previous&keepMonitored=1",
    "/api/tv/7/episodes",
  ]);
  expect(JSON.parse(String(f.mock.calls[2][1]?.body))).toEqual({ source: "other", action: "delete", episodeIds: [19], removeTorrent: true });
  await api.patchTitle(movie, { monitored: false });
  expect(JSON.parse(String(f.mock.calls[3][1]?.body))).toEqual({ source: "previous", monitored: false });
  await api.titleCommand(movie, "search");
  expect(f.mock.calls[4][0]).toBe("/api/movie/5/command/search?source=previous");
  expect(() => api.removeTitle({ kind: "movie", id: 5 }, true)).toThrow(/refresh/);
  expect(f).toHaveBeenCalledTimes(5);
});

it.each([
  [false, false, ""],
  [true, false, "&deleteFiles=1"],
  [false, true, "&removeTorrent=1"],
  [true, true, "&deleteFiles=1&removeTorrent=1"],
] as const)("removes titles with independent files=%s and torrent=%s choices", async (files, torrent, query) => {
  const f = stub(answer(200, { ok: true }));
  await api.removeTitle({ kind: "movie", id: 42, source: "current" }, files, torrent);
  expect(f.mock.calls[0][0]).toBe(`/api/movie/42?source=current${query}`);
  expect(f.mock.calls[0][1]?.method).toBe("DELETE");
});
