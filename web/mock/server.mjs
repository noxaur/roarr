// A stand-in for roarr's API so the UI can be developed and screenshotted
// without a *arr stack:  node mock/server.mjs  then  ROARR_API=http://localhost:3999 npm run dev
import { createHash } from "node:crypto";
import { createServer } from "node:http";
import { text } from "node:stream/consumers";
import { setTimeout as delay } from "node:timers/promises";
import { pathToFileURL } from "node:url";

const PORT = +(process.env.PORT || 3999);

const shows = [
  { id: 1, title: "Severance", year: 2022, network: "Apple TV+", status: "continuing", seasons: [10, 10], have: [10, 6], queued: [[], [7]] },
  { id: 2, title: "The Expanse", year: 2015, network: "Amazon", status: "ended", seasons: [10, 13, 13, 13, 10, 6], have: [10, 13, 13, 13, 10, 6], queued: [] },
  { id: 3, title: "Sousou no Frieren", year: 2023, network: "NTV", status: "continuing", anime: true, seasons: [28], have: [20], queued: [[21]] },
  { id: 4, title: "Pluribus", year: 2025, network: "Apple TV+", status: "continuing", seasons: [9], have: [4], queued: [[]] },
  { id: 5, title: "Slow Horses", year: 2022, network: "Apple TV+", status: "continuing", seasons: [6, 6, 6, 6, 6], have: [6, 6, 6, 0, 0], queued: [], monitored: false },
];
const movies = [
  { id: 11, title: "Dune: Part Two", year: 2024, hasFile: true, size: 14.2e9, tmdbId: 693134 },
  { id: 12, title: "The French Dispatch", year: 2021, hasFile: false, tmdbId: 542178 },
  { id: 13, title: "Blade Runner 2049", year: 2017, hasFile: true, size: 9.8e9, tmdbId: 335984 },
  { id: 14, title: "Perfect Days", year: 2023, hasFile: false, tmdbId: 976893, queued: true },
];

const size = Number(process.env.MOCK_LIBRARY_SIZE || 9);
if (!Number.isSafeInteger(size) || size < 9) throw new Error("MOCK_LIBRARY_SIZE must be an integer of at least 9");
while (shows.length + movies.length < size) {
  const id = 100 + shows.length + movies.length;
  const title = `Title ${id}`;
  const year = 1980 + id % 45;
  if (shows.length > movies.length) {
    movies.push({ id, title, year, tmdbId: 1_000_000 + id, hasFile: id % 3 !== 0, size: id % 3 ? 5e9 : 0 });
  } else {
    shows.push({ id, title, year, status: "ended", seasons: [10], have: [id % 11], queued: [] });
  }
}

const pad = (n) => String(n).padStart(2, "0");
const episodeTotal = (episodes) => episodes.filter((e) => e.hasFile || (e.aired && e.monitored)).length;
let epId = 1000;
const series = shows.map((s) => {
  const seasons = s.seasons.map((count, si) => ({
    number: si + 1,
    monitored: true,
    episodes: Array.from({ length: count }, (_, i) => {
      const n = i + 1;
      const hasFile = n <= s.have[si];
      const queued = (s.queued[si] ?? []).includes(n);
      const aired = !(si === s.seasons.length - 1 && n > count - 2 && s.status === "continuing");
      return {
        id: epId++,
        season: si + 1,
        number: n,
        absolute: s.anime ? n : undefined,
        title: `Episode ${n}`,
        airDate: `2025-0${1 + (si % 8)}-${String(1 + ((n * 7) % 27)).padStart(2, "0")}`,
        aired,
        hasFile,
        monitored: s.monitored !== false,
        queued,
        runtime: 48,
        file: hasFile
          ? { id: epId, path: `/tv/${s.title}/Season ${pad(si + 1)}/${s.title} - S${pad(si + 1)}E${pad(n)}.mkv`, size: 1.3e9 + n * 2e7, quality: "WEBDL-1080p", resolution: 1080, group: "NTb", codec: "x265", audio: "EAC3", languages: "English" }
          : undefined,
      };
    }),
  }));
  const all = seasons.flatMap((x) => x.episodes).filter((e) => e.aired);
  return {
    key: `tv:${s.id}`,
    source: "mock-tv",
    kind: "tv",
    id: s.id,
    title: s.title,
    year: s.year,
    network: s.network,
    status: s.status,
    monitored: s.monitored !== false,
    anime: s.anime,
    have: all.filter((e) => e.hasFile).length,
    total: episodeTotal(all),
    sizeOnDisk: all.filter((e) => e.hasFile).reduce((n, e) => n + e.file.size, 0),
    tvdbId: 70000 + s.id,
    inLibrary: true,
    runtime: 48,
    seasons,
    path: `/tv/${s.title}`,
    qualityProfileId: 1,
  };
});
const movieDetails = movies.map((m) => ({
  key: `movie:${m.id}`,
  source: "mock-movie",
  kind: "movie",
  id: m.id,
  title: m.title,
  year: m.year,
  monitored: true,
  have: m.hasFile ? 1 : 0,
  total: 1,
  sizeOnDisk: m.size ?? 0,
  tmdbId: m.tmdbId,
  inLibrary: true,
  hasFile: m.hasFile,
  queued: m.queued,
  runtime: 118,
  file: m.hasFile ? { id: m.id, path: `/movies/${m.title} (${m.year})/${m.title}.mkv`, size: m.size, quality: "Bluray-2160p", resolution: 2160, group: "FraMeSToR", codec: "x265", hdr: "DV", audio: "TrueHD Atmos", languages: "English", subtitles: "English, French" } : undefined,
  path: `/movies/${m.title} (${m.year})`,
  qualityProfileId: 1,
}));

// Not in the library: what a lookup by TVDB or TMDB id answers.
const lookupShows = [
  {
    key: "tv:0", kind: "tv", id: 0, title: "Andor", year: 2022, network: "Disney+", status: "ended", monitored: false, have: 0, total: 24, tvdbId: 393189, tmdbId: 83867, inLibrary: false, synthetic: true, runtime: 45,
    seasons: [1, 2].map((sn) => ({ number: sn, monitored: false, episodes: Array.from({ length: 12 }, (_, i) => ({ id: -(sn * 10000 + i + 1), season: sn, number: i + 1, title: `Episode ${i + 1}`, aired: true, hasFile: false, monitored: false })) })),
  },
];
const lookupMovies = [{ key: "movie:0", kind: "movie", id: 0, title: "Dune", year: 2021, monitored: false, have: 0, total: 1, tmdbId: 438631, inLibrary: false, hasFile: false, runtime: 155 }];
const showByTvdb = (tvdb) => [...series, ...lookupShows].find((x) => x.tvdbId === tvdb);
const showFor = (id, tvdb) => id ? series.find((x) => x.id === id) : showByTvdb(tvdb);
const movieByTmdb = (tmdb) => [...movieDetails, ...lookupMovies].find((x) => x.tmdbId === tmdb);

const library = { items: [...series, ...movieDetails].map(({ seasons: _s, file: _f, ...rest }) => rest), errors: {} };

// ---- Live socket (RFC 6455, text frames only) ---------------------------------
const WS_GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11";
let etag = "1";
let lastPatch;
const liveSockets = new Set();

function wsFrame(text) {
  const body = Buffer.from(text);
  let head;
  if (body.length < 126) head = Buffer.from([0x81, body.length]);
  else if (body.length < 65536) {
    head = Buffer.alloc(4);
    head[0] = 0x81;
    head[1] = 126;
    head.writeUInt16BE(body.length, 2);
  } else {
    head = Buffer.alloc(10);
    head[0] = 0x81;
    head[1] = 127;
    head.writeBigUInt64BE(BigInt(body.length), 2);
  }
  return Buffer.concat([head, body]);
}

function wsSend(socket, message) {
  if (socket.destroyed || !socket.writable) return;
  if (socket.streamLibrary && (message.type === "snapshot" || message.type === "patch")) {
    // Keep the nine-title fixture streaming too.
    const { items, upsert, etag, errors, from, remove } = message;
    const titles = items ?? upsert;
    let batch = titles.length > 64 ? 64 : 4;
    if (titles.length > batch) {
      const ordered = [...titles].sort((a, b) => (a.title < b.title ? -1 : a.title > b.title ? 1 : 0));
      let offset = 0;
      while (offset + batch < ordered.length) {
        socket.write(wsFrame(JSON.stringify({ type: "batch", offset, items: ordered.slice(offset, offset + batch) })));
        offset += batch;
        batch = Math.min(4096, batch * 4);
      }
      message = { type: "batch", offset, items: ordered.slice(offset), etag, errors, from, remove };
    }
  }
  socket.write(wsFrame(JSON.stringify(message)));
}

function publish({ upsert = [], remove = [] } = {}) {
  const from = etag;
  etag = String(Number(etag) + 1);
  const patch = { type: "patch", from, etag, upsert, remove, errors: library.errors };
  lastPatch = upsert.length + remove.length <= 32 ? patch : undefined;
  for (const socket of liveSockets) wsSend(socket, patch);
}

// A reload from Sonarr/Radarr; several requests in a row share one. Nothing
// changed upstream here, so it publishes no patch.
let refreshing = null;
function nudgeLibrary(res, wait) {
  refreshing ??= delay(300).finally(() => { refreshing = null; });
  if (wait) refreshing.then(() => json(res, { ok: true }));
  else json(res, { ok: true });
}

const epOf = (showId, season, n) => series.find((x) => x.id === showId).seasons[season - 1].episodes[n - 1].id;
const activity = {
  items: [
    { id: "a1", episodeIds: [epOf(1, 2, 7)], source: "sonarr", kind: "tv", title: "Severance", subtitle: "S02E07", downloadId: "c0ffee07", release: "Severance.S02E07.1080p.ATVP.WEB-DL.DDP5.1.Atmos.H.264-FLUX", href: "/tv/1", status: "downloading", progress: 0.62, size: 2.9e9, sizeLeft: 1.1e9, speed: 11.2e6, eta: "2m" },
    { id: "a2", episodeIds: [epOf(3, 1, 21)], source: "sonarr", kind: "tv", title: "Sousou no Frieren", subtitle: "S01E21", downloadId: "f00d0021", release: "[SubsPlease] Sousou no Frieren - 21 (1080p) [A1B2C3D4].mkv", href: "/tv/3", status: "queued", progress: 0, size: 0, sizeLeft: 0 },
    { id: "a3", source: "radarr", kind: "movie", title: "Perfect Days", subtitle: "2023", downloadId: "da150014", release: "Perfect.Days.2023.1080p.BluRay.x264-GROUP", href: "/movie/14", status: "warning", progress: 0.1, size: 8e9, sizeLeft: 7.2e9, messages: ["No seeders for 2 days. qBittorrent reports the torrent as stalled."] },
    {
      id: "watch:b1005005", episodeIds: [epOf(4, 1, 5)], source: "sonarr", kind: "tv",
      title: "Pluribus", subtitle: "S01E05", downloadId: "b1005005", release: "Pluribus.S01.720p.HDTV.x264-SYNCOPY",
      href: "/tv/4", status: "failed", progress: 1, size: 1.1e9, sizeLeft: 0,
      watch: {
        hash: "b1005005", seriesTitle: "Pluribus", seriesId: 4, title: "Pluribus.S01.720p.HDTV.x264-SYNCOPY",
        state: "failed", progress: 1, speed: 0, message: "Sonarr could not import 1 episode file.",
        wanted: [epOf(4, 1, 5)], previousFiles: { [epOf(4, 1, 5)]: 23 },
        files: [{ index: 0, name: "Pluribus.S01E05.mkv", season: 1, episode: 5, size: 1.1e9, progress: 1,
          priority: 7, episodeIds: [epOf(4, 1, 5)], error: "Import failed: sample file detected." }],
      },
    },
    { id: "a5", episodeIds: series.find((s) => s.id === 5).seasons[3].episodes.map((e) => e.id), source: "roarr", kind: "tv", title: "Slow Horses", subtitle: "S04", downloadId: "5104e504", release: "Slow.Horses.S04.1080p.ATVP.WEB-DL.DDP5.1.H.264-NTb", href: "/tv/5", status: "stalled", progress: 0.31, size: 14e9, sizeLeft: 9.7e9 },
    { id: "a7", source: "roarr", kind: "tv", title: "Severance", subtitle: "S02E08", release: "Severance.S02E08.1080p.WEB-DL", href: "/tv/1", status: "replacing", messages: ["No data arrived for an hour."], progress: 0.2, size: 2e9, sizeLeft: 1.6e9 },
    { id: "a6", source: "radarr", kind: "movie", title: "The French Dispatch", subtitle: "2021", downloadId: "f4e9c012", release: "The.French.Dispatch.2021.1080p.BluRay.x264-GROUP", href: "/movie/12", status: "paused", progress: 0.44, size: 9e9, sizeLeft: 5e9 },
  ],
  errors: {},
};

const withRequests = process.env.MOCK_REQUESTS === "1";
const settings = {
  settings: {
    sonarr: { url: "http://sonarr:8989", apiKey: "xxx" },
    radarr: { url: "http://radarr:7878", apiKey: "xxx" },
    prowlarr: { url: "http://prowlarr:9696", apiKey: "xxx" },
    seerr: withRequests ? { url: "http://seerr:5055", apiKey: "xxx" } : { url: "", apiKey: "" },
    jellyfin: { url: "", apiKey: "" },
    qbittorrent: { url: "http://qbit:8080", username: "admin", password: "x" },
    authMode: "none",
    jellyfinAdminOnly: true,
    prefs: { resolutions: [1080, 2160, 720], videoCodecs: ["av1", "x265", "x264"], audioCodecs: ["Opus", "DDP", "AAC"], size: "balanced", allowRemux: false, allowHdr: true, maxGbPerHour: 12, minSeeders: 1, languages: ["English"], subtitleLanguages: [], preferDualAudio: false, preferredGroups: null, blockedTerms: null },
    behaviour: { watchFirst: true, prefetch: true, indexerTimeout: 30, cacheMinutes: 20, seerrAutoFetch: false },
    transcode: { enabled: true, mode: "software", concurrency: 1, nice: 10, crf: 0, preset: 8, filmGrain: 0, minSavings: 15, pathMap: "/tv=/media/tv,/movies=/media/movies", schedule: [{ days: [1, 2, 3, 4, 5], from: "22:00", to: "07:00" }, { days: [6, 0], from: "00:00", to: "24:00" }] },
    verify: { pathMap: "/downloads=/data/downloads" },
    import: { mode: "arr", transfer: "hardlink", category: "roarr", missingSearchHours: 24, rssMinutes: 15 },
  },
  locked: { PROWLARR_URL: true, PROWLARR_API_KEY: true, TRANSCODE_NICE: true },
};

// ---- Download checks --------------------------------------------------------

const ago = (min) => new Date(Date.now() - min * 60e3).toISOString();
const verdict = (level, summary, checks, extra = {}) => ({ level, summary, checks, at: ago(3), tookMs: 4200, ...extra });
const pass = (name, reason) => ({ name, level: "pass", reason });

const verifyRecs = [
  {
    hash: "c0ffee06", source: "sonarr", kind: "tv", seriesId: 1, episodeIds: [epOf(1, 2, 6)], title: "Severance",
    release: "Severance.S02E06.1080p.WEB.H264-SUCCESSORS", added: ago(90), state: "done",
    verdict: verdict("fail", "frames are black or one static image", [
      pass("payload", "one video file, 1.4 GB"),
      { name: "picture", level: "fail", reason: "frames are black or one static image (9 of 9 samples)" },
      { name: "duration", level: "warn", reason: "runs 12 min, the episode runs 48 min" },
      pass("resolution", "1920x1080 as claimed"),
    ]),
  },
  {
    hash: "c0ffee07", source: "sonarr", kind: "tv", seriesId: 1, episodeIds: [epOf(1, 2, 7)], title: "Severance",
    release: "Severance.S02E07.1080p.ATVP.WEB-DL.DDP5.1.Atmos.H.264-FLUX", added: ago(20), state: "done",
    verdict: verdict("warn", "claims Atmos, the audio is plain EAC3 5.1", [
      pass("payload", "one video file"),
      pass("picture", "real, changing frames"),
      { name: "audio", level: "warn", reason: "claims Atmos, the audio is plain EAC3 5.1" },
    ]),
  },
  {
    hash: "f00d0021", source: "sonarr", kind: "tv", seriesId: 3, episodeIds: [epOf(3, 1, 21)], title: "Sousou no Frieren",
    release: "[SubsPlease] Sousou no Frieren - 21 (1080p) [A1B2C3D4].mkv", added: ago(5), state: "pending",
  },
  {
    hash: "b1ade213", source: "radarr", kind: "movie", movieId: 13, title: "Blade Runner 2049",
    release: "Blade.Runner.2049.2017.2160p.UHD.BluRay.x265.HDR.TrueHD.Atmos-FraMeSToR", added: ago(60 * 30), state: "done",
    verdict: verdict("warn", "no English subtitles, the release claims them", [
      pass("payload", "one video file, 9.8 GB"),
      pass("resolution", "3840x1600 as claimed"),
      { name: "subtitles", level: "warn", reason: "no English subtitles, the release claims them" },
      { name: "hdr", level: "warn", reason: "claims HDR, no HDR metadata found" },
    ]),
  },
  {
    hash: "e7a50103", source: "sonarr", kind: "tv", seriesId: 2, episodeIds: [epOf(2, 1, 3)], title: "The Expanse",
    release: "The.Expanse.S01E03.720p.HDTV.x264-KILLERS", added: ago(60 * 48), state: "done", dismissed: true,
    verdict: verdict("fail", "claims 1080p, the file is 1280x720", [{ name: "resolution", level: "fail", reason: "claims 1080p, the file is 1280x720" }]),
  },
  {
    hash: "d00e0011", source: "radarr", kind: "movie", movieId: 11, title: "Dune: Part Two",
    release: "Dune.Part.Two.2024.2160p.WEB-DL.DDP5.1.Atmos.DV.HDR.H.265-FLUX", added: ago(60 * 6), state: "done", rejected: true,
    verdict: verdict("fail", "an executable is in the download", [{ name: "payload", level: "fail", reason: "an executable is in the download: Dune.Part.Two.2024.exe" }]),
    regrab: { at: ago(60 * 5), auto: true, message: "", error: "no release left that passes your rules" },
  },
];
const movieCheck = verifyRecs.find((r) => r.movieId === 13);
const checkedMovie = movieDetails.find((m) => m.id === movieCheck.movieId);
const verifyRecord = (r) => {
  if (settings.settings.import.mode !== "native") return r;
  if (r === movieCheck) return { ...r, source: "roarr", movieId: undefined, tmdbId: checkedMovie.tmdbId };
  if (r.hash === "f00d0021") {
    const skip = verdict("skip", "Could not check the video stream. Retrying automatically.", [
      { name: "streams", level: "skip", reason: "ffprobe could not start" },
    ]);
    return { ...r, source: "roarr", seriesId: undefined, tvdbId: 70003, verdict: r.verdict ?? skip,
      fileVerdicts: r.verdict ? undefined : { "Sousou no Frieren - S01E21.mkv": skip } };
  }
  return r;
};
const findRec = (h) => verifyRecs.find((r) => r.hash === h.toLowerCase());

// The activity, verify, status and requests feeds, sent whole on connect and on every change.
const activityMessage = () => ({ type: "activity", items: activity.items, errors: activity.errors });
const verifyMessage = () => ({
  type: "verify",
  enabled: settings.settings.verify.enabled ?? true,
  items: verifyRecs.map(verifyRecord),
});
const standaloneMode = () => settings.settings.import.mode === "native" && !!settings.settings.import.standalone;
const appStatus = () => ({ version: "mock", importMode: settings.settings.import.mode, standalone: standaloneMode(), library: keepers(), seerrAutoFetch: settings.settings.behaviour.seerrAutoFetch || standaloneMode(), languages: LANGUAGES });
const statusMessage = () => ({ type: "status", ...appStatus() });
const seerrConfigured = () => !!settings.settings.seerr?.url?.trim();
const requests = withRequests ? [
  { id: 1, status: "pending", kind: "movie", title: "Dune", year: 2021, tmdbId: 438631, requestedBy: "Sam", createdAt: ago(25), available: "pending", inLibrary: false },
] : [];
const requestsMessage = () => ({ type: "requests", pending: seerrConfigured() ? requests.filter(r => r.status === "pending").length : null });
const publishFeed = (message) => {
  for (const socket of liveSockets) wsSend(socket, message);
};

// ---- Video conversion -------------------------------------------------------

const encoders = { software: "libsvtav1", auto: "av1_nvenc", hevc: "hevc_vaapi", h264: "h264_vaapi" };
let t0 = Date.now();
let heldAt;
let transcodePaused = false;
const epPath = (showId, season, n) => series.find((x) => x.id === showId).seasons[season - 1].episodes[n - 1].file.path;
const transcodeJobs = [
  { id: "t1", path: epPath(1, 1, 3), title: "Severance S01E03", kind: "tv", titleId: 1, state: "running", percent: 0, speed: "1.8x", srcBytes: 1.36e9, crf: 30, encoder: "libsvtav1", queuedAt: ago(14), startedAt: ago(9) },
  { id: "t2", path: epPath(1, 1, 4), title: "Severance S01E04", kind: "tv", titleId: 1, state: "queued", percent: 0, queuedAt: ago(14) },
  { id: "t3", path: movieDetails[2].file.path, title: "Blade Runner 2049", kind: "movie", titleId: 13, state: "queued", percent: 0, queuedAt: ago(10) },
  { id: "t4", path: epPath(2, 1, 1), title: "The Expanse S01E01", kind: "tv", titleId: 2, state: "done", percent: 100, srcBytes: 1.32e9, outBytes: 0.61e9, savedBytes: 0.71e9, crf: 30, encoder: "libsvtav1", queuedAt: ago(200), finishedAt: ago(150) },
  { id: "t5", path: epPath(2, 1, 2), title: "The Expanse S01E02", kind: "tv", titleId: 2, state: "skipped", percent: 100, srcBytes: 1.34e9, message: "saved 6%, less than 15%", queuedAt: ago(200), finishedAt: ago(120) },
  { id: "t6", path: epPath(5, 1, 1), title: "Slow Horses S01E01", kind: "tv", titleId: 5, state: "failed", percent: 41, message: "ffmpeg exited 1: Invalid data found when processing input", queuedAt: ago(300), finishedAt: ago(280) },
];
function removedSource(file) {
  const job = transcodeJobs.find((j) => j.path === file?.path && !j.finishedAt);
  if (job) Object.assign(job, { state: "skipped", sourceRemoved: true, percent: 0, finishedAt: ago(0), message: "Source file was removed" });
}

function transcodeStatus(summary) {
  const { mode, enabled, concurrency, schedule } = settings.settings.transcode;
  const hardware = mode !== "software";
  const encoder = hardware && !enabled ? undefined : encoders[mode];
  const playbackHold = hardware && enabled && process.env.MOCK_PLAYBACK === "1" ? "Waiting for Jellyfin playback to finish" : undefined;
  const outsideSchedule = !!schedule?.length && process.env.MOCK_OUTSIDE_SCHEDULE === "1";
  const held = transcodePaused || !!playbackHold || outsideSchedule;
  const now = Date.now();
  if (held) heldAt ??= now;
  else if (heldAt) {
    t0 += now - heldAt;
    heldAt = undefined;
  }
  const percent = Math.min(99, (((heldAt ?? now) - t0) / 1000) % 100);
  const jobs = transcodeJobs.map((j) => {
    if (j.state !== "running") return j;
    if (!enabled) return { ...j, state: "queued", encoder: undefined, speed: undefined, crf: undefined };
    return { ...j, percent, paused: held, encoder, crf: hardware ? undefined : j.crf, predictedSavings: hardware ? 52.4 : undefined };
  });
  const counts = { queued: 0, running: 0, done: 0, skipped: 0, failed: 0 };
  for (const j of jobs) counts[j.state]++;
  const pending = jobs.filter((j) => j.state === "running" || j.state === "queued");
  const finished = jobs.filter((j) => j.finishedAt).sort((a, b) => b.finishedAt.localeCompare(a.finishedAt));
  const scheduled = (schedule ?? []).length > 0;
  const nextChange = scheduled ? new Date(Math.ceil(Date.now() / 3.6e6) * 3.6e6 + 2 * 3.6e6).toISOString() : undefined;
  return {
    enabled,
    mode,
    available: !!encoder,
    encoder,
    concurrency: hardware ? 1 : concurrency,
    paused: transcodePaused,
    playbackHold,
    held,
    outsideSchedule,
    scheduled,
    nextChange,
    nextChangeOffset: scheduled ? 3600 : 0,
    zone: "CET",
    zoneOffset: 3600,
    counts,
    bytesSaved: 0.71e9 + 41.2e9,
    jobs: summary ? pending.slice(0, 20) : pending.concat(finished),
  };
}

// ---- Native import --------------------------------------------------------------

function importsStatus(query) {
  const im = settings.settings.import;
  const status = {
    mode: im.mode || "arr", tvRoot: im.tvRoot || "", movieRoot: im.movieRoot || "", transfer: im.transfer || "hardlink", pathMap: im.pathMap || "", category: im.category || "roarr",
    jobs: [
      { hash: "aa01", release: "Severance.S02E07.1080p.ATVP.WEB-DL.DDP5.1.Atmos.H.264-FLUX", kind: "tv", titleKey: "tv:tvdb:70001", titleName: "Severance", href: "/tv/1", created: ago(20), state: "downloading", progress: 0.62, size: 2.9e9, files: [] },
      { hash: "aa02", release: "Pluribus.S01E04.1080p.WEB.H264-SYNCOPY", kind: "tv", titleKey: "tv:tvdb:70004", titleName: "Pluribus", href: "/tv/4", created: ago(200), state: "done", progress: 1, size: 1.2e9, files: [] },
      { hash: "aa03", release: "Perfect.Days.2023.1080p.BluRay.x264-GROUP", kind: "movie", titleKey: "movie:tmdb:976893", titleName: "Perfect Days", created: ago(400), state: "failed", message: "no file matches the movie: 3 samples skipped", progress: 1, size: 8e9, files: [] },
    ],
    files: [{ titleKey: "tv:tvdb:70004", path: "/media/tv/Pluribus/Season 01/Pluribus - S01E04.mkv", size: 1.2e9, importedAt: ago(190) }],
    takeover: { ...takeover },
    blocklist,
    standalone: standaloneMode(),
    missingSearchHours: im.missingSearchHours ?? 24,
  };
  if (query.get("summary") === "1") {
    const { mode, standalone, takeover, blocklist, files, jobs } = status;
    return {
      mode, standalone, takeover, blocklist, fileCount: files.length,
      jobs: jobs.slice(0, 12).map(({ hash, release, titleName, state, message, progress }) => ({ hash, release, titleName, state, message, progress })),
    };
  }
  const title = query.get("title");
  if (title) status.files = status.files.filter((f) => f.titleKey === title);
  return status;
}

// Who keeps each kind: roarr in native mode when it runs standalone or has no URL for that app.
function keepers() {
  const c = settings.settings;
  const native = c.import.mode === "native";
  return { tv: native && (c.import.standalone || !c.sonarr.url) ? "roarr" : "sonarr", movie: native && (c.import.standalone || !c.radarr.url) ? "roarr" : "radarr" };
}

const blocklist = [
  { id: "b1", release: "Perfect.Days.2023.1080p.BluRay.x264-GROUP", hash: "aa03", indexer: "AlphaRatio", kind: "movie", titleKey: "movie:tmdb:976893", title: "Perfect Days", reason: "no file matches the movie: 3 samples skipped", at: ago(400) },
  { id: "b2", release: "Slow.Horses.S04.1080p.ATVP.WEB-DL.DDP5.1.H.264-NTb", hash: "5104e504", indexer: "TorrentLeech", kind: "tv", titleKey: "tv:tvdb:70005", title: "Slow Horses", reason: "removed and blocklisted from Activity", at: ago(60 * 30) },
];

const takeover = { running: false, shows: 0, movies: 0, files: 0 };
function takeoverPlan() {
  const standalone = standaloneMode();
  return {
    standalone,
    ...(standalone ? {} : { sonarr: { titles: 3, roots: [{ path: "/tv", local: "/media/tv", ok: true }] }, radarr: { titles: 4, roots: [{ path: "/movies", local: "/media/movies", ok: true }] } }),
    checks: [
      { id: "library", ok: true, need: true, label: "roarr can use library.json" },
      { id: "qbit", ok: true, need: true, label: "qBittorrent is connected" },
      { id: "sonarr", ok: true, need: true, label: "roarr can read the Sonarr library" },
      { id: "radarr", ok: true, need: true, label: "roarr can read the Radarr library" },
      { id: "roots", ok: true, need: true, label: "roarr can write to both library folders" },
      { id: "seerr", ok: true, need: true, label: "Seerr is connected" },
    ],
    ready: !standalone && !takeover.running,
    state: { ...takeover },
  };
}
function startTakeover() {
  const steps = [["Reading Sonarr", 3, 0, 0], ["Reading Radarr", 3, 4, 0], ["Importing files", 3, 4, 27]];
  Object.assign(takeover, { running: true, started: ago(0), finished: undefined, error: undefined, skipped: undefined, step: steps[0][0], shows: 0, movies: 0, files: 0 });
  steps.forEach(([step, shows, movies, files], i) => setTimeout(() => Object.assign(takeover, { step, shows, movies, files }), 1000 * (i + 1)));
  setTimeout(() => {
    Object.assign(takeover, { running: false, finished: ago(0), step: "Done", skipped: ["Unknown Show (no TVDB id)"] });
    Object.assign(settings.settings.import, { mode: "native", standalone: true });
    publishFeed(statusMessage());
  }, 4000);
}

async function readBody(req) {
  const body = await text(req);
  if (!body) return {};
  const value = JSON.parse(body);
  if (!value || typeof value !== "object" || Array.isArray(value)) throw new SyntaxError("expected a JSON object");
  return value;
}

const indexers = ["AlphaRatio", "1337x", "YGG", "TorrentLeech"].map((name, i) => ({ id: i + 1, name, queries: 1 }));

function parseInfo(t, title, seasons = [], episodes = []) {
  const res = /2160p/.test(t) ? 2160 : /1080p/.test(t) ? 1080 : /720p/.test(t) ? 720 : 0;
  const source = /REMUX/i.test(t) ? "Remux" : /WEB-DL/i.test(t) ? "WEB-DL" : /WEB/i.test(t) ? "WEB" : /HDTV/i.test(t) ? "HDTV" : /HDCAM/i.test(t) ? "CAM" : "";
  const codec = /x265|H\.265|HEVC/i.test(t) ? "x265" : /AV1/i.test(t) ? "av1" : /x264|H\.264|h264/i.test(t) ? "x264" : "";
  const hdr = /\bDV\b/.test(t) ? "DV" : /HDR10/.test(t) ? "HDR10" : /HDR/.test(t) ? "HDR" : "";
  const audio = /Atmos/i.test(t) ? "Atmos" : /TrueHD/i.test(t) ? "TrueHD" : /DDP/i.test(t) ? "DDP" : /Opus/i.test(t) ? "Opus" : /AAC/i.test(t) ? "AAC" : "";
  const channels = t.match(/(?<!\d)[1-9]\.[01](?!\d)/)?.[0];
  const languages = [];
  if (/FRENCH|VFF/.test(t)) languages.push("French");
  if (/GERMAN/.test(t)) languages.push("German");
  const multi = t.includes(".MULTi.");
  const subtitles = [];
  if (/VOSTFR/.test(t)) subtitles.push("French");
  if (/ENGSUB/.test(t)) subtitles.push("English");
  if (/KORSUB/.test(t)) subtitles.push("Korean");
  if (/Multi-Subs/i.test(t)) subtitles.push("Multi");
  const group = (t.match(/-([A-Za-z0-9]+)$/) || [])[1];
  return { title, seasons, episodes, fullSeason: !!seasons.length && !episodes.length, resolution: res, source, codec, hdr, audio, channels, tenBit: /10bit/.test(t), group, languages, multi, dualAudio: t.includes(".DL."), subtitles, subbed: subtitles.length > 0, hardSubbed: /-HC\b|KORSUB/.test(t), remux: /REMUX/i.test(t) };
}

function torrentRelease(title, size, seeders, ageHours, indexer, info) {
  return {
    title, size, seeders, ageHours, indexer, info,
    indexerId: indexers.find((x) => x.name === indexer).id,
    indexers: [indexer],
    protocol: "torrent",
    downloadUrl: "https://example.invalid/download",
    match: true,
  };
}

function releasesFor(s, ids = [], seasonNumbers = []) {
  const all = s.seasons.flatMap((x) => x.episodes);
  const selected = all.filter((e) => ids.includes(e.id));
  if (!ids.length && !seasonNumbers.length) {
    selected.push(all.find((e) => e.aired && !e.hasFile && !e.queued) ?? all.find((e) => e.queued) ?? all[0]);
  }
  const singles = selected.map((e) => [e]);
  const seasons = s.seasons.filter((x) => seasonNumbers.includes(x.number) || selected.some((e) => e.season === x.number)).map((x) => x.episodes);
  const complete = [all];
  const base = s.title.replace(/\s+/g, ".");
  // The same language and subtitle variants for each show.
  const list = [
    [singles, "1080p.ATVP.WEB-DL.DDP5.1.Atmos.H.264-FLUX", 2.9e9, 412, 20, "AlphaRatio"],
    [singles, "2160p.ATVP.WEB-DL.DV.HDR10.DDP5.1.Atmos.H.265-FLUX", 6.1e9, 188, 20, "AlphaRatio"],
    [singles, "720p.WEB.h264-ETHEL", 0.9e9, 940, 21, "1337x"],
    [singles, "MULTi.VFF.1080p.WEB.H264-FW", 2.2e9, 61, 18, "YGG"],
    [singles, "FRENCH.1080p.WEB.H264-FW", 2.1e9, 44, 18, "YGG"],
    [singles, "VOSTFR.1080p.WEB.H264-FW", 2.0e9, 30, 18, "YGG"],
    [singles, "GERMAN.DL.1080p.WEB.x264-WvF", 2.4e9, 25, 16, "TorrentLeech"],
    [singles, "1080p.WEB.H264.ENGSUB.KORSUB-HC", 1.8e9, 12, 10, "1337x"],
    [seasons, "1080p.ATVP.WEB-DL.DDP5.1.Atmos.H.264-FLUX", 28e9, 120, 3, "AlphaRatio"],
    [seasons, "2160p.ATVP.WEB-DL.DV.HDR.DDP5.1.Atmos.H.265-FLUX", 58e9, 55, 3, "TorrentLeech"],
    [complete, "COMPLETE.1080p.WEB-DL.x265.10bit.Multi-Subs-QxR", 24e9, 212, 1, "1337x"],
    [singles, "1080p.HDTV.x264-SYNCOPY", 1.4e9, 3, 22, "1337x"],
    [singles, "2160p.WEB-DL.REMUX.TrueHD.Atmos.7.1-NOGRP", 19e9, 9, 19, "TorrentLeech"],
    [singles, "HDCAM.x264-BAD", 0.7e9, 2, 24, "1337x"],
    [singles, "1080p.WEB.AV1.Opus-SAMPA", 0.8e9, 77, 14, "1337x"],
  ];
  return list.flatMap(([targets, suffix, size, seeders, ageH, indexer], i) => targets.map((covered) => {
    const seasons = [...new Set(covered.map((e) => e.season))];
    const episodes = targets === singles ? [covered[0].number] : [];
    let code = `S${pad(seasons[0])}`;
    if (episodes.length) code += `E${pad(episodes[0])}`;
    if (seasons.length > 1) code += `-S${pad(seasons.at(-1))}`;
    const title = `${base}.${code}.${suffix}`;
    const key = `r${s.tvdbId}-${code}-${i}`;
    const info = parseInfo(title, s.title, seasons, episodes);
    let score = 0;
    const reasons = [];
    const notes = [];
    if (info.resolution === 1080) (score += 40), notes.push("+40 1080p");
    else if (info.resolution === 2160) (score += 28), notes.push("+28 2160p");
    else if (info.resolution === 720) (score += 16), notes.push("+16 720p");
    if (info.source === "WEB-DL") (score += 17), notes.push("+17 WEB-DL");
    else if (info.source === "WEB") (score += 15), notes.push("+15 WEB");
    else if (info.source === "HDTV") (score += 6), notes.push("+6 HDTV");
    if (info.codec === "x265") (score += 8), notes.push("+8 x265");
    if (info.codec === "av1") (score += 12), notes.push("+12 av1");
    const seedPts = Math.min(20, (20 * Math.log2(1 + seeders)) / Math.log2(201));
    score += seedPts;
    notes.push(`+${seedPts.toFixed(0)} seeders`);
    if (info.hardSubbed) (score -= 20), notes.push("-20 hardsubs");
    if (info.source === "CAM") reasons.push("cam/telesync");
    if (info.source === "Remux") reasons.push("remux");
    if (info.languages.length && !info.multi) reasons.push(info.languages.join("/") + " audio");
    const kind = info.seasons.length > 1 ? "multi-season" : info.fullSeason ? "season" : "episode";
    return {
      key,
      ...torrentRelease(title, size, seeders, ageH, indexer, info),
      leechers: Math.round(seeders / 7),
      publishDate: new Date(Date.now() - ageH * 3600e3).toISOString(),
      guid: `guid-${key}`,
      infoUrl: "https://example.invalid/" + key,
      kind,
      covers: covered.map((e) => e.id),
      score: Math.round(score * 10) / 10,
      rejected: reasons.length > 0,
      mergeRank: reasons.length ? 0 : 2,
      reasons: reasons.length ? reasons : undefined,
      notes,
    };
  }));
}

function movieReleases(m) {
  const base = m.title.replace(/[:']/g, "").replace(/\s+/g, ".");
  const list = [
    [`${base}.${m.year}.1080p.WEB-DL.DDP5.1.H.264-NTb`, 6.2e9, 300, 400, "AlphaRatio", 82],
    [`${base}.${m.year}.2160p.UHD.BluRay.x265.HDR.DTS-HD.MA.5.1-SWTYBLZ`, 22e9, 90, 380, "TorrentLeech", 70],
    [`${base}.${m.year}.FRENCH.1080p.BluRay.x264-LOST`, 7e9, 40, 300, "YGG", 0],
    [`${base}.${m.year}.1080p.BluRay.x264.MULTi.VFF.ENGLISH-FW`, 8e9, 60, 290, "YGG", 75],
    [`${base}.${m.year}.720p.WEBRip.x264.AAC-YTS.MX`, 1.1e9, 1200, 500, "1337x", 55],
  ];
  return list.map(([title, size, seeders, ageH, indexer, score], i) => {
    const info = parseInfo(title, m.title);
    info.year = m.year;
    return {
      key: `m${m.tmdbId}-${i}`,
      ...torrentRelease(title, size, seeders, ageH, indexer, info),
      leechers: 3,
      publishDate: new Date().toISOString(),
      guid: `mg-${m.tmdbId}-${i}`,
      kind: "movie",
      movieTmdb: m.tmdbId,
      score,
      rejected: score === 0,
      mergeRank: score === 0 ? 0 : 2,
      reasons: score === 0 ? ["French audio"] : undefined,
      notes: ["+40 1080p", "+17 WEB-DL"],
    };
  });
}

const json = (res, body, status = 200) => {
  res.writeHead(status, { "Content-Type": "application/json" });
  res.end(JSON.stringify(body));
};
const notFound = (res, what) => json(res, { error: what }, 404);
const ints = (v) => (v ?? "").split(",").map(Number).filter(Boolean);

// What Get does on the server: the best release that passes the rules, as an app.AutoResult.
function autoResult(body) {
  const movie = body.kind === "movie";
  let targets = movie ? Array.from(new Set(body.movies), movieByTmdb) : [showFor(body.seriesId, body.tvdbId)];
  if (targets.some((t) => !t)) return null;
  let wanted = [];
  if (movie) {
    targets = targets.filter((m) => !m.queued && (!m.hasFile || body.upgrade));
  } else {
    const episodes = targets[0].seasons.flatMap((s) => s.episodes);
    wanted = episodes.filter((e) => {
      if (e.queued || (body.missingOnly && !e.monitored)) return false;
      if (body.episodeIds?.length) {
        if (!body.episodeIds.includes(e.id)) return false;
        if (!body.missingOnly) return true;
      } else if ((!body.missingOnly && !e.season) || (body.seasons?.length && !body.seasons.includes(e.season))) return false;
      return e.aired && !e.hasFile;
    });
  }
  const ids = movie ? targets.map((m) => m.tmdbId) : wanted.map((e) => e.id);
  if (!ids.length) return { grabs: [], waitedMs: 0, message: "Nothing is missing." };
  if (SEARCH_ERROR) return { grabs: [], missing: ids, indexerErrors: 1, waitedMs: 900, message: "No automatic pick. 1 indexer reported an error." };
  const grabs = targets.map((t) => {
    const releases = movie ? movieReleases(t) : releasesFor(t, [wanted[0].id]);
    const best = releases.filter((r) => !r.rejected && wanted.every((e) => r.covers.includes(e.id)))
      .sort((a, b) => (a.covers?.length ?? 0) - (b.covers?.length ?? 0) || b.score - a.score)[0];
    const fills = movie ? 1 : wanted.length;
    return { release: best.title, fills, result: { ok: true, via: movie ? "radarr" : "sonarr", message: "mock: grabbed", [movie ? "movieId" : "seriesId"]: t.id || undefined } };
  });
  return { grabs, waitedMs: 900, message: `Grabbed ${grabs.length} release(s) in ${grabs.length} attempt(s).` };
}

// MOCK_LATENCY=300 makes every answer wait like a real Sonarr does, to test
// how the UI feels on a slow network. MOCK_SEARCH_ERROR="indexers down" ends
// every search with that error after the first indexer answered.
const LATENCY = +(process.env.MOCK_LATENCY || 0);
const SEARCH_ERROR = process.env.MOCK_SEARCH_ERROR;

export const timing = { auto: () => delay(900), verifyMs: 900, indexerMs: 250 };

export const server = createServer(async (req, res) => {
  if (LATENCY) await delay(LATENCY);
  try {
    await handle(req, res);
  } catch (error) {
    if (res.destroyed) return;
    if (!(error instanceof SyntaxError)) throw error;
    json(res, { error: error.message }, 400);
  }
});
server.on("upgrade", (req, socket) => {
  const u = new URL(req.url, "http://x");
  const key = req.headers["sec-websocket-key"];
  if (u.pathname !== "/api/live" || !key || req.headers.upgrade?.toLowerCase() !== "websocket") return socket.destroy();
  const accept = createHash("sha1").update(key + WS_GUID).digest("base64");
  socket.write(`HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ${accept}\r\n\r\n`);
  liveSockets.add(socket);
  socket.streamLibrary = u.searchParams.get("stream") === "1";
  socket.on("end", () => socket.destroy());
  const forget = () => liveSockets.delete(socket);
  socket.on("close", forget);
  socket.on("error", forget);
  if (socket.streamLibrary) wsSend(socket, statusMessage());
  const since = u.searchParams.get("since");
  if (socket.streamLibrary && !since && u.searchParams.get("preview") === "1") {
    const items = library.items.filter((item) => item.kind === "tv").slice(0, 4);
    if (items.length) wsSend(socket, { type: "preview", items });
  }
  if (since && since === etag) wsSend(socket, { type: "current", etag });
  else if (since && since === lastPatch?.from) wsSend(socket, lastPatch);
  else wsSend(socket, { type: "snapshot", etag, items: library.items, errors: library.errors });
  wsSend(socket, activityMessage());
  wsSend(socket, verifyMessage());
  if (!socket.streamLibrary) wsSend(socket, statusMessage());
  wsSend(socket, requestsMessage());
});
if (import.meta.url === pathToFileURL(process.argv[1]).href) {
  server.listen(PORT, () => console.log(`mock roarr API on http://localhost:${PORT}`));
}

const LANGUAGES = ["Arabic", "Chinese", "Czech", "Danish", "Dutch", "English", "Finnish", "French", "German", "Greek", "Hebrew", "Hindi", "Hungarian", "Italian", "Japanese", "Korean", "Norwegian", "Polish", "Portuguese", "Russian", "Spanish", "Swedish", "Tamil", "Telugu", "Turkish", "Ukrainian"];
// Languages picked per title, "tv:<tvdb>" / "movie:<tmdb>" -> { audio, subtitles }, as in languages.json.
const titleLanguages = new Map();
const languagesOf = (kind, id) => {
  const pick = titleLanguages.get(`${kind}:${id}`) ?? {};
  const p = settings.settings.prefs;
  return {
    audioLanguages: pick.audio ?? p.languages,
    customAudio: pick.audio != null || undefined,
    subtitleLanguages: pick.subtitles ?? p.subtitleLanguages,
    customSubtitles: pick.subtitles != null || undefined,
  };
};
function titleDetail(kind, d) {
  const detail = { ...d, ...languagesOf(kind, kind === "tv" ? d.tvdbId : d.tmdbId) };
  if (d === checkedMovie && d.file && settings.settings.import.mode === "native") {
    detail.file = { ...d.file, downloadId: movieCheck.hash };
  }
  return detail;
}

// The routes of internal/server/server.go that the UI calls. Anything else is a 404.
async function handle(req, res) {
  const u = new URL(req.url, "http://x");
  const p = u.pathname;
  const route = `${req.method} ${p}`;
  let m;
  if (route === "GET /api/me") return json(res, { authMode: "none", authenticated: true, version: "mock" });
  if (route === "POST /api/login" || route === "POST /api/logout") return json(res, { ok: true });
  if (route === "POST /api/library/refresh") return nudgeLibrary(res, u.searchParams.get("wait") === "1");
  if (route === "POST /api/activity/refresh") {
    publishFeed(activityMessage());
    return json(res, { ok: true });
  }
  if ((m = route.match(/^DELETE \/api\/activity\/([^/]+)$/))) {
    const i = activity.items.findIndex((a) => a.id === decodeURIComponent(m[1]));
    if (i < 0) return notFound(res, "not in the queue");
    const [removed] = activity.items.splice(i, 1);
    const movie = movieDetails.find((m) => removed.href === `/movie/${m.id}`);
    if (movie?.queued) {
      const item = library.items.find((x) => x.key === movie.key);
      item.queued = movie.queued = false;
      publish({ upsert: [item] });
    }
    const show = series.find((s) => removed.href === `/tv/${s.id}`);
    if (show) {
      for (const e of show.seasons.flatMap((s) => s.episodes)) {
        if (removed.episodeIds?.includes(e.id)) e.queued = false;
      }
    }
    publishFeed(activityMessage());
    return json(res, { ok: true });
  }
  if (route === "PUT /api/settings") {
    const next = await readBody(req);
    if (next.authPassword === "••••••••") next.authPassword = settings.settings.authPassword;
    if (next.authMode === "password" && !next.authPassword)
      return json(res, { error: "set a password before switching to password sign-in" }, 400);
    if (next.authMode === "jellyfin" && !next.jellyfin?.url?.trim().replace(/\/+$/, ""))
      return json(res, { error: "set a Jellyfin address before switching to Jellyfin sign-in" }, 400);
    if (next.authMode && !["none", "password", "jellyfin"].includes(next.authMode))
      return json(res, { error: "choose password, Jellyfin or no sign-in" }, 400);
    next.prowlarr = settings.settings.prowlarr;
    const mode = next.transcode?.mode || settings.settings.transcode.mode;
    if (!Object.hasOwn(encoders, mode))
      return json(res, { error: "choose a conversion mode of software, auto, hevc or h264" }, 400);
    next.transcode = { ...next.transcode, mode, nice: settings.settings.transcode.nice };
    next.import = { ...settings.settings.import, ...next.import };
    if (next.authPassword) next.authPassword = "••••••••";
    settings.settings = next;
    json(res, settings);
    publishFeed(verifyMessage());
    publishFeed(statusMessage());
    publishFeed(requestsMessage());
    return;
  }
  if (route === "GET /api/settings") return json(res, settings);
  if (route === "GET /api/verify") {
    const { enabled, items } = verifyMessage();
    return json(res, { enabled, items: u.searchParams.get("summary") === "1" ? [] : items, tools: { ffprobe: "/usr/bin/ffprobe", ffmpeg: "/usr/bin/ffmpeg" } });
  }
  if (route === "POST /api/verify/refresh") {
    publishFeed(verifyMessage());
    return json(res, { ok: true });
  }
  if ((m = route.match(/^(?:GET \/api\/verify\/([^/]+)|POST \/api\/verify\/([^/]+)\/(recheck|regrab|dismiss))$/))) {
    const r = findRec(m[1] ?? m[2]);
    if (!r) return notFound(res, "download not verified");
    if (!m[3]) return json(res, verifyRecord(r));
    if (m[3] === "recheck" && r.state === "pending") {
      if (verifyRecord(r).source !== "roarr") return json(res, { error: "the download is not ready to verify" }, 409);
      r.verdict = verdict("pass", "The file has a video stream.", [pass("streams", "H.264")]);
    }
    if (m[3] === "dismiss") {
      if (process.env.MOCK_DISMISS_ERROR) return json(res, { error: process.env.MOCK_DISMISS_ERROR }, 500);
      const rec = verifyRecord(r);
      const file = u.searchParams.get("file");
      if (rec.source === "roarr" && (file ? !rec.fileVerdicts?.[file] || rec.fileVerdicts[file].level === "skip" : rec.state === "pending"))
        return json(res, { error: "the download is not ready to verify" }, 409);
      r.dismissed = true;
      r.rejected = false;
      publishFeed(verifyMessage());
      return json(res, verifyRecord(r));
    }
    if (m[3] === "regrab") {
      r.rejected = true;
      r.dismissed = false;
      delete r.regrab;
      publishFeed(verifyMessage());
    }
    setTimeout(() => {
      if (m[3] === "recheck") {
        if (r.verdict) r.verdict.at = new Date().toISOString();
        r.state = "done";
        publishFeed(verifyMessage());
        return json(res, verifyRecord(r));
      }
      const result = r.kind === "tv"
        ? autoResult(r)
        : autoResult({ kind: "movie", movies: [movieDetails.find((x) => x.id === r.movieId)?.tmdbId], upgrade: true });
      const at = new Date().toISOString();
      if (r.hash === "d00e0011" || !result) {
        r.regrab = { at, auto: false, message: "", error: result ? "no release left that passes your rules" : "title no longer in library" };
        publishFeed(verifyMessage());
        return json(res, { error: r.regrab.error }, 424);
      }
      r.regrab = { at, auto: false, message: result.message, result };
      publishFeed(verifyMessage());
      json(res, verifyRecord(r));
    }, timing.verifyMs);
    return;
  }
  if (route === "GET /api/transcode") {
    const kind = u.searchParams.get("kind");
    const id = u.searchParams.get("titleId");
    if (kind === null && id === null) return json(res, transcodeStatus(u.searchParams.get("summary") === "1"));
    const titleId = Number(id);
    if (!["tv", "movie"].includes(kind) || !/^\+?\d+$/.test(id) || titleId <= 0) {
      return json(res, { error: "valid kind and positive titleId required" }, 400);
    }
    const st = transcodeStatus();
    st.jobs = st.jobs.filter((j) => j.kind === kind && j.titleId === titleId && (j.state === "queued" || j.state === "running"));
    return json(res, st);
  }
  if (route === "POST /api/transcode/pause" || route === "POST /api/transcode/resume") {
    transcodePaused = p.endsWith("pause");
    return json(res, transcodeStatus(u.searchParams.get("summary") === "1"));
  }
  if (route === "GET /api/imports") return json(res, importsStatus(u.searchParams));
  if (route === "GET /api/blocklist") return json(res, { items: blocklist });
  if ((m = route.match(/^DELETE \/api\/blocklist\/([^/]+)$/))) {
    const i = blocklist.findIndex((b) => b.id === decodeURIComponent(m[1]));
    if (i < 0) return json(res, { error: "blocklist entry not found" }, 404);
    blocklist.splice(i, 1);
    return json(res, { ok: true });
  }
  if (route === "GET /api/takeover") return json(res, takeoverPlan());
  if (route === "POST /api/takeover") {
    const plan = takeoverPlan();
    if (!plan.ready) return json(res, { error: plan.standalone ? "roarr already runs the library" : "a takeover is already running", plan }, 409);
    startTakeover();
    return json(res, takeoverPlan(), 202);
  }
  const seerr = seerrConfigured();
  if (route === "GET /api/status") return json(res, { ...appStatus(), services: { prowlarr: { configured: true, ok: true, version: "2.0", ms: 12 }, sonarr: { configured: true, ok: true, version: "4.0", ms: 20 }, radarr: { configured: true, ok: true, version: "6.0", ms: 18 }, seerr: { configured: seerr, ok: seerr }, jellyfin: { configured: false, ok: false }, qbittorrent: { configured: true, ok: false, error: "connection refused" } } });
  if (route === "GET /api/requests") {
    const filter = u.searchParams.get("filter") || "all";
    const items = seerr ? requests.filter(r => filter === "all" || r.status === filter) : [];
    return json(res, { items, configured: seerr, autoFetch: appStatus().seerrAutoFetch });
  }
  if ((m = route.match(/^POST \/api\/requests\/(\d+)\/(approve|decline)$/))) {
    if (!seerr) return json(res, { error: "seerr is not configured" }, 424);
    const request = requests.find(r => r.id === +m[1]);
    if (!request) return notFound(res, "request not found");
    request.status = m[2] === "approve" ? "approved" : "declined";
    publishFeed(requestsMessage());
    return json(res, { ok: true });
  }
  if ((m = route.match(/^GET \/api\/profiles\/(tv|movie)$/)) && keepers()[m[1]] === "roarr") return json(res, { error: "roarr has no quality profiles" }, 424);
  if (/^GET \/api\/profiles\/(tv|movie)$/.test(route)) return json(res, { profiles: [{ id: 1, name: "HD-1080p" }, { id: 2, name: "Ultra-HD" }] });
  if (route === "GET /api/discover") {
    const show = showByTvdb(70001);
    return json(res, { results: [
      { kind: "movie", title: "Dune", year: 2021, tmdbId: 438631, inLibrary: false },
      { kind: "tv", title: show.title, year: show.year, tmdbId: 95396, tvdbId: show.tvdbId, inLibrary: show.inLibrary, libraryId: show.inLibrary ? show.id : undefined },
      { kind: "tv", title: "Andor", year: 2022, tmdbId: 83867, tvdbId: 393189, inLibrary: false },
    ] });
  }

  if ((m = route.match(/^GET \/api\/tv\/tvdb\/(\d+)$/))) {
    const d = showByTvdb(+m[1]);
    return d ? json(res, titleDetail("tv", d)) : json(res, { error: `sonarr found nothing for tvdb:${m[1]}` }, 500);
  }
  if ((m = route.match(/^GET \/api\/movie\/tmdb\/(\d+)$/))) {
    const d = movieByTmdb(+m[1]);
    return d ? json(res, titleDetail("movie", d)) : notFound(res, "movie not found");
  }
  if ((m = route.match(/^PUT \/api\/languages\/(tv|movie)\/(\d+)\/(audio|subtitles)$/))) {
    const key = `${m[1]}:${m[2]}`;
    const { languages } = await readBody(req);
    titleLanguages.set(key, { ...titleLanguages.get(key), [m[3]]: languages });
    return json(res, languagesOf(m[1], +m[2]));
  }
  // A title of the library, and the things done to it.
  if ((m = route.match(/^(GET|PATCH|DELETE|POST) \/api\/(tv|movie)\/(\d+)(\/episodes|\/file|\/command\/(?:refresh|search))?$/))) {
    const [, method, kind, id, sub] = m;
    const op = `${method} ${sub ?? ""}`;
    const body = op === "PATCH " || op === "POST /episodes" ? await readBody(req) : null;
    const d = (kind === "tv" ? series : movieDetails).find((x) => x.id === +id);
    const item = library.items.find((x) => x.key === d?.key);
    if (!item) return notFound(res, `${kind === "tv" ? "series" : "movie"} not found`);
    if (op === "GET ") return json(res, titleDetail(kind, d));
    const source = body?.source ?? u.searchParams.get("source");
    if (source && source !== d.source) return json(res, { error: "library server changed, reload the page and try again" }, 409);
    if (op === "DELETE ") {
      const deleteFiles = u.searchParams.get("deleteFiles") === "1";
      // Keep the catalog entry as an external preview, without local IDs or files.
      const key = kind === "tv" ? `tvdb:${d.tvdbId}` : `tmdb:${d.tmdbId}`;
      Object.assign(d, { key, source: undefined, id: 0, inLibrary: false, monitored: false, have: 0, sizeOnDisk: 0, path: undefined, qualityProfileId: undefined });
      if (kind === "tv") {
        d.synthetic = true;
        for (const season of d.seasons) {
          season.monitored = false;
          for (const e of season.episodes) {
            if (deleteFiles) removedSource(e.file);
            Object.assign(e, { id: -(e.season * 10000 + e.number), monitored: false, hasFile: false, file: undefined, queued: false });
          }
        }
      } else {
        if (deleteFiles) removedSource(d.file);
        Object.assign(d, { hasFile: false, file: undefined, queued: false });
      }
      library.items = library.items.filter((x) => x !== item);
      publish({ remove: [item.key] });
      return json(res, { ok: true });
    }
    if (op === "PATCH ") {
      const { monitored, qualityProfileId, season } = body;
      if (qualityProfileId) d.qualityProfileId = qualityProfileId;
      if (monitored !== undefined && season !== undefined) d.seasons.find((x) => x.number === season).monitored = monitored;
      else if (monitored !== undefined) {
        d.monitored = item.monitored = monitored;
        publish({ upsert: [item] });
      }
      return json(res, { ok: true });
    }
    if (method === "POST" && sub?.startsWith("/command/")) return json(res, { ok: true, message: sub.endsWith("refresh") ? "Refresh started." : "Search started." });
    if (op === "DELETE /file" && kind === "movie") {
      if (!d.hasFile) return notFound(res, "the movie has no file");
      item.hasFile = d.hasFile = false;
      removedSource(d.file);
      d.file = undefined;
      item.have = d.have = 0;
      item.sizeOnDisk = d.sizeOnDisk = 0;
      if (keepers().movie === "roarr" && !u.searchParams.has("keepMonitored")) d.monitored = item.monitored = false; // roarr stops monitoring what it deletes
      publish({ upsert: [item] });
      return json(res, { ok: true, message: "Deleted the file.", count: 1 });
    }
    if (op === "POST /episodes" && kind === "tv") {
      const { action, episodeIds = [], keepMonitored } = body;
      const all = d.seasons.flatMap((x) => x.episodes);
      let eps = all.filter((e) => episodeIds.includes(e.id));
      if (action === "delete") {
        eps = eps.filter((e) => e.hasFile);
        for (const e of eps) {
          removedSource(e.file);
          e.hasFile = false;
          e.file = undefined;
          if (keepers().tv === "roarr" && !keepMonitored) e.monitored = false;
        }
        item.have = d.have = all.filter((e) => e.aired && e.hasFile).length;
        item.sizeOnDisk = d.sizeOnDisk = all.reduce((size, e) => size + (e.file?.size ?? 0), 0);
      } else if (action === "monitor" || action === "unmonitor") for (const e of eps) e.monitored = action === "monitor";
      else if (action !== "search") return json(res, { error: `unknown action "${action}"` }, 400);
      if (action !== "search") {
        item.total = d.total = episodeTotal(all);
        publish({ upsert: [item] });
      }
      return json(res, { ok: true, message: `mock: ${action} ${eps.length} episode(s)`, count: eps.length });
    }
  }

  if (route === "POST /api/grab") {
    const g = await readBody(req);
    const id = g.kind === "movie" ? g.movieId : g.seriesId;
    if (id && !library.items.some((x) => x.kind === g.kind && x.id === id)) return notFound(res, "title not found");
    if (g.release?.downloadUrl === "mock:unsaved") {
      const warning = "roarr could not save native.json and will retry. Restarting now could lose this job.";
      return json(res, { ok: true, via: "roarr", unconfirmed: true, warning, message: `Sent to qBittorrent. ${warning}` });
    }
    return json(
      res,
      g.release?.downloadUrl === "mock:unconfirmed" ? { ok: true, unconfirmed: true, message: "Could not check download history." } :
      g.release?.downloadUrl === "mock:dead" ? { ok: false, retryable: true, message: "The download link expired." } :
      { ok: true, via: g.kind === "movie" ? "radarr" : "sonarr", message: "mock: grabbed", seriesId: g.seriesId || undefined, movieId: g.movieId || undefined },
    );
  }
  if ((m = route.match(/^POST \/api\/activity\/([^/]+)\/replace$/))) {
    const item = activity.items.find((a) => a.downloadId === m[1] && a.source === "roarr");
    if (!item) return notFound(res, "not in the queue");
    const result = autoResult({ kind: "tv", seriesId: +item.href.split("/").pop(), episodeIds: item.episodeIds });
    return result ? json(res, result) : notFound(res, "title not found");
  }
  if (route === "POST /api/auto") {
    const body = await readBody(req);
    await timing.auto();
    const r = autoResult(body);
    return r ? json(res, r) : notFound(res, "title not found");
  }
  if (route === "GET /api/search") {
    // The stream opens at once; a failed lookup arrives on it as an error event.
    res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache", Connection: "keep-alive" });
    const send = (o) => res.write(`data: ${JSON.stringify(o)}\n\n`);
    const fail = (error) => {
      send({ type: "error", error });
      res.end();
    };
    const q = u.searchParams;
    let all;
    if (q.get("kind") === "movie") {
      const ms = ints(q.get("tmdb")).map(movieByTmdb);
      if (!ms.length || ms.some((x) => !x)) return fail(ms.length ? "movie not found" : "tmdb ids required");
      all = ms.flatMap(movieReleases);
    } else {
      const s = showFor(+q.get("id"), +q.get("tvdb"));
      if (!s) return fail("series not found");
      const episodes = ints(q.get("episodes"));
      const seasons = (q.get("seasons") || "").split(",").filter(Boolean).map(Number);
      if (q.get("show") === "open" && !episodes.length && !seasons.includes(0)) {
        send({ type: "plan" });
        send({ type: "done" });
        return res.end();
      }
      if (q.get("show") === "1") {
        const aired = s.seasons.flatMap((season) => season.episodes.filter((e) => e.aired).map((e) => e.id));
        all = releasesFor(s, aired, seasons);
      } else {
        all = releasesFor(s, episodes, seasons);
        if (q.get("show") === "open") all = all.filter((r) => r.kind === "episode" || r.info.seasons.includes(0));
      }
    }
    send({ type: "plan", indexers });
    let failed = false;
    indexers.forEach(({ id, name }, i) => {
      setTimeout(() => {
        if (failed) return;
        send({ type: "batch", batch: { indexerId: id, indexer: name, label: "q", ms: 300 * (i + 1), cached: false }, releases: all.filter((r) => r.indexer === name) });
        if (SEARCH_ERROR && q.get("retry") !== "1") {
          failed = true;
          return fail(SEARCH_ERROR);
        }
        if (i === indexers.length - 1) {
          send({ type: "done", ms: 1200, total: all.length });
          res.end();
        }
      }, timing.indexerMs * (i + 1));
    });
    return;
  }
  notFound(res, `mock: no route ${route}`);
}
