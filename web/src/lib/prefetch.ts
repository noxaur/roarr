import { api, type Kind, type MovieDetail, type SeriesDetail, type TitleLanguages } from "./api";
import { cached, peek, updateCached } from "./cache";
import { match } from "./router";

// Everything a page change waits on, fetched ahead: the page's code and its
// data. Links call prefetch() on hover, focus and press.

/** A page's code: loads once, and remembers the module when it has arrived. */
export interface Chunk<M> {
  (): Promise<M>;
  mod?: M;
}

function chunk<M>(load: () => Promise<M>): Chunk<M> {
  let p: Promise<M> | undefined;
  const c: Chunk<M> = () =>
    (p ??= load().then(
      (m) => (c.mod = m),
      (err) => {
        p = undefined; // a failed download can be tried again
        throw err;
      },
    ));
  return c;
}

export const pages = {
  series: chunk(() => import("../pages/Series")),
  movie: chunk(() => import("../pages/Movie")),
  activity: chunk(() => import("../pages/Activity")),
  requests: chunk(() => import("../pages/Requests")),
  settings: chunk(() => import("../pages/Settings")),
};

/** Loads every page's code once the browser is idle, so no click waits on a chunk. */
export function warmPages() {
  const idle = window.requestIdleCallback ?? ((f: () => void) => setTimeout(f, 300));
  idle(() => Object.values(pages).forEach((p) => p().catch(() => {})));
}

// Detail reads younger than this come from the cache without a request.
const FRESH = 15_000;

const normSeries = (x: SeriesDetail): SeriesDetail => ({ ...x, seasons: (x.seasons ?? []).map((s) => ({ ...s, episodes: s.episodes ?? [] })) });

export const keys = {
  series: (id: number) => `tv:${id}`,
  seriesTvdb: (tvdb: number, tmdb?: number) => `tvdb:${tvdb}:${tmdb ?? 0}`,
  movie: (id: number) => `movie:${id}`,
  movieTmdb: (tmdb: number) => `tmdb:${tmdb}`,
};

// A title may be cached under its library ID and several discovery links.
export function updateTitleLanguages(kind: Kind, id: number, saved: TitleLanguages) {
  const edit = (d: SeriesDetail | MovieDetail) =>
    (kind === "tv" ? d.tvdbId : d.tmdbId) === id ? { ...d, customAudio: false, customSubtitles: false, ...saved } : d;
  updateCached(`${kind}:`, edit);
  updateCached(kind === "tv" ? "tvdb:" : "tmdb:", edit);
}

export const loadSeries = (id: number, fresh = false) => cached(keys.series(id), () => api.series(id, fresh).then(normSeries), FRESH, fresh);
export const loadSeriesByTvdb = (tvdb: number, tmdb?: number, fresh = false) =>
  cached(keys.seriesTvdb(tvdb, tmdb), () => api.seriesByTvdb(tvdb, tmdb).then(normSeries), FRESH, fresh);
export const loadMovie = (id: number, fresh = false) => cached(keys.movie(id), () => api.movie(id), FRESH, fresh);
export const loadMovieByTmdb = (tmdb: number, fresh = false) => cached(keys.movieTmdb(tmdb), () => api.movieByTmdb(tmdb), FRESH, fresh);

const SETTINGS_FRESH = 60_000;
export const loadSettings = () => cached("settings", api.settings, SETTINGS_FRESH);
export const savedBehaviour = () => peek<Awaited<ReturnType<typeof api.settings>>>("settings", SETTINGS_FRESH)?.settings.behaviour;

// Leave two of the browser's six HTTP/1.1 connections for the chosen title
// and its search. Drop excess hints instead of queuing them ahead of a click.
const MAX_SPECULATIVE = 4;
const speculative = new Set<Promise<unknown>>();

/** Starts loading the code and the data that the page at `to` needs. */
export function prefetch(to: string, intent: "speculative" | "press" = "speculative") {
  const u = new URL(to, location.origin);
  const path = u.pathname;
  const quiet = (p: Promise<unknown>) => p.catch(() => {});
  const detail = <Args extends unknown[]>(load: (...args: Args) => Promise<unknown>, ...args: Args) => {
    if (intent === "press") return quiet(load(...args));
    if (speculative.size >= MAX_SPECULATIVE) return;
    const read = load(...args);
    speculative.add(read);
    quiet(read.finally(() => speculative.delete(read)));
  };
  let m: Record<string, string> | null;
  if (path.startsWith("/tv/")) quiet(loadSettings());
  if ((m = match("/tv/tvdb/:tvdb", path))) {
    quiet(pages.series());
    detail(loadSeriesByTvdb, +m.tvdb, +(u.searchParams.get("tmdb") ?? 0) || undefined);
  } else if ((m = match("/tv/:id", path))) {
    quiet(pages.series());
    detail(loadSeries, +m.id);
  } else if ((m = match("/movie/tmdb/:tmdb", path))) {
    quiet(pages.movie());
    detail(loadMovieByTmdb, +m.tmdb);
  } else if ((m = match("/movie/:id", path))) {
    quiet(pages.movie());
    detail(loadMovie, +m.id);
  } else if (path === "/downloads" || path === "/activity") quiet(pages.activity());
  else if (path === "/requests") quiet(pages.requests());
  else if (path === "/admin" || path === "/settings") {
    quiet(pages.settings());
    quiet(loadSettings());
  }
}
