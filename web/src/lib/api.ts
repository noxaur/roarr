// Typed client for roarr's API. Types mirror the Go structs in internal/app.

export type Kind = "tv" | "movie" | "music" | "audiobook";
/** Kinds whose title is a creator (artist, author) and whose items are works (albums, books). */
export type CreatorKind = "music" | "audiobook";

export interface LibraryItem {
  key: string;
  kind: Kind;
  id: number;
  title: string;
  sortTitle?: string;
  year?: number;
  poster?: string;
  status?: string;
  network?: string;
  monitored: boolean;
  have: number;
  total: number;
  sizeOnDisk?: number;
  tvdbId?: number;
  tmdbId?: number;
  imdbId?: string;
  /** MusicBrainz artist id (music), or the author's name (audiobook). */
  mbid?: string;
  aliases?: string[];
  anime?: boolean;
}

export interface EpisodeDetail {
  id: number;
  season: number;
  number: number;
  absolute?: number;
  title: string;
  airDate?: string;
  aired: boolean;
  hasFile: boolean;
  monitored: boolean;
  queued?: boolean;
  runtime?: number;
  file?: FileInfo;
}

/** A file on disk, as Sonarr/Radarr describe it. */
export interface FileInfo {
  id: number;
  path: string;
  size: number;
  quality?: string;
  resolution?: number;
  group?: string;
  codec?: string;
  hdr?: string;
  audio?: string;
  languages?: string;
  subtitles?: string;
  added?: string;
}

export interface ActionResult {
  ok: boolean;
  message: string;
  count?: number;
}

export type EpisodeAction = "delete" | "monitor" | "unmonitor" | "search";
export type DeleteOptions = { removeTorrent?: boolean; keepMonitored?: boolean };

export interface SeasonDetail {
  number: number;
  monitored: boolean;
  episodes: EpisodeDetail[];
}

/** The languages a title is grabbed and verified in (app.Languages). */
export interface TitleLanguages {
  audioLanguages: string[] | null;
  /** The audio languages were picked for this title, not taken from the default. */
  customAudio?: boolean;
  subtitleLanguages: string[] | null;
  customSubtitles?: boolean;
}

export interface SeriesDetail extends LibraryItem, TitleLanguages {
  inLibrary: boolean;
  overview?: string;
  fanart?: string;
  genres?: string[];
  runtime?: number;
  seasons: SeasonDetail[];
  synthetic?: boolean;
  path?: string;
  qualityProfileId?: number;
}

export interface CollectionMovie {
  tmdbId: number;
  imdbId?: string;
  title: string;
  year?: number;
  poster?: string;
  runtime?: number;
  inLibrary: boolean;
  libraryId?: number;
  hasFile: boolean;
}

export interface MovieDetail extends LibraryItem, TitleLanguages {
  inLibrary: boolean;
  hasFile: boolean;
  queued?: boolean;
  overview?: string;
  fanart?: string;
  genres?: string[];
  runtime?: number;
  collection?: { tmdbId: number; title: string; movies: CollectionMovie[] };
  file?: FileInfo;
  path?: string;
  qualityProfileId?: number;
}

export interface DiscoverItem {
  kind: Kind;
  title: string;
  year?: number;
  poster?: string;
  overview?: string;
  tmdbId?: number;
  tvdbId?: number;
  imdbId?: string;
  /** MusicBrainz artist id (music), or the author's name (audiobook). */
  mbid?: string;
  /** An author's book the search found, preselected on the author's page. */
  work?: string;
  rating?: number;
  inLibrary: boolean;
  libraryId?: number;
  requested?: boolean;
}

export interface ReleaseInfo {
  title: string;
  year?: number;
  seasons?: number[];
  episodes?: number[];
  absolute?: number[];
  fullSeason?: boolean;
  complete?: boolean;
  resolution?: number;
  source?: string;
  codec?: string;
  hdr?: string;
  audio?: string;
  channels?: string;
  tenBit?: boolean;
  service?: string;
  group?: string;
  /** Explicitly tagged audio languages. */
  languages?: string[];
  multi?: boolean;
  dualAudio?: boolean;
  /** Explicitly tagged subtitle languages ("Multi" for multi-sub). */
  subtitles?: string[];
  subbed?: boolean;
  hardSubbed?: boolean;
  special?: boolean;
  proper?: boolean;
  repack?: boolean;
  remux?: boolean;
  extended?: boolean;
}

export interface MusicInfo {
  artist: string;
  album?: string;
  year?: number;
  discography?: boolean;
  yearFrom?: number;
  yearTo?: number;
  format?: string;
  bitrate?: string;
  hiRes?: boolean;
  source?: string;
  group?: string;
}

/** What an audiobook release is (release.Audiobook); the books it holds are its covers. */
export interface BookInfo {
  format?: string;
  /** kbps */
  bitrate?: number;
  abridged?: boolean;
}

/** An artist or author page (app.ArtistDetail). */
export interface ArtistDetail extends LibraryItem {
  inLibrary: boolean;
  overview?: string;
  /** Lidarr's quality profile. */
  qualityProfileId?: number;
  albums: AlbumDetail[];
}

/** An album of an artist, or a book of an author. */
export interface AlbumDetail {
  id: number;
  /** The MusicBrainz release group, or the Audible ASIN of the book. */
  mbid: string;
  title: string;
  year?: number;
  /** Album, EP, Live, Compilation, ... */
  type?: string;
  /** Not a compilation, live album, soundtrack or remix; a book the author wrote alone. */
  studio: boolean;
  /** A book's series, with its number in each ("1", "2.5", "1-3" for a box set). */
  series?: { name: string; seq?: string }[];
  narrators?: string[];
  minutes?: number;
  /** Asked for once: missing while not on disk. */
  wanted?: boolean;
  cover?: string;
  hasFile: boolean;
  tracks?: number;
  size?: number;
  queued?: boolean;
}

export interface Release {
  key: string;
  title: string;
  indexer: string;
  indexerId: number;
  indexers: string[];
  size: number;
  seeders: number;
  leechers: number;
  ageHours: number;
  publishDate: string;
  protocol: string;
  guid: string;
  downloadUrl?: string;
  magnetUrl?: string;
  infoUrl?: string;
  infoHash?: string;
  info: ReleaseInfo;
  /** What an audio release holds. */
  music?: MusicInfo;
  book?: BookInfo;
  kind: string;
  /** Episode ids (tv), album ids (music) or book ids (audiobook). */
  covers?: number[];
  movieTmdb?: number;
  match: boolean;
  score: number;
  rejected: boolean;
  reasons?: string[];
  notes?: string[];
  /** The peer's folder a Soulseek release downloads; sent back as it came. */
  soulseek?: { user: string; dir: string; files: { filename: string; size: number }[] };
}

export interface IndexerPlan {
  id: number;
  name: string;
  queries: number;
  disabled?: string;
}

export interface Batch {
  indexerId: number;
  indexer: string;
  label: string;
  ms: number;
  cached: boolean;
  error?: string;
}

export interface SearchEvent {
  type: "plan" | "batch" | "done" | "error";
  indexers?: IndexerPlan[];
  batch?: Batch;
  releases?: Release[];
  error?: string;
  ms?: number;
  total?: number;
}

export interface GrabResult {
  ok: boolean;
  via?: string;
  message: string;
  rejections?: string[];
  retryable?: boolean;
  unconfirmed?: boolean;
  canForce?: boolean;
  seriesId?: number;
  movieId?: number;
  artistId?: number;
  hash?: string;
  watchFirst?: boolean;
}

export interface WatchFile {
  index: number;
  name: string;
  season: number;
  episode: number;
  size: number;
  progress: number;
  priority: number;
  skipped?: boolean;
  imported?: boolean;
  error?: string;
}

export interface WatchJob {
  hash: string;
  title: string;
  seriesTitle: string;
  seriesId: number;
  state: string;
  message?: string;
  files: WatchFile[];
  progress: number;
  speed: number;
}

export interface ActivityItem {
  id: string;
  source: string;
  kind: string;
  title: string;
  subtitle: string;
  release: string;
  poster?: string;
  href?: string;
  status: string;
  progress: number;
  size: number;
  sizeLeft: number;
  speed?: number;
  eta?: string;
  messages?: string[];
  downloadId?: string;
  watch?: WatchJob;
}

export interface RequestItem {
  id: number;
  status: string;
  kind: Kind;
  title: string;
  year?: number;
  poster?: string;
  tmdbId: number;
  tvdbId?: number;
  seasons?: number[];
  requestedBy: string;
  createdAt: string;
  available: string;
  inLibrary: boolean;
  libraryId?: number;
}

export interface ServiceStatus {
  configured: boolean;
  ok: boolean;
  version?: string;
  error?: string;
  url?: string;
  ms?: number;
}

export interface Prefs {
  resolutions: number[];
  videoCodecs: string[] | null;
  audioCodecs: string[] | null;
  size: "smaller" | "balanced" | "ignore" | "larger";
  allowRemux: boolean;
  allowHdr: boolean;
  maxGbPerHour: number;
  minSeeders: number;
  /** Audio languages the user understands; empty allows any. */
  languages: string[] | null;
  /** Subtitle languages the user needs; empty needs none. */
  subtitleLanguages: string[] | null;
  preferDualAudio: boolean;
  preferredGroups: string[] | null;
  blockedTerms: string[] | null;
}

export interface ServiceConfig {
  url: string;
  apiKey?: string;
  username?: string;
  password?: string;
}

export interface Settings {
  sonarr: ServiceConfig;
  radarr: ServiceConfig;
  lidarr: ServiceConfig;
  prowlarr: ServiceConfig;
  seerr: ServiceConfig;
  jellyfin: ServiceConfig;
  qbittorrent: ServiceConfig;
  slskd: ServiceConfig;
  authMode: string;
  authPassword?: string;
  jellyfinAdminOnly: boolean;
  trustedProxies?: string;
  prefs: Prefs;
  behaviour: {
    watchFirst: boolean;
    prefetch: boolean;
    indexerTimeout: number;
    cacheMinutes: number;
    seerrAutoFetch: boolean;
  };
  transcode: TranscodeSettings;
  verify: VerifySettings;
  import: ImportSettings;
}

/** AV1 conversion of imported files (config.Transcode). */
export interface TranscodeSettings {
  enabled: boolean;
  concurrency: number;
  nice: number;
  /** 0 = automatic, per resolution. */
  crf: number;
  /** SVT-AV1 speed, 1 slowest to 13 fastest. */
  preset: number;
  filmGrain: number;
  minSavings: number;
  pathMap?: string;
  /** Weekly windows in which conversion may run; empty or absent = any time. */
  schedule?: ScheduleWindow[];
}

/** A weekly span of server time (config.Window). */
export interface ScheduleWindow {
  /** Days the window starts on, 0 = Sunday to 6 = Saturday; empty = every day. */
  days?: number[];
  /** "HH:MM". A `to` at or before `from` ends the next day; "24:00" is the end of the day. */
  from: string;
  to: string;
}

/** Checks on finished downloads (config.Verify). */
export interface VerifySettings {
  /** Unset (absent or null) means on when ffprobe is installed. */
  enabled?: boolean | null;
  pathMap?: string;
}

/** Who downloads and imports grabs (config.Import). */
export interface ImportSettings {
  mode?: "arr" | "native" | string;
  tvRoot?: string;
  movieRoot?: string;
  /** roarr gets music into it when set, in either mode. */
  musicRoot?: string;
  /** roarr gets audiobooks into it when set, in either mode. */
  audiobookRoot?: string;
  transfer?: "hardlink" | "copy" | "move" | string;
  pathMap?: string;
  category?: string;
  savePath?: string;
  /** Hours between searches for monitored items that are not on disk (native library only); 0 = off. */
  missingSearchHours?: number;
  /** Minutes between reads of the indexers' feeds of new releases (native library only); 0 = off. */
  rssMinutes?: number;
  /** roarr keeps the library itself, without Sonarr or Radarr. */
  standalone?: boolean;
}

export type VerifyLevel = "pass" | "warn" | "fail" | "skip";

export interface VerifyCheck {
  /** payload | streams | duration | picture | resolution | codec | hdr | bitdepth | audio | subtitles */
  name: string;
  level: VerifyLevel;
  reason: string;
}

export interface Verdict {
  level: VerifyLevel;
  summary: string;
  file?: string;
  checks: VerifyCheck[] | null;
  media?: {
    container?: string;
    duration: number;
    width?: number;
    height?: number;
    videoCodec?: string;
    audio?: string[];
    subtitles?: string[];
  };
  at: string;
  tookMs: number;
}

/** One download followed by the verifier (app.VerifyRecord). */
export interface VerifyRecord {
  hash: string;
  source: string;
  kind: Kind;
  seriesId?: number;
  movieId?: number;
  episodeIds?: number[];
  title: string;
  release: string;
  added: string;
  state: "pending" | "checking" | "done";
  verdict?: Verdict;
  dismissed?: boolean;
  rejected?: boolean;
  regrab?: { at: string; auto: boolean; message: string; note?: string; error?: string; result?: AutoResult };
}

export interface VerifyList {
  enabled: boolean;
  items: VerifyRecord[];
  tools?: { ffprobe: string; ffmpeg: string };
}

export type TranscodeState = "queued" | "running" | "done" | "skipped" | "failed";

export interface TranscodeJob {
  id: string;
  path: string;
  title?: string;
  kind?: string;
  titleId?: number;
  state: TranscodeState;
  percent: number;
  speed?: string;
  srcBytes?: number;
  outBytes?: number;
  savedBytes?: number;
  crf?: number;
  encoder?: string;
  message?: string;
  /** Running, but held in place by a pause or the schedule. */
  paused?: boolean;
  queuedAt: string;
  startedAt?: string;
  finishedAt?: string;
}

export interface TranscodeStatus {
  enabled: boolean;
  available: boolean;
  encoder?: string;
  error?: string;
  concurrency: number;
  /** Held by hand. */
  paused?: boolean;
  /** Nothing may run now: paused, or outside the schedule. */
  held?: boolean;
  scheduled?: boolean;
  /** When the schedule next opens or closes. */
  nextChange?: string;
  /** The server's time zone, in which the schedule is read; offset in seconds east of UTC. */
  zone?: string;
  zoneOffset?: number;
  counts: Record<TranscodeState, number>;
  bytesSaved: number;
  jobs: TranscodeJob[];
}

/** A torrent roarr downloads and imports itself (app.NativeJob). */
export interface NativeJob {
  hash: string;
  release: string;
  kind: Kind;
  titleKey: string;
  titleName: string;
  href?: string;
  created: string;
  completedAt?: string;
  state: "waiting" | "downloading" | "importing" | "done" | "failed" | string;
  message?: string;
  progress: number;
  size: number;
  files: unknown[] | null;
  skipped?: string[];
}

export interface ImportsStatus {
  mode: string;
  tvRoot: string;
  movieRoot: string;
  musicRoot?: string;
  audiobookRoot?: string;
  transfer: string;
  pathMap: string;
  category: string;
  jobs: NativeJob[];
  files: { titleKey: string; path: string; size: number; release?: string; importedAt: string }[];
  takeover: TakeoverState;
  blocklist: Blocked[];
  standalone: boolean;
  missingSearchHours: number;
}

export interface Blocked {
  id: string;
  release: string;
  hash?: string;
  indexer?: string;
  kind?: Kind;
  titleKey?: string;
  title?: string;
  reason: string;
  /** RFC3339 */
  at: string;
}

export interface TakeoverState {
  running: boolean;
  started?: string;
  finished?: string;
  step?: string;
  shows: number;
  movies: number;
  files: number;
  skipped?: string[];
  error?: string;
}

export interface TakeoverCheck {
  id: string;
  ok: boolean;
  /** False: a warning, not a blocker. */
  need: boolean;
  label: string;
  hint?: string;
}

export interface TakeoverSource {
  titles: number;
  roots: { path: string; local?: string; ok: boolean }[];
  error?: string;
}

export interface TakeoverPlan {
  standalone: boolean;
  sonarr?: TakeoverSource;
  radarr?: TakeoverSource;
  checks: TakeoverCheck[];
  ready: boolean;
  state: TakeoverState;
}

/** Who keeps each kind of title. */
export interface LibraryKeepers {
  tv: "roarr" | "sonarr";
  movie: "roarr" | "radarr";
  music?: "roarr" | "lidarr";
  audiobook?: "roarr";
}

/** How roarr runs now; it arrives on the live socket. */
export interface AppStatus {
  version: string;
  importMode: string;
  standalone: boolean;
  library: LibraryKeepers;
  /** On when the setting is on or roarr runs the library. */
  seerrAutoFetch: boolean;
  /** Every audio language roarr can tell apart, by name. */
  languages: string[];
  /** roarr gets music: MUSIC_ROOT is set or Lidarr is connected. */
  music?: boolean;
  /** roarr gets audiobooks: AUDIOBOOK_ROOT is set. */
  audiobooks?: boolean;
}

/** /api/status: AppStatus and a probe of each service. */
export interface StatusAnswer extends AppStatus {
  services: Record<string, ServiceStatus>;
}

export interface AutoResult {
  indexerErrors?: number;
  rejected?: number;
  grabs: { release: string; fills: number; result: GrabResult; error?: string }[] | null;
  missing?: number[];
  waitedMs: number;
  message: string;
}

export class ApiError extends Error {
  constructor(public status: number, message: string) {
    super(message);
  }
}

let onUnauthorized: () => void = () => {};
export function setUnauthorizedHandler(f: () => void) {
  onUnauthorized = f;
}

/** Sends a request. Resolves to the answer when it is 2xx or 304; throws an ApiError otherwise. */
async function send(method: string, path: string, body?: unknown, headers?: Record<string, string>): Promise<Response> {
  const res = await fetch(path, {
    method,
    headers: { "X-Roarr": "1", ...(body !== undefined ? { "Content-Type": "application/json" } : {}), ...headers },
    body: body !== undefined ? JSON.stringify(body) : undefined,
    credentials: "same-origin",
  });
  if (res.status === 401 && !path.startsWith("/api/login")) onUnauthorized();
  if (!res.ok && res.status !== 304) {
    let msg = res.statusText;
    try {
      const j = await res.json();
      if (j.error) msg = j.error;
    } catch {
      /* not json: a proxy error page */
      if (res.status === 502 || res.status === 503 || res.status === 504 || res.status >= 520) {
        msg = `The proxy in front of roarr got no answer (HTTP ${res.status}). The request may still be running: check Activity before trying again.`;
      }
    }
    throw new ApiError(res.status, msg);
  }
  return res;
}

const call = async <T>(method: string, path: string, body?: unknown) => (await send(method, path, body)).json() as Promise<T>;

export const api = {
  me: () => call<{ authMode: string; authenticated: boolean; user?: string; version: string }>("GET", "/api/me"),
  login: (username: string, password: string) => call<{ ok: boolean }>("POST", "/api/login", { username, password }),
  logout: () => call<{ ok: boolean }>("POST", "/api/logout", {}),
  status: (fresh = false) => call<StatusAnswer>("GET", `/api/status${fresh ? "?fresh=1" : ""}`),
  /** Nudges a library reload; the result arrives on the live socket. `hard` waits for it. */
  refreshLibrary: (hard = false) => call<{ ok: boolean }>("POST", `/api/library/refresh${hard ? "?wait=1" : ""}`, {}),
  discover: (q: string) => call<{ results: DiscoverItem[] }>("GET", `/api/discover?q=${encodeURIComponent(q)}`),
  series: (id: number, fresh = false) => call<SeriesDetail>("GET", `/api/tv/${id}${fresh ? "?fresh=1" : ""}`),
  seriesByTvdb: (tvdb: number, tmdb?: number) => call<SeriesDetail>("GET", `/api/tv/tvdb/${tvdb}${tmdb ? `?tmdb=${tmdb}` : ""}`),
  movie: (id: number) => call<MovieDetail>("GET", `/api/movie/${id}`),
  movieByTmdb: (tmdb: number) => call<MovieDetail>("GET", `/api/movie/tmdb/${tmdb}`),
  artist: (kind: CreatorKind, id: number) => call<ArtistDetail>("GET", `/api/${kind}/${id}`),
  artistByMbid: (kind: CreatorKind, mbid: string) => call<ArtistDetail>("GET", `/api/${kind}/mbid/${encodeURIComponent(mbid)}`),
  /** Artists on MusicBrainz, or authors on Audible. */
  discoverCreators: (kind: CreatorKind, q: string) => call<{ results: DiscoverItem[] }>("GET", `/api/discover/${kind}?q=${encodeURIComponent(q)}`),
  grab: (body: {
    kind: Kind;
    seriesId?: number;
    tvdbId?: number;
    movieId?: number;
    tmdbId?: number;
    episodeIds?: number[];
    artistId?: number;
    mbid?: string;
    albumIds?: number[];
    release: Release;
    force?: boolean;
    watchFirst?: boolean;
  }) => call<GrabResult>("POST", "/api/grab", body),
  auto: (body: { kind: Kind; seriesId?: number; tvdbId?: number; tmdbId?: number; episodeIds?: number[]; seasons?: number[]; movies?: number[]; artistId?: number; mbid?: string; albums?: number[] }) =>
    call<AutoResult>("POST", "/api/auto", body),
  /** Picks the audio or subtitle languages of a show (TVDB id) or movie (TMDB id); null goes back to the default. */
  setLanguages: (kind: Kind, id: number, which: "audio" | "subtitles", languages: string[] | null) =>
    call<TitleLanguages>("PUT", `/api/languages/${kind}/${id}/${which}`, { languages }),
  /** Nudges an activity reload; the result arrives on the live socket. */
  refreshActivity: () => call<{ ok: boolean }>("POST", "/api/activity/refresh", {}),
  /** Nudges a verify reload; the result arrives on the live socket. */
  refreshVerify: () => call<{ ok: boolean }>("POST", "/api/verify/refresh", {}),
  removeActivity: (id: string, blocklist: boolean) =>
    call<{ ok: boolean }>("DELETE", `/api/activity/${encodeURIComponent(id)}${blocklist ? "?blocklist=1" : ""}`),
  requests: (filter: string) => call<{ items: RequestItem[]; configured: boolean }>("GET", `/api/requests?filter=${filter}`),
  requestAction: (id: number, action: "approve" | "decline") => call<{ ok: boolean }>("POST", `/api/requests/${id}/${action}`, {}),
  /** keepMonitored: a delete in roarr's library keeps the episodes monitored (Replace). */
  episodes: (seriesId: number, action: EpisodeAction, episodeIds: number[], o: DeleteOptions = {}) =>
    call<ActionResult>("POST", `/api/tv/${seriesId}/episodes`, { action, episodeIds, ...o }),
  patchTitle: (kind: Kind, id: number, patch: { monitored?: boolean; qualityProfileId?: number; season?: number }) =>
    call<{ ok: boolean }>("PATCH", `/api/${kind}/${id}`, patch),
  removeTitle: (kind: Kind, id: number, deleteFiles: boolean, removeTorrent = false) =>
    call<{ ok: boolean }>("DELETE", `/api/${kind}/${id}${deleteFiles ? `?deleteFiles=1${removeTorrent ? "&removeTorrent=1" : ""}` : ""}`),
  titleCommand: (kind: Kind, id: number, name: "refresh" | "search") => call<ActionResult>("POST", `/api/${kind}/${id}/command/${name}`, {}),
  deleteMovieFile: (id: number, o: DeleteOptions = {}) => {
    const q = new URLSearchParams();
    if (o.removeTorrent) q.set("removeTorrent", "1");
    if (o.keepMonitored) q.set("keepMonitored", "1");
    return call<ActionResult>("DELETE", `/api/movie/${id}/file${q.size ? `?${q}` : ""}`);
  },
  profiles: (kind: Kind) => call<{ profiles: { id: number; name: string }[] }>("GET", `/api/profiles/${kind}`),
  settings: () => call<{ settings: Settings; locked: Record<string, boolean> }>("GET", "/api/settings"),
  verify: () => call<VerifyList>("GET", "/api/verify"),
  verifyRecheck: (hash: string) => call<VerifyRecord>("POST", `/api/verify/${encodeURIComponent(hash)}/recheck`, {}),
  verifyRegrab: (hash: string) => call<VerifyRecord>("POST", `/api/verify/${encodeURIComponent(hash)}/regrab`, {}),
  verifyDismiss: (hash: string) => call<VerifyRecord>("POST", `/api/verify/${encodeURIComponent(hash)}/dismiss`, {}),
  transcode: () => call<TranscodeStatus>("GET", "/api/transcode"),
  transcodePause: (paused: boolean) => call<TranscodeStatus>("POST", `/api/transcode/${paused ? "pause" : "resume"}`, {}),
  imports: () => call<ImportsStatus>("GET", "/api/imports"),
  blocklist: () => call<{ items: Blocked[] }>("GET", "/api/blocklist"),
  unblock: (id: string) => call<{ ok: boolean }>("DELETE", `/api/blocklist/${encodeURIComponent(id)}`),
  takeoverPlan: () => call<TakeoverPlan>("GET", "/api/takeover"),
  startTakeover: () => call<TakeoverPlan>("POST", "/api/takeover", {}),
  saveSettings: (s: Settings) => call<{ settings: Settings; locked: Record<string, boolean> }>("PUT", "/api/settings", s),
};

/** Opens a streaming search. Returns a function that cancels it. */
export function streamSearch(params: Record<string, string>, onEvent: (e: SearchEvent) => void): () => void {
  const qs = new URLSearchParams(params).toString();
  const es = new EventSource(`/api/search?${qs}`);
  let closed = false;
  es.onmessage = (m) => {
    const ev = JSON.parse(m.data) as SearchEvent;
    onEvent(ev);
    if (ev.type === "done" || ev.type === "error") {
      closed = true;
      es.close();
    }
  };
  es.onerror = () => {
    if (!closed) onEvent({ type: "error", error: "search connection lost" });
    closed = true;
    es.close();
  };
  return () => {
    closed = true;
    es.close();
  };
}
