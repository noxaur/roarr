import { useEffect, useState } from "react";
import { api, type Kind, type ScheduleWindow, type TranscodeJob, type TranscodeStatus } from "./api";
import { pad } from "./format";

// Admin shows the queue. A title page only marks the
// files being converted right now.

export const isPending = (j: TranscodeJob) => j.state === "queued" || j.state === "running";

/** The last path segment, for either slash. */
export const baseName = (p: string) => p.slice(Math.max(p.lastIndexOf("/"), p.lastIndexOf("\\")) + 1);

/**
 * Pending jobs of one title, by file name. Paths differ between roarr and
 * the *arr when a path map is set, so the file name is the key.
 */
export function pendingFor(st: TranscodeStatus | null, kind: Kind, titleId: number): Map<string, TranscodeJob> {
  const m = new Map<string, TranscodeJob>();
  if (!st?.enabled) return m;
  for (const j of st.jobs ?? []) {
    if (isPending(j) && j.kind === kind && j.titleId === titleId) {
      m.set(baseName(j.path), st.held && !j.paused ? { ...j, paused: true } : j);
    }
  }
  return m;
}

export function jobTag(j: TranscodeJob): string {
  if (j.state !== "running") {
    if (j.message) return "Conversion waiting";
    return j.paused ? "Conversion paused" : "Conversion queued";
  }
  const codec = j.encoder === "hevc_vaapi" ? "HEVC" : j.encoder === "h264_vaapi" ? "H.264" : j.encoder?.includes("av1") ? "AV1" : "Conversion";
  return `${codec} ${j.paused ? "paused" : Math.floor(j.percent) + "%"}`;
}

const DAY_NAMES = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];

const LONG_NAMES = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];

/** Days in the order a week is shown, Monday first. */
export const WEEK = [1, 2, 3, 4, 5, 6, 0].map((d) => ({ day: d, short: DAY_NAMES[d], name: LONG_NAMES[d] }));

/** A new schedule window: every night. */
export const newWindow = (): ScheduleWindow => ({ days: [1, 2, 3, 4, 5, 6, 0], from: "23:00", to: "07:00" });

/**
 * A moment as the server's wall clock shows it, "07:00", or "Tue 07:00" when
 * it is not today there. The schedule is in server time, so the browser's
 * own zone is not used.
 */
export function serverClock(iso: string, offsetSec: number, now = new Date(), atOffsetSec = offsetSec): string {
  const at = new Date(Date.parse(iso) + atOffsetSec * 1000);
  const here = new Date(now.getTime() + offsetSec * 1000);
  const hm = `${pad(at.getUTCHours())}:${pad(at.getUTCMinutes())}`;
  return at.toISOString().slice(0, 10) === here.toISOString().slice(0, 10) ? hm : `${DAY_NAMES[at.getUTCDay()]} ${hm}`;
}

export function holdText(st: TranscodeStatus, now = new Date()): string {
  if (!st.enabled) return "";
  const at = st.nextChange ? serverClock(st.nextChange, st.zoneOffset ?? 0, now, st.nextChangeOffset) : "";
  const closed = st.outsideSchedule ?? (st.held && !st.paused && !st.playbackHold);
  const schedule = closed ? (at ? `Waiting until ${at}` : "Waiting for schedule") : "";
  const holds = [st.paused && "Paused", st.playbackHold, schedule].filter(Boolean).join(" · ");
  return holds || (st.scheduled && at ? `${st.counts.running ? "Running" : "Open"} until ${at}` : "");
}

/** Share of the source size saved, 0..1; 0 when unknown. */
export function savedShare(j: TranscodeJob): number {
  return j.srcBytes && j.savedBytes ? j.savedBytes / j.srcBytes : 0;
}

/**
 * Pending conversions for a title page. One request on open; it keeps
 * polling only while something of this title is queued or running.
 */
export function useConverting(kind: Kind, titleId: number): Map<string, TranscodeJob> {
  const [current, setCurrent] = useState<{ kind: Kind; titleId: number; jobs: Map<string, TranscodeJob> }>();
  useEffect(() => {
    if (titleId) return watchConversions(kind, titleId, (jobs) => setCurrent({ kind, titleId, jobs }));
  }, [kind, titleId]);
  return current?.kind === kind && current.titleId === titleId ? current.jobs : new Map();
}

export function watchConversions(kind: Kind, titleId: number, update: (jobs: Map<string, TranscodeJob>) => void) {
  let stop = false;
  let t: ReturnType<typeof setTimeout> | undefined;
  let active = false;
  const tick = async () => {
    const st = await api.transcodeFor(kind, titleId).catch(() => null);
    if (stop) return;
    const pending = pendingFor(st, kind, titleId);
    update(pending);
    // Clear stale badges on error, but keep checking a previously active queue.
    if (st) active = pending.size > 0;
    if (active) t = setTimeout(tick, 5000);
  };
  tick();
  return () => {
    stop = true;
    clearTimeout(t);
  };
}
