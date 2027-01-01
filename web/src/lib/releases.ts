import { useCallback, useMemo, useState } from "react";
import { toast } from "sonner";
import type { FileInfo, GrabResult, Kind, MovieDetail, Release, SeriesDetail } from "./api";
import { errText, grabFailure, grabWarnings } from "./actions";
import { planEpisodes, planRate } from "./plan";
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

type RowResult = GrabResult & { fills?: number[] };

function uncertainSubmission(result: GrabResult) {
  return result.unconfirmed || (!result.ok && !result.retryable && !result.rejections?.length);
}

function pendingAssignments(picks: PlanPick[], previous: Iterable<RowResult>, queued: Set<number> = new Set()) {
  const sent = new Set(queued);
  for (const result of previous) {
    if (result.ok || uncertainSubmission(result)) for (const id of result.fills ?? []) sent.add(id);
  }
  return picks.flatMap(({ release, fills }) => {
    const remaining = fills.filter((id) => !sent.has(id));
    return remaining.length ? [{ release, fills: remaining }] : [];
  });
}

export function sheetSelection(
  plan: LivePlan, visible: Release[], chosen: Pick<Set<string>, "has">, results: Map<string, RowResult>,
  planned = pendingAssignments(plan.picks, results.values()),
) {
  // A successful substitute settles the assignment but doesn't turn the
  // original release's refusal into a success on its row.
  const handled = new Set(plan.picks.map((p) => p.release.key));
  for (const p of planned) handled.delete(p.release.key);
  const pending = (r: Release) => chosen.has(r.key) && !handled.has(r.key) && !results.get(r.key)?.ok;
  const selected = plan.all.filter(pending);
  const hidden = visible.length === plan.all.length ? 0 : selected.length - visible.filter(pending).length;
  if (hidden) return { selected, hidden, picksToGrab: [] };

  // Editing one row must not turn every retained pack into a manual
  // grab of all its advertised episodes. A deselected single can still
  // fall back to a retained pack if no other choice takes its place.
  const kept = new Map(planned.filter((p) => chosen.has(p.release.key)).map((p) => [p.release.key, p]));
  if (kept.size === planned.length && selected.length === planned.length) return { selected, hidden, picksToGrab: planned };
  const unassigned = new Set(planned.filter((p) => !chosen.has(p.release.key)).flatMap((p) => p.fills));
  for (const r of selected) {
    if (!kept.has(r.key)) for (const id of r.covers ?? []) unassigned.delete(id);
  }
  const picksToGrab = selected.map((release) => {
    const pick = kept.get(release.key);
    if (!pick) return release;
    const extra = (release.covers ?? []).filter((id) => unassigned.delete(id));
    return extra.length ? { release, fills: [...pick.fills, ...extra] } : pick;
  });
  return { selected, hidden, picksToGrab };
}

/** "Best" for this selection: a 60-episode pack is a poor answer to "just episode 5". */
export function fitScore(r: Release, wanted: Set<number>, kind: Kind): number {
  if (kind === "movie" || !r.covers?.length) return r.score;
  const fills = r.covers.filter((id) => wanted.has(id)).length;
  if (fills === 0) return -1;
  const extras = r.covers.length - fills;
  return planRate(r.score, fills, extras);
}

type Submit = (r: Release, opts: GrabOpts & { fills: number[]; hasSent: boolean }) => Promise<GrabResult>;
type PreviousGrab = GrabResult & { fills: number[]; covers?: number[] };
type Attempt = [string, PreviousGrab];

export function manualPick(release: Release, wanted: number[], kind: Kind): PlanPick {
  const fills = kind === "movie" ? [release.movieTmdb!] : (release.covers ?? []).filter((id) => wanted.includes(id));
  return { release, fills: fills.length ? fills : wanted };
}

export async function grabWithRetries(
  first: (PlanPick | Release)[], all: Release[], wanted: number[], kind: Kind, opts: GrabOpts, submit: Submit,
  previous: Iterable<Attempt> = [], queued = new Set<number>(),
) {
  const tried = new Set<string>();
  const attempts = new Map<number, number>();
  const settled = new Set(queued);
  const uncertain = new Map<number, GrabResult>();
  const failed = new Map<number, GrabResult>();
  const outcomes: GrabResult[] = [];
  const requested = new Set(wanted);
  const blocked = new Set(queued);
  const reserve = (result: GrabResult, fills: number[], covers: number[]) => {
    const unknown = uncertainSubmission(result);
    for (const id of fills) {
      settled.add(id);
      blocked.add(id);
      if (unknown) uncertain.set(id, result);
    }
    for (const id of covers) {
      if (unknown) {
        uncertain.set(id, result);
        blocked.add(id);
      } else if (result.ok && !requested.has(id)) blocked.add(id);
    }
  };
  const prior = new Map<string, Set<number>>();
  for (const [key, result] of previous) {
    if (!result.ok && !uncertainSubmission(result)) continue;
    const covers = result.covers ?? all.find((r) => r.key === key)?.covers ?? result.fills;
    reserve(result, result.fills, covers);
    const ids = prior.get(key) ?? new Set<number>();
    for (const id of result.fills) ids.add(id);
    prior.set(key, ids);
  }
  let warning: GrabResult | undefined;
  let picks = first.flatMap((p) => {
    // Explicit alternatives may target the same episode. Automatic picks
    // only submit assignments that no earlier release has taken.
    const planned = "release" in p;
    const { release, fills } = planned ? p : manualPick(p, wanted, kind);
    const taken = planned ? settled : prior.get(release.key);
    for (const id of fills) {
      const pending = uncertain.get(id);
      if (pending) {
        warning ??= pending;
        outcomes.push(pending);
      }
    }
    const remaining = fills.filter((id) => !queued.has(id) && !taken?.has(id));
    return remaining.length ? [{ release, fills: remaining }] : [];
  });
  let sent = 0;
  let last: GrabResult | undefined;
  for (let round = 0; picks.length; round++) {
    const retry = new Set<number>();
    for (const { release, fills } of picks) {
      const covers = kind === "tv" && release.covers?.length ? release.covers : fills;
      const conflict = covers.find((id) => uncertain.has(id) || (round > 0 && blocked.has(id)));
      if (conflict !== undefined) {
        const prior = uncertain.get(conflict);
        if (prior) outcomes.push(prior);
        for (const id of fills) {
          if (prior) failed.set(id, prior);
          if (!uncertain.has(id)) retry.add(id);
        }
        continue;
      }
      tried.add(release.key);
      const result = await submit(release, { ...opts, force: round === 0 && opts.force, fills, hasSent: sent > 0 });
      outcomes.push(result);
      const confirmed = result.ok && !result.unconfirmed;
      if (confirmed) {
        last = result;
        sent++;
      } else if (uncertainSubmission(result)) warning ??= result;
      for (const id of fills) {
        if (confirmed) failed.delete(id);
        else if (!settled.has(id)) {
          failed.set(id, result);
          if (result.retryable) {
            const count = (attempts.get(id) ?? 0) + 1;
            attempts.set(id, count);
            if (count < 4) retry.add(id);
          }
        }
      }
      if (!result.retryable) reserve(result, fills, covers);
    }
    const remaining = [...retry].filter((id) => !settled.has(id));
    if (!remaining.length) break;
    const eligible = all.filter((r) => !tried.has(r.key) && !r.covers?.some((id) => blocked.has(id)));
    picks = planFor(eligible, remaining, kind).picks;
  }
  const failures = [...failed.values()];
  const error = warning ?? failures.find((r) => !r.retryable) ?? failures[0];
  return { sent, last, error, warnings: grabWarnings(outcomes) };
}

export interface Grabber {
  pendingPicks: PlanPick[];
  busy: Set<string>;
  results: Map<string, GrabResult>;
  grab: (r: Release, opts?: GrabOpts) => Promise<number>;
  grabAll: (rs: (PlanPick | Release)[], opts?: GrabOpts) => Promise<number>;
}

function fileIdentity(file?: FileInfo) {
  return file?.downloadId || file?.id || file?.added || file?.path || "";
}

/** Tracks in-flight grabs and their outcomes, shared by the card and the sheet. */
export function useGrabber(plan: LivePlan, wanted: number[], detail: MovieDetail | SeriesDetail, onGrab: Submit, review: () => void): Grabber {
  const [busy, setBusy] = useState<Set<string>>(new Set());
  const { queued, owned } = useMemo(() => {
    const queued = new Set<number>();
    const owned = new Map<number, string | number>();
    if ("seasons" in detail) {
      for (const season of detail.seasons) for (const e of season.episodes) {
        if (e.queued) queued.add(e.id);
        if (e.hasFile) owned.set(e.id, fileIdentity(e.file));
      }
    } else {
      if (detail.queued) queued.add(detail.tmdbId!);
      if (detail.hasFile) owned.set(detail.tmdbId!, fileIdentity(detail.file));
      for (const m of detail.collection?.movies ?? []) if (m.hasFile && !owned.has(m.tmdbId)) owned.set(m.tmdbId, "");
    }
    return { queued, owned };
  }, [detail]);
  const [history, setHistory] = useState({ detail, owned, grabs: [] as Attempt[] });
  if (history.detail !== detail) {
    // Keep submissions across a refresh that hasn't caught up yet. Once
    // the queue or library takes over, its state governs future choices.
    const same = history.detail.key === detail.key && history.detail.source === detail.source;
    const grabs: Attempt[] = [];
    if (same) {
      for (const [key, result] of history.grabs) {
        const fills = result.fills.filter((id) => !queued.has(id) && (!owned.has(id) || history.owned.get(id) === owned.get(id)));
        if (fills.length) grabs.push([key, { ...result, fills }]);
      }
    }
    setHistory({ detail, owned, grabs });
  }
  const results = useMemo(() => {
    const current = new Map<string, PreviousGrab>();
    for (const [key, result] of history.grabs) {
      const prior = current.get(key);
      current.set(key, prior?.ok && result.ok ? { ...result, fills: [...prior.fills, ...result.fills] } : result);
    }
    for (const [key, result] of current) {
      const release = plan.all.find((r) => r.key === key);
      if (!release) continue;
      const pick = plan.picks.find((p) => p.release.key === key) ?? manualPick(release, wanted, detail.kind);
      if (!pick.fills.every((id) => result.fills.includes(id))) current.delete(key);
    }
    return current;
  }, [history, detail, plan, wanted]);
  const pendingPicks = useMemo(
    () => pendingAssignments(plan.picks, history.grabs.map(([, r]) => r), queued),
    [plan.picks, history, queued],
  );

  const grabAll = useCallback(
    async (rs: (PlanPick | Release)[], opts: GrabOpts = {}) => {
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
          ...prev,
          grabs: [...prev.grabs, [r.key, { ...out, fills: attempt.fills, covers: r.covers }]],
        }));
        return out;
      }, history.grabs, queued);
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
    [plan.all, wanted, detail, onGrab, history, queued, review],
  );

  return { busy, results, pendingPicks, grab: (r, opts) => grabAll([r], opts), grabAll };
}
