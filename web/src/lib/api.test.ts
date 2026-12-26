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
