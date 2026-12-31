import { afterEach, expect, it, vi } from "vitest";
import { toast } from "sonner";
import { api } from "./api";
import { autoGet } from "./actions";

afterEach(() => vi.restoreAllMocks());

const pending = { release: "pack", fills: 2, result: { ok: true, unconfirmed: true, message: "history unavailable" } };
const confirmed = { release: "single", fills: 1, result: { ok: true, message: "sent", seriesId: 42 } };
const body = { kind: "tv" as const, episodeIds: [1, 2, 3] };

it("reports confirmed progress without completing an uncertain selection", async () => {
  vi.spyOn(api, "auto").mockResolvedValue({ grabs: [pending, confirmed], message: "Grabbed 2 releases", waitedMs: 1 });
  const warning = vi.spyOn(toast, "warning");
  const result = await autoGet(body, "3 episodes");
  expect(result?.confirmed.seriesId).toBe(42);
  expect(result?.complete).toBe(false);
  expect(warning).toHaveBeenCalledWith(expect.stringMatching(/^Sent 1 of 3 .*Check the download queue/), expect.objectContaining({
    action: expect.objectContaining({ label: "Downloads" }), description: "history unavailable",
  }));
});

it("returns no progress for a wholly unconfirmed submission", async () => {
  vi.spyOn(api, "auto").mockResolvedValue({ grabs: [pending], message: "Grabbed 1 release", waitedMs: 1 });
  const warning = vi.spyOn(toast, "warning");
  expect(await autoGet(body, "3 episodes")).toBeNull();
  expect(warning).toHaveBeenCalledWith(expect.stringMatching(/^Check the download queue/), expect.anything());
});

it("retains save warnings alongside unavailable history without completing the selection", async () => {
  const message = "Restarting now could lose this job.";
  const unsaved = { ...confirmed, result: { ok: true, unconfirmed: true, warning: message, message } };
  vi.spyOn(api, "auto").mockResolvedValue({ grabs: [pending, unsaved, unsaved], message: "3 unconfirmed.", waitedMs: 1 });
  const warning = vi.spyOn(toast, "warning");
  const success = vi.spyOn(toast, "success");
  expect(await autoGet(body, "4 episodes")).toBeNull();
  expect(success).not.toHaveBeenCalled();
  expect(warning).toHaveBeenCalledWith(expect.stringMatching(/^Check the download queue/), expect.objectContaining({
    action: expect.objectContaining({ label: "Downloads" }), description: "history unavailable " + message,
  }));
});

it("counts missing items but skips failed attempts when reporting progress", async () => {
  const retry = { release: "first", fills: 1, result: { ok: false, retryable: true, message: "rejected" } };
  vi.spyOn(api, "auto").mockResolvedValue({ grabs: [retry, confirmed, pending], missing: [4], message: "Grabbed 2 releases", waitedMs: 1 });
  const warning = vi.spyOn(toast, "warning");
  const progress = await autoGet({ ...body, episodeIds: [1, 2, 3, 4] }, "4 episodes");
  expect(progress?.complete).toBe(false);
  expect(warning).toHaveBeenCalledWith(expect.stringMatching(/^Sent 1 of 4 /), expect.anything());
});

it("completes only confirmed grabs with no outstanding gaps", async () => {
  const result = { grabs: [confirmed], message: "Grabbed 1 release", waitedMs: 1 };
  vi.spyOn(api, "auto").mockResolvedValueOnce({ ...result, missing: [2, 3] }).mockResolvedValueOnce(result);
  expect((await autoGet(body, "3 episodes"))?.complete).toBe(false);
  expect((await autoGet({ ...body, episodeIds: [1] }, "episode 1"))?.complete).toBe(true);
});

it.each([{ kind: "tv" as const, episodeIds: [1, 2] }, { kind: "movie" as const, movies: [1, 2] }])("checks explicit $kind targets when Auto omits queued items", async (request) => {
  vi.spyOn(api, "auto").mockResolvedValue({ grabs: [confirmed], message: "Grabbed 1 release", waitedMs: 1 });
  const warning = vi.spyOn(toast, "warning");
  const result = await autoGet(request, "a pair");
  expect(result).toMatchObject({ sent: 1, complete: false });
  expect(warning).toHaveBeenCalledWith("Sent 1 of 2 for a pair", expect.anything());
});
