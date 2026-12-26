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
  it("asks for a reload and does not wait", async () => {
    const f = stub(answer(200, { ok: true }));
    expect(await api.refreshLibrary()).toEqual({ ok: true });
    expect(f.mock.calls[0][0]).toBe("/api/library/refresh");
    expect(f.mock.calls[0][1]?.method).toBe("POST");
  });

  it("waits for the reload when asked", async () => {
    const f = stub(answer(200, { ok: true }));
    await api.refreshLibrary(true);
    expect(f.mock.calls[0][0]).toBe("/api/library/refresh?wait=1");
  });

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
  it("nudges activity and verify over POST", async () => {
    const f = stub(answer(200, { ok: true }));
    expect(await api.refreshActivity()).toEqual({ ok: true });
    expect(await api.refreshVerify()).toEqual({ ok: true });
    expect(f.mock.calls.map((c) => `${c[1]?.method} ${c[0]}`)).toEqual(["POST /api/activity/refresh", "POST /api/verify/refresh"]);
  });
});

it("requests the AV1 queue summary for polls and both actions without changing the default", async () => {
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
