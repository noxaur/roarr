import { discoverHref } from "./rank";
import type { ActivityItem, EpisodeDetail, LibraryItem, MovieDetail, VerifyCheck, VerifyRecord } from "./api";

/** "ok" means no decision is needed, including skipped checks and nothing missing. */
export type Outcome = "fail" | "warn" | "regrabFailed" | "unconfirmed" | "regrabbed" | "checking" | "ok";

export function outcome(r: VerifyRecord): Outcome {
  if (r.rejected) {
    const g = r.regrab;
    if (!g) return "checking";
    if (g.error) return "regrabFailed";
    if (g.result?.grabs?.some((x) => x.result.unconfirmed)) return "unconfirmed";
    if (g.result?.missing?.length) return "regrabFailed";
    return g.result?.grabs?.some((x) => x.result.ok) ? "regrabbed" : "ok";
  }
  if (r.dismissed) return "ok";
  if (r.state !== "done" || !r.verdict) return "checking";
  if (r.verdict.level === "fail") return "fail";
  if (r.verdict.level === "warn") return "warn";
  return "ok";
}

/** Records that wait for a decision and belong with stuck downloads. */
export const isBlocking = (r: VerifyRecord) => {
  const o = outcome(r);
  return o === "fail" || o === "regrabFailed" || o === "unconfirmed";
};

export const probePending = (r: VerifyRecord) =>
  r.source === "roarr" && r.state === "pending" && r.verdict?.level === "skip" && !r.dismissed && !r.rejected;

/** Records worth a badge: anything a person may want to act on. */
export const isFlagged = (r: VerifyRecord) => {
  const o = outcome(r);
  return probePending(r) || (o !== "ok" && o !== "checking" && o !== "regrabbed");
};

/** Keep the original order within each level. */
export function problems(r: VerifyRecord): VerifyCheck[] {
  const checks = r.verdict?.checks ?? [];
  return checks.filter((c) => c.level === "fail").concat(checks.filter((c) => c.level === "warn"));
}

/** One line for a row: the reason a person reads first. Pair it with tag(). */
export function headline(r: VerifyRecord): string {
  if (!r.rejected) return r.verdict?.summary ?? "";
  if (!r.regrab) return "Finding a replacement";
  if (outcome(r) === "unconfirmed") return "Check your download client before trying again.";
  return r.regrab.error || r.regrab.result?.message || r.regrab.message;
}

/** Short tag text for a badge. */
export function tag(r: VerifyRecord): string {
  switch (outcome(r)) {
    case "fail":
      return "Failed check";
    case "warn":
      return "Check warns";
    case "regrabFailed":
      return "Replacement failed";
    case "unconfirmed":
      return "Replacement unconfirmed";
    case "regrabbed":
      return "Re-grabbed";
    case "checking":
      return probePending(r) ? "Check pending" : "Checking";
  }
  return "Checked";
}

const lower = (s?: string) => (s ?? "").toLowerCase();

/** Records by download id (lowercase). */
export function byHash(records: VerifyRecord[]): Map<string, VerifyRecord> {
  const m = new Map<string, VerifyRecord>();
  for (const r of records) m.set(lower(r.hash), r);
  return m;
}

/** The record for a download in the queue, if the verifier follows it. */
export function forActivity(index: Map<string, VerifyRecord>, a: ActivityItem): VerifyRecord | undefined {
  return a.downloadId ? index.get(lower(a.downloadId)) : undefined;
}

type Title = Pick<LibraryItem, "id" | "source" | "tmdbId" | "tvdbId">;

function sameTitle(r: VerifyRecord, title: Title) {
  if (r.tvdbId && title.tvdbId) return r.tvdbId === title.tvdbId;
  return !r.tmdbId || !title.tmdbId || r.tmdbId === title.tmdbId;
}

// A native download can cover several files. A different download may
// already have replaced just one of them.
export type EpisodeCheck = VerifyRecord & { fileName?: string };

export function forEpisodes(records: VerifyRecord[], show: Title, episodes: Pick<EpisodeDetail, "id" | "file">[]) {
  const native = new Map<string, VerifyRecord>();
  const sonarr = new Map<number, VerifyRecord>();
  for (const r of records) {
    if (r.kind !== "tv" || !sameTitle(r, show)) continue;
    if (r.source === "roarr") native.set(lower(r.hash), r);
    else if (show.source !== "roarr" && r.seriesId === show.id) {
      for (const id of r.episodeIds ?? []) {
        const prev = sonarr.get(id);
        if (!prev || Date.parse(r.added) > Date.parse(prev.added)) sonarr.set(id, r);
      }
    }
  }
  const checks = new Map<number, EpisodeCheck>();
  for (const e of episodes) {
    const hash = e.file?.downloadId;
    let r: EpisodeCheck | undefined = hash ? native.get(lower(hash)) : sonarr.get(e.id);
    if (r?.fileVerdicts && e.file) {
      const name = e.file.path.split(/[\\/]/).pop()!;
      const verdict = r.fileVerdicts[name];
      if (!verdict) continue;
      const rejected = r.rejected && r.verdict?.file === verdict.file;
      r = { ...r, fileName: name, verdict, rejected, state: verdict.level === "skip" ? "pending" : "done" };
    }
    if (r && isFlagged(r)) checks.set(e.id, r);
  }
  return checks;
}

export function forMovie(records: VerifyRecord[], movie: Title & Pick<MovieDetail, "file">) {
  const hash = lower(movie.file?.downloadId);
  let best: VerifyRecord | undefined;
  for (const r of records) {
    if (r.kind !== "movie" || !sameTitle(r, movie)) continue;
    if (hash) {
      if (r.source === "roarr" && lower(r.hash) === hash) return r;
    } else if (movie.source !== "roarr" && r.movieId === movie.id) {
      if (!best || Date.parse(r.added) > Date.parse(best.added)) best = r;
    }
  }
  return best;
}

/**
 * Blocking records whose download already left the queue: they still need a
 * decision, so the Downloads list shows them as their own rows.
 */
export function orphans(records: VerifyRecord[], activity: ActivityItem[]): VerifyRecord[] {
  const queued = new Set(activity.map((a) => lower(a.downloadId)).filter(Boolean));
  return records.filter((r) => isBlocking(r) && !queued.has(lower(r.hash)));
}

/** Link to the title a record belongs to. */
export function hrefOf(r: VerifyRecord): string | undefined {
  if (r.kind === "tv" && r.seriesId) return `/tv/${r.seriesId}`;
  if (r.kind === "movie" && r.movieId) return `/movie/${r.movieId}`;
  if (r.tmdbId || (r.kind === "tv" && r.tvdbId)) return discoverHref({ ...r, inLibrary: false });
  return undefined;
}
