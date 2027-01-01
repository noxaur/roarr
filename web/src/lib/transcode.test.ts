import { describe, expect, it, vi } from "vitest";
import { api, type TranscodeJob, type TranscodeStatus } from "./api";
import { baseName, holdText, jobTag, pendingFor, savedShare, serverClock, watchConversions } from "./transcode";

const job = (over: Partial<TranscodeJob>): TranscodeJob => ({ id: "j", path: "/media/tv/Show/Season 01/Show - S01E01.mkv", state: "queued", percent: 0, queuedAt: "", kind: "tv", titleId: 1, ...over });
const status = (jobs: TranscodeJob[], enabled = true): TranscodeStatus => ({
  enabled,
  available: true,
  concurrency: 1,
  counts: { queued: 0, running: 0, done: 0, skipped: 0, failed: 0 },
  bytesSaved: 0,
  jobs,
});

describe("transcode", () => {
  it("takes the file name from either slash", () => {
    expect(baseName("/a/b/c.mkv")).toBe("c.mkv");
    expect(baseName("D:\\x\\y.mkv")).toBe("y.mkv");
    expect(baseName("z.mkv")).toBe("z.mkv");
  });
  it("keeps the pending jobs of one title, by file name", () => {
    const st = status([
      job({ id: "1", state: "running", percent: 41.7, encoder: "libsvtav1" }),
      job({ id: "2", path: "/m/Show - S01E02.mkv", state: "done" }),
      job({ id: "3", path: "/m/Other - S01E01.mkv", titleId: 2 }),
      job({ id: "4", path: "/m/Movie.mkv", kind: "movie" }),
    ]);
    const m = pendingFor(st, "tv", 1);
    expect([...m.keys()]).toEqual(["Show - S01E01.mkv"]);
    expect(jobTag(m.get("Show - S01E01.mkv")!)).toBe("AV1 41%");
    expect(pendingFor(status(st.jobs, false), "tv", 1).size).toBe(0);
    expect(pendingFor(null, "tv", 1).size).toBe(0);
  });
  it("clears a stale badge and retries until a successful poll reports no jobs", async ({ onTestFinished }) => {
    vi.useFakeTimers();
    const poll = vi.spyOn(api, "transcodeFor")
      .mockResolvedValueOnce(status([job({ state: "running", percent: 42 })]))
      .mockRejectedValueOnce(new Error("offline"))
      .mockResolvedValueOnce(status([job({ state: "running", percent: 73 })]))
      .mockResolvedValue(status([]));
    const progress: (number | undefined)[] = [];
    const stop = watchConversions("tv", 1, (jobs) => progress.push(jobs.get("Show - S01E01.mkv")?.percent));
    onTestFinished(() => {
      stop();
      poll.mockRestore();
      vi.useRealTimers();
    });
    await vi.advanceTimersByTimeAsync(20_000);
    expect(progress).toEqual([42, undefined, 73, undefined]);
  });
  it("marks a held queue on titles and drops a missing file once skipped", () => {
    const tag = (j: TranscodeJob) => [...pendingFor({ ...status([j]), held: true, paused: true }, "tv", 1).values()].map(jobTag);
    expect(tag(job({}))).toEqual(["Conversion paused"]);
    expect(tag(job({ message: "Waiting for access to the media folder" }))).toEqual(["Conversion waiting"]);
    expect(tag(job({ state: "skipped", message: "Source file was removed" }))).toEqual([]);
  });
  it("tags queued jobs and computes the saved share", () => {
    expect(jobTag(job({}))).toBe("Conversion queued");
    expect(savedShare(job({ srcBytes: 1000, savedBytes: 540 }))).toBeCloseTo(0.54);
    expect(savedShare(job({}))).toBe(0);
    expect(jobTag(job({ state: "running", percent: 50, paused: true, encoder: "hevc_vaapi" }))).toBe("HEVC paused");
    expect(jobTag(job({ state: "running", percent: 50, encoder: "h264_vaapi" }))).toBe("H.264 50%");
    expect(jobTag(job({ state: "running", percent: 50, encoder: "av1_nvenc" }))).toBe("AV1 50%");
  });
  it("shows schedule times on the server's clock", () => {
    const now = new Date("2026-11-02T12:00:00Z"); // Monday
    expect(serverClock("2026-11-02T21:00:00Z", 3600, now)).toBe("22:00");
    expect(serverClock("2026-11-03T06:00:00Z", 3600, now)).toBe("Tue 07:00");
    expect(serverClock("2026-11-02T23:30:00Z", 0, now)).toBe("23:30");
  });
  it("uses the offset at each end of a daylight saving change", () => {
    const queue = { ...status([]), scheduled: true, held: true, zoneOffset: 3600 };
    expect(holdText({ ...queue, nextChange: "2026-03-29T07:00:00+02:00", nextChangeOffset: 7200 }, new Date("2026-03-28T22:30:00Z"))).toBe("Waiting until Sun 07:00");
    expect(holdText({ ...queue, nextChange: "2026-10-25T07:00:00Z", nextChangeOffset: 0 }, new Date("2026-10-24T23:30:00Z"))).toBe("Waiting until 07:00");
  });

  it("says what holds the queue", () => {
    const now = new Date("2026-11-02T12:00:00Z");
    const st = (over: Partial<TranscodeStatus>) => ({ ...status([]), ...over });
    expect(holdText(st({}), now)).toBe("");
    expect(holdText(st({ paused: true, held: true, scheduled: true, nextChange: "2026-11-02T22:00:00Z" }), now)).toBe("Paused");
    expect(holdText(st({ held: true, playbackHold: "Waiting for Jellyfin" }), now)).toBe("Waiting for Jellyfin");
    expect(holdText(st({ held: true, scheduled: true, nextChange: "2026-11-02T22:00:00Z", zoneOffset: 0 }), now)).toBe("Waiting until 22:00");
    expect(holdText(st({ scheduled: true, nextChange: "2026-11-03T07:00:00Z", zoneOffset: 0 }), now)).toBe("Open until Tue 07:00");
    expect(holdText(st({ paused: true, held: true, scheduled: true, outsideSchedule: true, nextChange: "2026-11-02T22:00:00Z" }), now)).toBe("Paused · Waiting until 22:00");
    expect(holdText(st({ paused: true, held: true, playbackHold: "Waiting for Jellyfin" }), now)).toBe("Paused · Waiting for Jellyfin");
    expect(holdText(st({ enabled: false, paused: true }), now)).toBe("");
  });
});
