import { useEffect, useRef, useState } from "react";
import { streamSearch, type Batch, type IndexerPlan, type Release } from "./api";

export interface IndexerState {
  name: string;
  queries: number;
  answered: number;
  errors: string[];
  disabled?: string;
}

export interface SearchState {
  releases: Map<string, Release>;
  indexers: Map<number, IndexerState>;
  /** Every stream finished cleanly: the results are complete. */
  done: boolean;
  /** At least one stream failed. Other streams may still be answering. */
  errored: boolean;
  retrying?: boolean;
  error?: string;
  version: number;
}

const empty = (): SearchState => ({ releases: new Map(), indexers: new Map(), done: false, errored: false, version: 0 });

/** How a stream ended; undefined while it is still open. */
export type StreamEnd = "done" | "error";

interface Stream {
  params: Record<string, string>;
  cancel: () => void;
  end?: StreamEnd;
  error?: string;
  indexers: Map<number, IndexerState>;
}

/**
 * The state of a search made of several streams. A stream that ended in an
 * error (a dropped connection, a failed lookup) leaves partial results, so
 * the search is never done: Get must not grab a plan built from them.
 */
export function settleStreams(ends: (StreamEnd | undefined)[]): { done: boolean; errored: boolean } {
  const ended = ends.length > 0 && ends.every(Boolean);
  const errored = ends.includes("error");
  return { done: ended && !errored, errored };
}

// Releases can be shared across scopes. Progress and failures belong only to active queries.
export function streamProgress(streams: Iterable<Pick<Stream, "indexers" | "error">>) {
  const indexers = new Map<number, IndexerState>();
  let error: string | undefined;
  for (const stream of streams) {
    error ??= stream.error;
    for (const [id, next] of stream.indexers) {
      const cur = indexers.get(id);
      if (!cur) {
        indexers.set(id, { ...next, errors: [...next.errors] });
        continue;
      }
      cur.queries += next.queries;
      cur.answered += next.answered;
      cur.errors.push(...next.errors);
      if (!next.disabled) cur.disabled = undefined;
    }
  }
  return { indexers, error };
}

// Each stream sends its best source so far. Use the same tie breakers
// as Session.merge, keeping the winning row's link, score and coverage together.
export function mergeRelease(releases: Map<string, Release>, next: Release) {
  const cur = releases.get(next.key);
  if (!cur) {
    releases.set(next.key, next);
    return;
  }
  const order = next.mergeRank - cur.mergeRank || next.seeders - cur.seeders ||
    next.score - cur.score || cur.indexerId - next.indexerId;
  const better = order > 0 || (order === 0 && next.guid <= cur.guid);
  const winner = better ? next : cur;
  const other = better ? cur : next;
  const indexers = Array.from(new Set([...cur.indexers, ...next.indexers]));
  const merged = { ...winner, indexers };
  if (winner.infoHash && !winner.rejected && !other.rejected && winner.score > 0 && other.score > 0) {
    const links = new Set(winner.alternateLinks);
    for (const link of [other.downloadUrl, other.magnetUrl, ...(other.alternateLinks ?? [])]) {
      if (link && link !== winner.downloadUrl && link !== winner.magnetUrl) links.add(link);
    }
    if (links.size) merged.alternateLinks = [...links];
  }
  releases.set(next.key, merged);
}

// The planner breaks ties by input order. Match Session.All once the
// streams finish, without sorting every incoming batch.
export function finalReleases(releases: Map<string, Release>) {
  return new Map([...releases].sort(([ka, a], [kb, b]) =>
    Number(a.rejected) - Number(b.rejected) || b.score - a.score || (ka < kb ? -1 : ka > kb ? 1 : 0)));
}

/**
 * Streams searches for one title. Several streams (the show-wide prefetch,
 * then narrower season/episode queries as the user picks a scope) merge into
 * one result set. Changing `key` starts over; streams that disappear from
 * the list are closed, new ones are opened, unchanged ones keep running.
 */
export function useSearch(key: string, streams: Record<string, string>[]) {
  const [attempt, setAttempt] = useState(0);
  const searchKey = JSON.stringify([key, attempt]);
  const retrying = useRef(false);
  const [state, setState] = useState<SearchState>(empty);
  const ref = useRef<SearchState>(state);
  const active = useRef(new Map<string, Stream>());
  const keyRef = useRef<string | null>(null);
  const raf = useRef(0);

  const flush = () => {
    raf.current = 0;
    ref.current = { ...ref.current, ...streamProgress(active.current.values()), version: ref.current.version + 1 };
    setState(ref.current);
  };
  const schedule = () => {
    if (!raf.current) raf.current = requestAnimationFrame(flush);
  };
  const settle = () => {
    const s = ref.current;
    const { done, errored } = settleStreams([...active.current.values()].map((x) => x.end));
    s.errored = errored;
    if (done || errored) s.retrying = false;
    if (done && !s.done) s.releases = finalReleases(s.releases);
    s.done = done;
  };

  const streamsKey = JSON.stringify(streams);
  useEffect(() => {
    if (keyRef.current !== searchKey) {
      for (const st of active.current.values()) st.cancel();
      active.current.clear();
      keyRef.current = searchKey;
      ref.current = { ...empty(), retrying: retrying.current };
      setState(ref.current);
    }
    const want = new Map(searchStreams(streams, active.current).map((p) => [JSON.stringify(p), p]));
    for (const [k, st] of active.current) {
      if (!want.has(k)) {
        st.cancel();
        active.current.delete(k);
      }
    }
    for (const [k, params] of want) {
      if (active.current.has(k)) continue;
      const st: Stream = { params, cancel: () => {}, indexers: new Map() };
      active.current.set(k, st);
      st.cancel = streamSearch(retrying.current ? { ...params, retry: "1" } : params, (ev) => {
        if (active.current.get(k) !== st) return;
        const s = ref.current;
        switch (ev.type) {
          case "plan":
            for (const p of ev.indexers ?? []) addPlan(st, p);
            break;
          case "batch":
            if (ev.batch) applyBatch(st, ev.batch);
            for (const r of ev.releases ?? []) mergeRelease(s.releases, r);
            break;
          case "error":
            st.error = ev.error;
            st.end = "error";
            break;
          case "done":
            st.end = "done";
            break;
        }
        settle();
        schedule();
      });
    }
    retrying.current = false;
    settle();
    schedule();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [searchKey, streamsKey]);

  useEffect(
    () => () => {
      // Streams keep running server-side into the cache; we only stop listening.
      for (const st of active.current.values()) st.cancel();
      active.current.clear();
      keyRef.current = null;
      if (raf.current) cancelAnimationFrame(raf.current);
      raf.current = 0;
    },
    [],
  );

  const retry = () => {
    retrying.current = true;
    setAttempt((n) => n + 1);
  };
  return { ...state, retry };
}

function addPlan(s: Stream, p: IndexerPlan) {
  const cur = s.indexers.get(p.id);
  if (cur) {
    cur.queries += p.queries;
    return;
  }
  s.indexers.set(p.id, { name: p.name, queries: p.queries, answered: 0, errors: [], disabled: p.disabled });
}

function applyBatch(s: Stream, b: Batch) {
  let cur = s.indexers.get(b.indexerId);
  if (!cur) {
    cur = { name: b.indexer, queries: 1, answered: 0, errors: [] };
    s.indexers.set(b.indexerId, cur);
  }
  cur.answered++;
  if (b.error) cur.errors.push(b.error);
}

// Keep the original show delivering its batches. Changing the selection only
// replaces the priority boost and any additional exact queries.
export function searchStreams(streams: Record<string, string>[], active: ReadonlyMap<string, Pick<Stream, "params" | "end" | "indexers">>) {
  return streams.flatMap((params) => {
    if (params.show !== "1") return [params];
    const base = [...active.values()].find(({ params: p }) =>
      p.show === "1" && p.id === params.id && p.tvdb === params.tvdb && p.tmdb === params.tmdb);
    if (!base?.indexers.size || base.end === "error") return [params];

    const show = base.params;
    if (show.episodes === params.episodes && show.seasons === params.seasons) return [show];
    const { episodes, seasons, ...target } = params;
    const original = show.episodes?.split(",");
    const extra = episodes?.split(",").filter((id) => !original?.includes(id));
    const focus = seasons?.split(",").filter((s) => {
      if (s === "0") return !show.seasons?.split(",").includes(s);
      return base.end !== "done" || extra?.length;
    });
    if (!extra?.length && !focus?.length) return [show];

    const follow: Record<string, string> = { ...target, show: "open" };
    if (extra?.length) follow.episodes = extra.join(",");
    if (focus?.length) follow.seasons = focus.join(",");
    return [show, follow];
  });
}
