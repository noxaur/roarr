import { useCallback, useMemo, useState } from "react";
import { toast } from "sonner";
import type { GrabResult, Kind, LibraryItem, Release } from "./api";
import { errText, grabFailure, grabWarnings } from "./actions";
import { PER_GRAB, WASTE_FACTOR, planEpisodes } from "./plan";
import type { SearchState } from "./useSearch";

export type { Kind };

interface GrabOpts {
  force?: boolean;
  watchFirst?: boolean;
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
  const all = useMemo(() => [...state.releases.values()].filter(relevant), [state.version, relevant]); // eslint-disable-line react-hooks/exhaustive-deps
  return useMemo(() => planFor(all, wanted, kind), [all, wanted, kind]);
}

export function planFor(all: Release[], wanted: number[], kind: Kind): LivePlan {
  let picks: PlanPick[];
  let missing: number[];
  if (kind === "movie") {
    const best = new Map<number, Release>();
    for (const r of all) {
      if (r.rejected || !r.movieTmdb) continue;
      const cur = best.get(r.movieTmdb);
      if (r.score > (cur?.score ?? 0)) best.set(r.movieTmdb, r);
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

export function isPack(r: Release): boolean {
  if (r.kind === "episode") return false;
  if (["season", "multi-season", "complete", "multi"].includes(r.kind)) return true;
  return (r.covers?.length ?? 0) > 1;
}

export function sheetSelection(plan: LivePlan, visible: Release[], chosen: Pick<Set<string>, "has">, results: Map<string, GrabResult>) {
  const pending = (r: Release) => chosen.has(r.key) && !results.get(r.key)?.ok;
  const selected = plan.all.filter(pending);
  const hidden = visible.length === plan.all.length ? 0 : selected.length - visible.filter(pending).length;
  if (hidden) return { selected, hidden, picksToGrab: [] };

  // Keep the planner's episode assignments until the user changes the picks.
  const planned = plan.picks.filter(({ release }) => !results.get(release.key)?.ok);
  const unchanged = selected.length === planned.length && planned.every((p) => chosen.has(p.release.key));
  return { selected, hidden, picksToGrab: unchanged ? planned : selected };
}

/** "Best" for this selection: a 60-episode pack is a poor answer to "just episode 5". */
export function fitScore(r: Release, wanted: Set<number>, kind: Kind): number {
  if (kind === "movie" || !r.covers?.length) return r.score;
  const fills = r.covers.filter((id) => wanted.has(id)).length;
  if (fills === 0) return -1;
  const extras = r.covers.length - fills;
  return (r.score * fills - WASTE_FACTOR * r.score * extras - PER_GRAB) / fills;
}

type Submit = (r: Release, opts: GrabOpts & { fills: number[] }) => Promise<GrabResult>;
type PreviousGrab = GrabResult & { fills: number[] };

export function manualPick(release: Release, wanted: number[], kind: Kind): PlanPick {
  const fills = kind === "movie" ? [release.movieTmdb!] : (release.covers ?? []).filter((id) => wanted.includes(id));
  return { release, fills: fills.length ? fills : wanted };
}

export async function grabWithRetries(
  first: PlanPick[] | Release[], all: Release[], wanted: number[], kind: Kind, opts: GrabOpts, submit: Submit,
  previous?: Map<string, PreviousGrab>,
) {
  const tried = new Set<string>();
  const settled = new Set<number>();
  const uncertain = new Set<number>();
  const failed = new Map<number, GrabResult>();
  const outcomes: GrabResult[] = [];
  let picks = first.map((p) => "release" in p ? p : manualPick(p, wanted, kind));
  let sent = 0;
  let last: GrabResult | undefined;
  for (let round = 0; round < 4 && picks.length; round++) {
    const retry = new Set<number>();
    for (const { release, fills } of picks) {
      // A pack downloads its extras too, even when the planner assigned them to a better single.
      const covers = kind === "tv" && release.covers?.length ? release.covers : fills;
      if (covers.some((id) => uncertain.has(id))) {
        for (const id of fills) if (!uncertain.has(id)) retry.add(id);
        continue;
      }
      tried.add(release.key);
      const prior = previous?.get(release.key);
      const skipped = prior?.ok && fills.every((id) => prior.fills.includes(id));
      const result = skipped ? prior : await submit(release, { ...opts, force: round === 0 && opts.force, fills });
      outcomes.push(result);
      const confirmed = result.ok && !result.unconfirmed;
      if (confirmed) {
        if (!skipped) {
          last = result;
          sent++;
        }
      } else if (!result.retryable) {
        for (const id of covers) uncertain.add(id);
      }
      for (const id of fills) {
        if (confirmed) {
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
    const eligible = all.filter((r) => !tried.has(r.key) && !r.covers?.some((id) => settled.has(id) || uncertain.has(id)));
    picks = planFor(eligible, remaining, kind).picks;
  }
  const failures = [...failed.values()];
  // A second manual choice can have an unknown outcome even if an
  // earlier release filled every one of its episodes.
  const error = outcomes.find((r) => r.unconfirmed) ?? failures.find((r) => !r.retryable) ?? failures[0];
  return { sent, last, error, warnings: grabWarnings(outcomes) };
}

export interface Grabber {
  pendingPicks: PlanPick[];
  busy: Set<string>;
  results: Map<string, GrabResult>;
  grab: (r: Release, opts?: GrabOpts) => Promise<number>;
  grabAll: (rs: PlanPick[] | Release[], opts?: GrabOpts) => Promise<number>;
}

/** Tracks in-flight grabs and their outcomes, shared by the card and the sheet. */
export function useGrabber(plan: LivePlan, wanted: number[], detail: LibraryItem, onGrab: Submit, review: () => void): Grabber {
  const [busy, setBusy] = useState<Set<string>>(new Set());
  const [history, setHistory] = useState({ detail, grabs: new Map<string, PreviousGrab>() });
  const results = useMemo(() => {
    const current = new Map<string, PreviousGrab>();
    if (history.detail !== detail) return current;
    for (const [key, result] of history.grabs) {
      const release = plan.all.find((r) => r.key === key);
      if (!release) continue;
      const pick = plan.picks.find((p) => p.release.key === key) ?? manualPick(release, wanted, detail.kind);
      if (pick.fills.every((id) => result.fills.includes(id))) current.set(key, result);
    }
    return current;
  }, [history, detail, plan, wanted]);

  const grabAll = useCallback(
    async (rs: PlanPick[] | Release[], opts: GrabOpts = {}) => {
      const { sent, last, error, warnings } = await grabWithRetries(rs, plan.all, wanted, detail.kind, opts, async (r, attempt) => {
        setBusy((s) => new Set(s).add(r.key));
        let out: GrabResult;
        try {
          out = await onGrab(r, attempt);
        } catch (e) {
          out = { ok: false, unconfirmed: true, message: errText(e) };
        } finally {
          setBusy((s) => {
            const n = new Set(s);
            n.delete(r.key);
            return n;
          });
        }
        setHistory((prev) => ({
          detail,
          grabs: new Map(prev.detail === detail ? prev.grabs : []).set(r.key, { ...out, fills: attempt.fills }),
        }));
        return out;
      }, rs.length > 1 ? results : undefined);
      if (error) {
        const { message, action } = grabFailure(error, review);
        const notify = sent || error.unconfirmed ? toast.warning : toast.error;
        const title = sent ? `Sent ${sent} ${sent === 1 ? "release" : "releases"}. ${message}` : message;
        const reason = error.unconfirmed ? "" : error.rejections?.join(", ") || error.message;
        notify(title, { action, description: [reason, warnings].filter(Boolean).join(" "), duration: 12000 });
      } else if (warnings) {
        toast.warning(warnings, { duration: 12000 });
      } else if (last) toast.success(sent === 1 ? last.message : `Sent ${sent} releases to the download client`);
      return error ? 0 : sent;
    },
    [plan.all, wanted, detail, onGrab, results, review],
  );

  // The confirmation must exclude the same previous sends as the multi-release grab.
  const pendingPicks = plan.picks.length === 1 ? plan.picks : plan.picks.filter((p) => !results.get(p.release.key)?.ok);
  return { busy, results, pendingPicks, grab: (r, opts) => grabAll([r], opts), grabAll };
}
