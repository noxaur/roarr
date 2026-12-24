import { useCallback, useMemo, useState } from "react";
import { toast } from "sonner";
import type { GrabResult, Kind, Release } from "./api";
import { errText, grabFailure } from "./actions";
import { PER_GRAB, WASTE_FACTOR, planEpisodes } from "./plan";
import type { SearchState } from "./useSearch";

export type { Kind };

export interface GrabOpts {
  force?: boolean;
  watchFirst?: boolean;
  fills?: number[];
}

export interface PlanPick {
  release: Release;
  fills: number[];
}

export interface LivePlan {
  /** Releases that matter for the current selection. */
  all: Release[];
  picks: PlanPick[];
  missing: number[];
  size: number;
}

/**
 * Which releases roarr would grab for the wanted set, recomputed as each
 * indexer answers. TV uses the shared planner (packs vs. single episodes);
 * movies take the best-scored release per movie.
 */
export function useLivePlan(state: SearchState, relevant: (r: Release) => boolean, wanted: number[], kind: Kind): LivePlan {
  // Everything derived from the release map recomputes on new batches only.
  const all = useMemo(() => [...state.releases.values()].filter(relevant), [state.version, relevant]); // eslint-disable-line react-hooks/exhaustive-deps
  return useMemo(() => planFor(all, wanted, kind), [all, wanted, kind]);
}

function planFor(all: Release[], wanted: number[], kind: Kind): LivePlan {
  let picks: PlanPick[];
  let missing: number[];
  if (kind === "movie") {
    const best = new Map<number, Release>();
    for (const r of all) {
      if (r.rejected || !r.movieTmdb) continue;
      const cur = best.get(r.movieTmdb);
      if (!cur || r.score > cur.score) best.set(r.movieTmdb, r);
    }
    picks = wanted.filter((id) => best.has(id)).map((id) => ({ release: best.get(id)!, fills: [id] }));
    missing = wanted.filter((id) => !best.has(id));
  } else {
    const byKey = new Map(all.map((r) => [r.key, r]));
    const pl = planEpisodes(
      wanted,
      all.map((r) => ({ key: r.key, score: r.score, rejected: r.rejected, covers: r.covers ?? [] })),
    );
    picks = pl.picks.map((x) => ({ release: byKey.get(x.key)!, fills: x.fills }));
    missing = pl.missing;
  }
  return { all, picks, missing, size: picks.reduce((n, x) => n + x.release.size, 0) };
}

/** "Best" for this selection: a 60-episode pack is a poor answer to "just episode 5". */
export function fitScore(r: Release, wanted: Set<number>, kind: Kind): number {
  if (kind === "movie" || !r.covers?.length) return r.score;
  const fills = r.covers.filter((id) => wanted.has(id)).length;
  if (fills === 0) return -1;
  const extras = r.covers.length - fills;
  return (r.score * fills - WASTE_FACTOR * r.score * extras - PER_GRAB) / fills;
}

type Submit = (r: Release, opts: GrabOpts) => Promise<GrabResult>;

export async function grabWithRetries(first: Release[], all: Release[], wanted: number[], kind: Kind, opts: GrabOpts, submit: Submit) {
  const tried = new Set<string>();
  const settled = new Set<number>();
  const failed = new Map<number, GrabResult>();
  let picks = first.map((release) => {
    const fills = kind === "movie" ? [release.movieTmdb!] : (release.covers ?? []).filter((id) => wanted.includes(id));
    return { release, fills: fills.length ? fills : wanted };
  });
  let sent = 0;
  let last: GrabResult | undefined;
  for (let round = 0; round < 4 && picks.length; round++) {
    const retry = new Set<number>();
    for (const { release, fills } of picks) {
      if (fills.some((id) => settled.has(id) && failed.has(id))) continue;
      tried.add(release.key);
      const result = await submit(release, { ...opts, force: round === 0 && opts.force, fills });
      if (result.ok && !result.unconfirmed) {
        last = result;
        sent++;
      }
      for (const id of fills) {
        if (result.ok && !result.unconfirmed) {
          settled.add(id);
          failed.delete(id);
        } else if (!settled.has(id)) {
          failed.set(id, result);
          if (result.retryable) retry.add(id);
          else settled.add(id);
        }
      }
    }
    const remaining = [...retry].filter((id) => !settled.has(id));
    if (!remaining.length || round === 3) break;
    const eligible = all.filter((r) => !tried.has(r.key) && !r.covers?.some((id) => settled.has(id)));
    picks = planFor(eligible, remaining, kind).picks;
  }
  const failures = [...failed.values()];
  return { sent, last, error: failures.find((r) => !r.retryable) ?? failures[0] };
}

export interface Grabber {
  busy: Set<string>;
  results: Map<string, GrabResult>;
  grab: (r: Release, opts?: GrabOpts) => Promise<number>;
  grabAll: (rs: Release[], opts?: GrabOpts) => Promise<number>;
}

/** Tracks in-flight grabs and their outcomes, shared by the card and the sheet. */
export function useGrabber(all: Release[], wanted: number[], kind: Kind, onGrab: Submit, review: () => void): Grabber {
  const [busy, setBusy] = useState<Set<string>>(new Set());
  const [results, setResults] = useState<Map<string, GrabResult>>(new Map());

  const grabAll = useCallback(
    async (rs: Release[], opts: GrabOpts = {}) => {
      const { sent, last, error } = await grabWithRetries(rs, all, wanted, kind, opts, async (r, attempt) => {
        const previous = results.get(r.key);
        if (rs.length > 1 && previous?.ok) return previous;
        setBusy((s) => new Set(s).add(r.key));
        let out: GrabResult;
        try {
          out = await onGrab(r, attempt);
        } catch (e) {
          out = { ok: false, message: errText(e) };
        } finally {
          setBusy((s) => {
            const n = new Set(s);
            n.delete(r.key);
            return n;
          });
        }
        setResults((m) => new Map(m).set(r.key, out));
        return out;
      });
      if (error) {
        const { message, action } = grabFailure(error, review);
        const notify = sent || error.unconfirmed ? toast.warning : toast.error;
        const title = sent ? `Sent ${sent} ${sent === 1 ? "release" : "releases"}. ${message}` : message;
        notify(title, { action, description: error.rejections?.join(", ") || error.message, duration: 12000 });
      } else if (last) toast.success(sent === 1 ? last.message : `Sent ${sent} releases to the download client`);
      return error ? 0 : sent;
    },
    [all, wanted, kind, onGrab, results, review],
  );

  return { busy, results, grab: (r, opts) => grabAll([r], opts), grabAll };
}
