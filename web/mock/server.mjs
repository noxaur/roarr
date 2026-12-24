// A stand-in for roarr's API so the UI can be developed and screenshotted
// without a *arr stack:  node mock/server.mjs  then  ROARR_API=http://localhost:3999 npm run dev
import { createHash } from "node:crypto";
import { createServer } from "node:http";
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
          ? { id: epId, path: `/tv/${s.title}/Season ${String(si + 1).padStart(2, "0")}/${s.title} - S${String(si + 1).padStart(2, "0")}E${String(n).padStart(2, "0")}.mkv`, size: 1.3e9 + n * 2e7, quality: "WEBDL-1080p", resolution: 1080, group: "NTb", codec: "x265", audio: "EAC3", languages: "English" }
          : undefined,
      };
    }),
  }));
  const all = seasons.flatMap((x) => x.episodes).filter((e) => e.aired);
  return {
    key: `tv:${s.id}`,
    kind: "tv",
    id: s.id,
    title: s.title,
    year: s.year,
    network: s.network,
    status: s.status,
    monitored: s.monitored !== false,
    anime: s.anime,
    have: all.filter((e) => e.hasFile).length,
    total: all.length,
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
const movieByTmdb = (tmdb) => [...movieDetails, ...lookupMovies].find((x) => x.tmdbId === tmdb);

// ---- Music: roarr's own library (app.ArtistDetail) ----------------------------
const cover = (rg) => `https://coverartarchive.org/release-group/${rg}/front-250`;
const album = (id, title, year, extra = {}) => ({ id, mbid: `rg-${id}`, title, year, type: "Album", studio: true, hasFile: false, ...extra });
const okc = "b1392450-e666-3926-a536-22c65f834433";
const artists = [
  {
    key: "music:4294967301", kind: "music", id: 4294967301, title: "Radiohead", year: 1985, mbid: "a74b1b7f-71a5-4011-9441-d0b5e4122711", monitored: true, have: 2, total: 4, sizeOnDisk: 1.1e9,
    poster: cover(okc), inLibrary: true, overview: "English rock band",
    albums: [
      album(11, "Pablo Honey", 1993, { hasFile: true, tracks: 12, size: 4.1e8, wanted: true }),
      album(12, "The Bends", 1995),
      album(13, "OK Computer", 1997, { hasFile: true, tracks: 12, size: 6.9e8, wanted: true, mbid: okc, cover: cover(okc) }),
      album(14, "Kid A", 2000, { wanted: true }),
      album(15, "I Might Be Wrong: Live Recordings", 2001, { type: "Live", studio: false }),
      album(16, "In Rainbows", 2007, { queued: true, wanted: true }),
      album(17, "A Moon Shaped Pool", 2016),
    ],
  },
];
const lookupArtists = [
  {
    key: "music:0", kind: "music", id: 0, title: "Portishead", year: 1991, mbid: "8f6bd1e4-fbe1-4f50-aa9b-94c450ec0f11", monitored: false, have: 0, total: 0, inLibrary: false, overview: "UK trip hop group",
    albums: [album(21, "Dummy", 1994), album(22, "Portishead", 1997), album(23, "Roseland NYC Live", 1998, { type: "Live", studio: false }), album(24, "Third", 2008)],
  },
];

// ---- Audiobooks: roarr's own library; an author's mbid is its name ----------
const book = (id, title, year, series, seq, extra = {}) => ({
  id, mbid: `B0${id}`, title, year, studio: true, hasFile: false, series: series ? [{ name: series, seq }] : undefined,
  narrators: ["Michael Kramer", "Kate Reading"], minutes: 1200 + id * 13, ...extra,
});
const authors = [
  {
    key: "audiobook:4294967400", kind: "audiobook", id: 4294967400, title: "Brandon Sanderson", mbid: "Brandon Sanderson", monitored: true, have: 2, total: 3, sizeOnDisk: 2.3e9, inLibrary: true,
    albums: [
      book(31, "The Hero of Ages", 2008, "The Mistborn Saga", "3", { hasFile: true, tracks: 1, size: 1.1e9, wanted: true }),
      book(32, "The Final Empire", 2008, "The Mistborn Saga", "1", { hasFile: true, tracks: 1, size: 1.2e9, wanted: true }),
      book(33, "The Well of Ascension", 2009, "The Mistborn Saga", "2", { wanted: true }),
      book(34, "The Way of Kings", 2010, "The Stormlight Archive", "1"),
      book(35, "Towers of Midnight", 2010, "The Wheel of Time", "13", { studio: false, narrators: ["Michael Kramer", "Kate Reading"] }),
      book(36, "Words of Radiance", 2014, "The Stormlight Archive", "2", { queued: true, wanted: true }),
      book(37, "Tress of the Emerald Sea", 2023, "", "", { narrators: ["Michael Kramer"] }),
    ],
  },
];
const lookupAuthors = [
  {
    key: "audiobook:0", kind: "audiobook", id: 0, title: "Andy Weir", mbid: "Andy Weir", monitored: false, have: 0, total: 0, inLibrary: false,
    albums: [book(41, "The Martian", 2014, "", "", { narrators: ["R.C. Bray"] }), book(42, "Artemis", 2017, "", "", { narrators: ["Rosario Dawson"] }), book(43, "Project Hail Mary", 2021, "", "", { narrators: ["Ray Porter"] })],
  },
];
const creators = (kind) => (kind === "audiobook" ? [authors, lookupAuthors] : [artists, lookupArtists]);
const creatorByMbid = (kind, mbid) => creators(kind).flat().find((a) => a.mbid === mbid);
const creatorById = (kind, id) => creators(kind)[0].find((a) => a.id === id);
const worksReleases = (kind, a) => (kind === "audiobook" ? bookReleases(a) : musicReleases(a));

function bookReleases(a) {
  const own = a.albums.filter((x) => x.studio);
  const rows = [
    ...a.albums.slice(0, 5).flatMap((x, i) => [
      [`${a.title} - ${x.title} (${x.year}) [M4B]`, 9e8, 30 + i * 9, { format: "M4B" }, [x.id], 50],
      [`${x.title} by ${a.title} [ENG / MP3 64kbps]`, 7e8, 80, { format: "MP3", bitrate: 64 }, [x.id], 41],
    ]),
    ...(own.length > 2 ? [[`${a.title} - ${own[0].series?.[0]?.name ?? "Collection"} 1-3 [M4B]`, 3.1e9, 22, { format: "M4B" }, own.slice(0, 3).map((x) => x.id), 47]] : []),
    [`${a.title} - ${a.albums[0].title} (Abridged) [MP3]`, 2e8, 15, { format: "MP3", abridged: true }, [a.albums[0].id], 0],
  ];
  const names = ["MyAnonamouse", "AudioBookBay", "1337x", "TorrentLeech"];
  return rows.map(([title, size, seeders, b, covers, score], i) => ({
    key: `bk-${a.mbid}-${i}`, title, indexer: names[i % 4], indexerId: 1 + (i % 4), indexers: [names[i % 4]], size, seeders, leechers: 2, ageHours: 80 + i * 40,
    publishDate: new Date().toISOString(), protocol: "torrent", guid: `bk-${i}`, info: { title: a.title }, book: b,
    kind: covers.length > 1 ? "series" : "book", covers, match: true, score, rejected: score === 0,
    reasons: score === 0 ? ["abridged"] : undefined, notes: [`+${Math.round(score * 0.6)} ${b.format}${b.bitrate ? ` ${b.bitrate}k` : ""}`],
  }));
}

function musicReleases(a) {
  const studio = a.albums.filter((x) => x.studio).map((x) => x.id);
  const first = a.albums[0];
  const rows = [
    ...a.albums.slice(0, 4).flatMap((x, i) => [
      [`${a.title} - ${x.title} (${x.year}) [FLAC]`, 3.6e8, 40 + i * 7, { format: "FLAC", source: "CD" }, [x.id], 52],
      [`${a.title} - ${x.title} (${x.year}) [MP3 320]`, 1.2e8, 120, { format: "MP3", bitrate: "320", source: "WEB" }, [x.id], 37],
    ]),
    [`${a.title} - Discography (${first.year}-${a.albums[a.albums.length - 1].year}) [FLAC]`, 4.2e9, 25, { format: "FLAC", discography: true }, studio, 46],
    [`${a.title} - ${first.title} (${first.year}) [FLAC 24-96]`, 1.1e9, 9, { format: "FLAC", hiRes: true, source: "Vinyl" }, [first.id], 44],
    [`${a.title} Tribute Band - Covers [MP3 V0]`, 9e7, 3, { format: "MP3", bitrate: "V0" }, [], 0],
  ];
  const names = ["AlphaRatio", "1337x", "YGG", "TorrentLeech"];
  return rows.map(([title, size, seeders, m, covers, score], i) => ({
    key: `mu-${a.mbid}-${i}`, title, indexer: names[i % 4], indexerId: 1 + (i % 4), indexers: [names[i % 4]], size, seeders, leechers: 2, ageHours: 100 + i * 50,
    publishDate: new Date().toISOString(), protocol: "torrent", guid: `mu-${i}`, info: { title: a.title }, music: { artist: a.title, ...m },
    kind: m.discography ? "discography" : "album", covers, match: covers.length > 0, score, rejected: score === 0,
    reasons: score === 0 ? ["different artist"] : undefined, notes: [`+${Math.round(score * 0.6)} ${m.format}${m.bitrate ? " " + m.bitrate : ""}`],
  }));
}

const library = { items: [...series, ...movieDetails, ...artists, ...authors].map(({ seasons: _s, file: _f, albums: _a, ...rest }) => rest), errors: {} };

// ---- Live socket (RFC 6455, text frames only) ---------------------------------
const WS_GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11";
let etag = "1";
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
  if (!socket.destroyed && socket.writable) socket.write(wsFrame(JSON.stringify(message)));
}

function publish({ upsert = [], remove = [] } = {}) {
  const from = etag;
  etag = String(Number(etag) + 1);
  for (const socket of liveSockets) wsSend(socket, { type: "patch", from, etag, upsert, remove, errors: library.errors });
}

// A reload from Sonarr/Radarr; several requests in a row share one. Nothing
// changed upstream here, so it publishes no patch.
let refreshing = null;
function nudgeLibrary(res, wait) {
  refreshing ??= new Promise((resolve) => {
    setTimeout(() => {
      refreshing = null;
      resolve();
    }, 300);
  });
  if (wait) refreshing.then(() => json(res, { ok: true }));
  else json(res, { ok: true });
}

const activity = {
  items: [
    { id: "a1", source: "sonarr", kind: "tv", title: "Severance", subtitle: "S02E07", downloadId: "c0ffee07", release: "Severance.S02E07.1080p.ATVP.WEB-DL.DDP5.1.Atmos.H.264-FLUX", href: "/tv/1", status: "downloading", progress: 0.62, size: 2.9e9, sizeLeft: 1.1e9, speed: 11.2e6, eta: "2m" },
    { id: "a2", source: "sonarr", kind: "tv", title: "Sousou no Frieren", subtitle: "S01E21", downloadId: "f00d0021", release: "[SubsPlease] Sousou no Frieren - 21 (1080p) [A1B2C3D4].mkv", href: "/tv/3", status: "queued", progress: 0, size: 0, sizeLeft: 0 },
    { id: "a3", source: "radarr", kind: "movie", title: "Perfect Days", subtitle: "2023", downloadId: "da150014", release: "Perfect.Days.2023.1080p.BluRay.x264-GROUP", href: "/movie/14", status: "warning", progress: 0.1, size: 8e9, sizeLeft: 7.2e9, messages: ["No seeders for 2 days. qBittorrent reports the torrent as stalled."] },
    { id: "a4", source: "sonarr", kind: "tv", title: "Pluribus", subtitle: "S01E05", downloadId: "b1005005", release: "Pluribus.S01E05.720p.HDTV.x264-SYNCOPY", href: "/tv/4", status: "failed", progress: 1, size: 1.1e9, sizeLeft: 0, messages: ["Import failed: sample file detected, no video file found in the download."] },
    { id: "a5", source: "roarr", kind: "tv", title: "Slow Horses", subtitle: "S04", downloadId: "5104e504", release: "Slow.Horses.S04.1080p.ATVP.WEB-DL.DDP5.1.H.264-NTb", href: "/tv/5", status: "stalled", progress: 0.31, size: 14e9, sizeLeft: 9.7e9 },
    { id: "a6", source: "radarr", kind: "movie", title: "The French Dispatch", subtitle: "2021", downloadId: "f4e9c012", release: "The.French.Dispatch.2021.1080p.BluRay.x264-GROUP", href: "/movie/12", status: "paused", progress: 0.44, size: 9e9, sizeLeft: 5e9 },
  ],
  errors: {},
};

const settings = {
  settings: {
    sonarr: { url: "http://sonarr:8989", apiKey: "xxx" },
    radarr: { url: "http://radarr:7878", apiKey: "xxx" },
    // Set a URL to see music kept by Lidarr: its quality profiles and Lidarr's name in the menus.
    lidarr: { url: "", apiKey: "" },
    prowlarr: { url: "http://prowlarr:9696", apiKey: "xxx" },
    seerr: { url: "", apiKey: "" },
    jellyfin: { url: "", apiKey: "" },
    qbittorrent: { url: "http://qbit:8080", username: "admin", password: "x" },
    slskd: { url: "", apiKey: "" },
    authMode: "none",
    jellyfinAdminOnly: true,
    prefs: { resolutions: [1080, 2160, 720], videoCodecs: ["av1", "x265", "x264"], audioCodecs: ["Opus", "DDP", "AAC"], size: "balanced", allowRemux: false, allowHdr: true, maxGbPerHour: 12, minSeeders: 1, languages: ["English"], subtitleLanguages: [], preferDualAudio: false, preferredGroups: null, blockedTerms: null },
    behaviour: { watchFirst: true, prefetch: true, indexerTimeout: 30, cacheMinutes: 20, seerrAutoFetch: false },
    transcode: { enabled: true, concurrency: 1, nice: 10, crf: 0, preset: 8, filmGrain: 0, minSavings: 15, pathMap: "/tv=/media/tv,/movies=/media/movies", schedule: [{ days: [1, 2, 3, 4, 5], from: "22:00", to: "07:00" }, { days: [6, 0], from: "00:00", to: "24:00" }] },
    verify: { pathMap: "/downloads=/data/downloads" },
    import: { mode: "arr", musicRoot: "/media/music", audiobookRoot: "/media/audiobooks", transfer: "hardlink", category: "roarr", missingSearchHours: 24, rssMinutes: 15 },
  },
  locked: { PROWLARR_URL: true, PROWLARR_API_KEY: true, TRANSCODE_NICE: true },
};

// ---- Download checks --------------------------------------------------------

const epOf = (showId, season, n) => series.find((x) => x.id === showId).seasons[season - 1].episodes[n - 1].id;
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
const findRec = (h) => verifyRecs.find((r) => r.hash === h.toLowerCase());

// The activity, verify, status and requests feeds, sent whole on connect and on every change.
const activityMessage = () => ({ type: "activity", items: activity.items, errors: activity.errors });
const verifyMessage = () => ({ type: "verify", enabled: true, items: verifyRecs });
const appStatus = () => ({ version: "mock", importMode: settings.settings.import.mode, standalone: !!settings.settings.import.standalone, library: keepers(), seerrAutoFetch: settings.settings.behaviour.seerrAutoFetch || !!settings.settings.import.standalone, languages: LANGUAGES, music: !!settings.settings.import.musicRoot || keepers().music === "lidarr", audiobooks: !!settings.settings.import.audiobookRoot });
const statusMessage = () => ({ type: "status", ...appStatus() });
const requestsMessage = () => ({ type: "requests", pending: null });
const publishFeed = (message) => {
  for (const socket of liveSockets) wsSend(socket, message);
};

// ---- AV1 conversion -----------------------------------------------------------

const t0 = Date.now();
let transcodePaused = false;
const epPath = (showId, season, n) => series.find((x) => x.id === showId).seasons[season - 1].episodes[n - 1].file.path;
function transcodeStatus() {
  const running = Math.min(99, ((Date.now() - t0) / 1000) % 100);
  const jobs = [
    { id: "t1", path: epPath(1, 1, 3), title: "Severance S01E03", kind: "tv", titleId: 1, state: "running", paused: transcodePaused, percent: running, speed: "1.8x", srcBytes: 1.36e9, crf: 30, encoder: "libsvtav1", queuedAt: ago(14), startedAt: ago(9) },
    { id: "t2", path: epPath(1, 1, 4), title: "Severance S01E04", kind: "tv", titleId: 1, state: "queued", percent: 0, queuedAt: ago(14) },
    { id: "t3", path: movieDetails[2].file.path, title: "Blade Runner 2049", kind: "movie", titleId: 13, state: "queued", percent: 0, queuedAt: ago(10) },
    { id: "t4", path: epPath(2, 1, 1), title: "The Expanse S01E01", kind: "tv", titleId: 2, state: "done", percent: 100, srcBytes: 1.32e9, outBytes: 0.61e9, savedBytes: 0.71e9, crf: 30, encoder: "libsvtav1", queuedAt: ago(200), finishedAt: ago(150) },
    { id: "t5", path: epPath(2, 1, 2), title: "The Expanse S01E02", kind: "tv", titleId: 2, state: "skipped", percent: 100, srcBytes: 1.34e9, message: "saved 6%, less than 15%", queuedAt: ago(200), finishedAt: ago(120) },
    { id: "t6", path: epPath(5, 1, 1), title: "Slow Horses S01E01", kind: "tv", titleId: 5, state: "failed", percent: 41, message: "ffmpeg exited 1: Invalid data found when processing input", queuedAt: ago(300), finishedAt: ago(280) },
  ];
  const counts = { queued: 0, running: 0, done: 0, skipped: 0, failed: 0 };
  for (const j of jobs) counts[j.state]++;
  const scheduled = (settings.settings.transcode.schedule ?? []).length > 0;
  const nextChange = scheduled ? new Date(Math.ceil(Date.now() / 3.6e6) * 3.6e6 + 2 * 3.6e6).toISOString() : undefined;
  return {
    enabled: settings.settings.transcode.enabled,
    available: true,
    encoder: "libsvtav1",
    concurrency: settings.settings.transcode.concurrency,
    paused: transcodePaused,
    held: transcodePaused,
    scheduled,
    nextChange,
    zone: "CET",
    zoneOffset: 3600,
    counts,
    bytesSaved: 0.71e9 + 41.2e9,
    jobs,
  };
}

// ---- Native import --------------------------------------------------------------

function importsStatus() {
  const im = settings.settings.import;
  return {
    mode: im.mode || "arr", tvRoot: im.tvRoot || "", movieRoot: im.movieRoot || "", musicRoot: im.musicRoot || "", audiobookRoot: im.audiobookRoot || "", transfer: im.transfer || "hardlink", pathMap: im.pathMap || "", category: im.category || "roarr",
    jobs: [
      { hash: "aa01", release: "Severance.S02E07.1080p.ATVP.WEB-DL.DDP5.1.Atmos.H.264-FLUX", kind: "tv", titleKey: "tv:tvdb:70001", titleName: "Severance", href: "/tv/1", created: ago(20), state: "downloading", progress: 0.62, size: 2.9e9, files: [] },
      { hash: "aa02", release: "Pluribus.S01E04.1080p.WEB.H264-SYNCOPY", kind: "tv", titleKey: "tv:tvdb:70004", titleName: "Pluribus", href: "/tv/4", created: ago(200), state: "done", progress: 1, size: 1.2e9, files: [] },
      { hash: "aa03", release: "Perfect.Days.2023.1080p.BluRay.x264-GROUP", kind: "movie", titleKey: "movie:tmdb:976893", titleName: "Perfect Days", created: ago(400), state: "failed", message: "no file matches the movie: 3 samples skipped", progress: 1, size: 8e9, files: [] },
    ],
    files: [{ titleKey: "tv:tvdb:70004", path: "/media/tv/Pluribus/Season 01/Pluribus - S01E04.mkv", size: 1.2e9, importedAt: ago(190) }],
    takeover: { ...takeover },
    blocklist,
    standalone: !!im.standalone,
    missingSearchHours: im.missingSearchHours ?? 24,
  };
}

// Who keeps each kind: roarr in native mode when it runs standalone or has no URL for that app;
// music is Lidarr's whenever it has a URL and roarr does not run standalone.
function keepers() {
  const c = settings.settings;
  const native = c.import.mode === "native";
  return { tv: native && (c.import.standalone || !c.sonarr.url) ? "roarr" : "sonarr", movie: native && (c.import.standalone || !c.radarr.url) ? "roarr" : "radarr", music: c.lidarr.url && !c.import.standalone ? "lidarr" : "roarr", audiobook: "roarr" };
}

const blocklist = [
  { id: "b1", release: "Perfect.Days.2023.1080p.BluRay.x264-GROUP", hash: "aa03", indexer: "AlphaRatio", kind: "movie", titleKey: "movie:tmdb:976893", title: "Perfect Days", reason: "no file matches the movie: 3 samples skipped", at: ago(400) },
  { id: "b2", release: "Slow.Horses.S04.1080p.ATVP.WEB-DL.DDP5.1.H.264-NTb", hash: "5104e504", indexer: "TorrentLeech", kind: "tv", titleKey: "tv:tvdb:70005", title: "Slow Horses", reason: "removed and blocklisted from Activity", at: ago(60 * 30) },
];

const takeover = { running: false, shows: 0, movies: 0, files: 0 };
function takeoverPlan() {
  const standalone = !!settings.settings.import.standalone;
  return {
    standalone,
    ...(standalone ? {} : { sonarr: { titles: 3, roots: [{ path: "/tv", local: "/media/tv", ok: true }] }, radarr: { titles: 4, roots: [{ path: "/movies", local: "/media/movies", ok: true }] } }),
    checks: [
      { id: "qbit", ok: true, need: true, label: "qBittorrent is reachable" },
      { id: "roots", ok: true, need: true, label: "roarr can write to both library folders" },
      { id: "seerr", ok: false, need: false, label: "Seerr is not connected", hint: "Requests will not be fetched until Seerr is set up." },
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

const readBody = (req) =>
  new Promise((resolve) => {
    let body = "";
    req.on("data", (c) => (body += c));
    req.on("end", () => resolve(body ? JSON.parse(body) : {}));
  });

// Release titles that exercise the parser's language and subtitle fields.
const TITLES = [
  ["Severance.S02E07.1080p.ATVP.WEB-DL.DDP5.1.Atmos.H.264-FLUX", 2.9e9, 412, 20, "AlphaRatio"],
  ["Severance.S02E07.2160p.ATVP.WEB-DL.DV.HDR10.DDP5.1.Atmos.H.265-FLUX", 6.1e9, 188, 20, "AlphaRatio"],
  ["Severance.S02E07.720p.WEB.h264-ETHEL", 0.9e9, 940, 21, "1337x"],
  ["Severance.S02E07.MULTi.VFF.1080p.WEB.H264-FW", 2.2e9, 61, 18, "YGG"],
  ["Severance.S02E07.FRENCH.1080p.WEB.H264-FW", 2.1e9, 44, 18, "YGG"],
  ["Severance.S02E07.VOSTFR.1080p.WEB.H264-FW", 2.0e9, 30, 18, "YGG"],
  ["Severance.S02E07.GERMAN.DL.1080p.WEB.x264-WvF", 2.4e9, 25, 16, "TorrentLeech"],
  ["Severance.S02E07.1080p.WEB.H264.ENGSUB.KORSUB-HC", 1.8e9, 12, 10, "1337x"],
  ["Severance.S02.1080p.ATVP.WEB-DL.DDP5.1.Atmos.H.264-FLUX", 28e9, 120, 3, "AlphaRatio"],
  ["Severance.S02.2160p.ATVP.WEB-DL.DV.HDR.DDP5.1.Atmos.H.265-FLUX", 58e9, 55, 3, "TorrentLeech"],
  ["Severance.S01-S02.COMPLETE.1080p.WEB-DL.x265.10bit.Multi-Subs-QxR", 24e9, 212, 1, "1337x"],
  ["Severance.S02E07.1080p.HDTV.x264-SYNCOPY", 1.4e9, 3, 22, "1337x"],
  ["Severance.S02E07.2160p.WEB-DL.REMUX.TrueHD.Atmos.7.1-NOGRP", 19e9, 9, 19, "TorrentLeech"],
  ["Severance.S02E07.HDCAM.x264-BAD", 0.7e9, 2, 24, "1337x"],
  ["Severance.S02E07.1080p.WEB.AV1.Opus-SAMPA", 0.8e9, 77, 14, "1337x"],
];

function parseInfo(t) {
  const res = /2160p/.test(t) ? 2160 : /1080p/.test(t) ? 1080 : /720p/.test(t) ? 720 : 0;
  const source = /REMUX/i.test(t) ? "Remux" : /WEB-DL/i.test(t) ? "WEB-DL" : /WEB/i.test(t) ? "WEB" : /HDTV/i.test(t) ? "HDTV" : /HDCAM/i.test(t) ? "CAM" : "";
  const codec = /x265|H\.265|HEVC/i.test(t) ? "x265" : /AV1/i.test(t) ? "av1" : /x264|H\.264|h264/i.test(t) ? "x264" : "";
  const hdr = /\bDV\b/.test(t) ? "DV" : /HDR10/.test(t) ? "HDR10" : /HDR/.test(t) ? "HDR" : "";
  const audio = /Atmos/i.test(t) ? "Atmos" : /TrueHD/i.test(t) ? "TrueHD" : /DDP/i.test(t) ? "DDP" : /Opus/i.test(t) ? "Opus" : /AAC/i.test(t) ? "AAC" : "";
  const channels = (t.match(/([1-9])\.([01])/) || [])[0];
  const languages = [];
  if (/FRENCH|VFF/.test(t)) languages.push("French");
  if (/GERMAN/.test(t)) languages.push("German");
  const multi = /MULTi/i.test(t);
  const subtitles = [];
  if (/VOSTFR/.test(t)) subtitles.push("French");
  if (/ENGSUB/.test(t)) subtitles.push("English");
  if (/KORSUB/.test(t)) subtitles.push("Korean");
  if (/Multi-Subs/i.test(t)) subtitles.push("Multi");
  const sm = t.match(/S(\d{2})(?:E(\d{2}))?/);
  const seasons = sm ? [+sm[1]] : [];
  if (/S01-S02/.test(t)) seasons.push(1, 2);
  const episodes = sm && sm[2] ? [+sm[2]] : [];
  const group = (t.match(/-([A-Za-z0-9]+)$/) || [])[1];
  return { title: "Severance", seasons: [...new Set(seasons)], episodes, fullSeason: !episodes.length, resolution: res, source, codec, hdr, audio, channels, tenBit: /10bit/.test(t), group, languages, multi, dualAudio: /\bDL\b/.test(t), subtitles, subbed: subtitles.length > 0, hardSubbed: /-HC\b|KORSUB/.test(t), remux: /REMUX/i.test(t) };
}

function releasesFor(s) {
  const all = s.seasons.flatMap((x) => x.episodes);
  const wanted = all.find((e) => e.aired && !e.hasFile && !e.queued) ?? all.find((e) => e.queued) ?? all[0];
  const season2 = s.seasons[1]?.episodes.map((e) => e.id) ?? [];
  return TITLES.map(([title, size, seeders, ageH, indexer], i) => {
    const info = parseInfo(title);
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
    if (seeders < 1) reasons.push("0 seeders");
    const kind = info.seasons.length > 1 ? "multi-season" : info.fullSeason ? "season" : "episode";
    const covers = kind === "episode" ? [wanted.id] : kind === "season" ? season2 : s.seasons.flatMap((x) => x.episodes.map((e) => e.id));
    return {
      key: `r${i}`,
      title,
      indexer,
      indexerId: 1 + (i % 4),
      indexers: [indexer],
      size,
      seeders,
      leechers: Math.round(seeders / 7),
      ageHours: ageH,
      publishDate: new Date(Date.now() - ageH * 3600e3).toISOString(),
      protocol: "torrent",
      guid: `guid-${i}`,
      infoUrl: "https://example.invalid/" + i,
      info,
      kind,
      covers,
      match: true,
      score: Math.round(score * 10) / 10,
      rejected: reasons.length > 0,
      reasons: reasons.length ? reasons : undefined,
      notes,
    };
  });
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
    const info = parseInfo(title);
    info.title = m.title;
    info.year = m.year;
    info.seasons = [];
    info.episodes = [];
    info.fullSeason = false;
    return {
      key: `m${m.tmdbId}-${i}`,
      title,
      indexer,
      indexerId: 1 + (i % 4),
      indexers: [indexer],
      size,
      seeders,
      leechers: 3,
      ageHours: ageH,
      publishDate: new Date().toISOString(),
      protocol: "torrent",
      guid: `mg-${m.tmdbId}-${i}`,
      info,
      kind: "movie",
      movieTmdb: m.tmdbId,
      match: true,
      score,
      rejected: score === 0,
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
  if (SEARCH_ERROR) return { grabs: [], missing: body.episodeIds ?? body.movies ?? body.albums ?? [1], indexerErrors: 1, waitedMs: 900, message: "No automatic pick. 1 indexer reported an error." };
  if (body.kind === "music" || body.kind === "audiobook") {
    const a = body.artistId ? creatorById(body.kind, body.artistId) : creatorByMbid(body.kind, body.mbid);
    if (!a) return null;
    const matches = worksReleases(body.kind, a).filter((r) => r.covers.some((c) => (body.albums ?? []).includes(c)));
    const best = matches.filter((r) => !r.rejected).sort((x, y) => y.score - x.score)[0];
    if (!best) return { grabs: [], missing: body.albums, rejected: matches.length, waitedMs: 900, message: matches.length ? "Matching releases were rejected." : "No suitable release found for this selection." };
    return { grabs: [{ release: best.title, fills: 1, result: { ok: true, via: "roarr", message: "mock: grabbed", artistId: a.id || undefined } }], waitedMs: 900, message: "Grabbed 1 release(s) in 1 attempt(s)." };
  }
  const targets = body.kind === "movie" ? (body.movies ?? []).map(movieByTmdb) : [series.find((x) => x.id === body.seriesId) ?? showByTvdb(body.tvdbId)];
  if (targets.some((t) => !t)) return null;
  const grabs = targets.map((t) => {
    const best = (t.kind === "movie" ? movieReleases(t) : releasesFor(t)).filter((r) => !r.rejected).sort((a, b) => b.score - a.score)[0];
    const fills = t.kind === "movie" ? 1 : body.episodeIds?.length || 1;
    return { release: best.title, fills, result: { ok: true, via: t.kind === "movie" ? "radarr" : "sonarr", message: "mock: grabbed", ...(t.id ? { [t.kind === "movie" ? "movieId" : "seriesId"]: t.id } : {}) } };
  });
  return { grabs, waitedMs: 900, message: `Grabbed ${grabs.length} release(s) in ${grabs.length} attempt(s).` };
}

// MOCK_LATENCY=300 makes every answer wait like a real Sonarr does, to test
// how the UI feels on a slow network. MOCK_SEARCH_ERROR="indexers down" ends
// every search with that error after the first indexer answered.
const LATENCY = +(process.env.MOCK_LATENCY || 0);
const SEARCH_ERROR = process.env.MOCK_SEARCH_ERROR;

export const server = createServer((req, res) => (LATENCY ? setTimeout(() => handle(req, res), LATENCY) : handle(req, res)));
server.on("upgrade", (req, socket) => {
  const u = new URL(req.url, "http://x");
  const key = req.headers["sec-websocket-key"];
  if (u.pathname !== "/api/live" || !key || req.headers.upgrade?.toLowerCase() !== "websocket") return socket.destroy();
  const accept = createHash("sha1").update(key + WS_GUID).digest("base64");
  socket.write(`HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ${accept}\r\n\r\n`);
  liveSockets.add(socket);
  socket.on("end", () => socket.destroy());
  const forget = () => liveSockets.delete(socket);
  socket.on("close", forget);
  socket.on("error", forget);
  const since = u.searchParams.get("since");
  if (since && since === etag) wsSend(socket, { type: "current", etag });
  else wsSend(socket, { type: "snapshot", etag, items: library.items, errors: library.errors });
  wsSend(socket, activityMessage());
  wsSend(socket, verifyMessage());
  wsSend(socket, statusMessage());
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
const withLanguages = (kind, d) => ({ ...d, ...languagesOf(kind, kind === "tv" ? d.tvdbId : d.tmdbId) });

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
    activity.items.splice(i, 1);
    publishFeed(activityMessage());
    return json(res, { ok: true });
  }
  if (route === "PUT /api/settings") {
    // Like the Go server: the body replaces the whole object.
    readBody(req).then((next) => {
      settings.settings = next;
      json(res, settings);
      publishFeed(statusMessage());
    });
    return;
  }
  if (route === "GET /api/settings") return json(res, settings);
  if (route === "GET /api/verify") return json(res, { enabled: true, items: verifyRecs, tools: { ffprobe: "/usr/bin/ffprobe", ffmpeg: "/usr/bin/ffmpeg" } });
  if (route === "POST /api/verify/refresh") {
    publishFeed(verifyMessage());
    return json(res, { ok: true });
  }
  if ((m = route.match(/^(?:GET \/api\/verify\/([^/]+)|POST \/api\/verify\/([^/]+)\/(recheck|regrab|dismiss))$/))) {
    const r = findRec(m[1] ?? m[2]);
    if (!r) return notFound(res, "download not verified");
    if (!m[3]) return json(res, r);
    if (m[3] === "dismiss") {
      r.dismissed = true;
      r.rejected = false;
      publishFeed(verifyMessage());
      return json(res, r);
    }
    setTimeout(() => {
      if (m[3] === "recheck") {
        if (r.verdict) r.verdict.at = new Date().toISOString();
        r.state = "done";
        publishFeed(verifyMessage());
        return json(res, r);
      }
      r.rejected = true;
      r.dismissed = false;
      if (r.hash === "d00e0011") {
        r.regrab = { at: new Date().toISOString(), auto: false, message: "", error: "no release left that passes your rules" };
        publishFeed(verifyMessage());
        return json(res, { error: r.regrab.error }, 424);
      }
      r.regrab = { at: new Date().toISOString(), auto: false, message: "Grabbed 1 release for 1 episode.", note: "Deleted 1 imported file(s)." };
      publishFeed(verifyMessage());
      json(res, r);
    }, 900);
    return;
  }
  if (route === "GET /api/transcode") return json(res, transcodeStatus());
  if (route === "POST /api/transcode/pause" || route === "POST /api/transcode/resume") {
    transcodePaused = p.endsWith("pause");
    return json(res, transcodeStatus());
  }
  if (route === "GET /api/imports") return json(res, importsStatus());
  if (route === "GET /api/blocklist") return json(res, { items: blocklist });
  if ((m = route.match(/^DELETE \/api\/blocklist\/([^/]+)$/))) {
    const i = blocklist.findIndex((b) => b.id === decodeURIComponent(m[1]));
    if (i < 0) return json(res, { error: "not blocklisted" }, 404);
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
  if (route === "GET /api/status") return json(res, { ...appStatus(), services: { prowlarr: { configured: true, ok: true, version: "2.0", ms: 12 }, sonarr: { configured: true, ok: true, version: "4.0", ms: 20 }, radarr: { configured: true, ok: true, version: "6.0", ms: 18 }, lidarr: { configured: !!settings.settings.lidarr.url, ok: !!settings.settings.lidarr.url, version: "2.9", ms: 15 }, seerr: { configured: false, ok: false }, jellyfin: { configured: false, ok: false }, qbittorrent: { configured: true, ok: false, error: "connection refused" }, slskd: { configured: !!settings.settings.slskd.url, ok: !!settings.settings.slskd.url, version: "0.26.2", ms: 9 } } });
  if (route === "GET /api/requests") return json(res, { items: [], configured: false });
  if (/^POST \/api\/requests\/\d+\/(approve|decline)$/.test(route)) return json(res, { error: "seerr is not configured" }, 424);
  if ((m = route.match(/^GET \/api\/profiles\/(tv|movie|music|audiobook)$/)) && keepers()[m[1]] === "roarr") return json(res, { error: "roarr has no quality profiles" }, 424);
  if (route === "GET /api/profiles/music") return json(res, { profiles: [{ id: 1, name: "Lossless" }, { id: 2, name: "Standard" }] });
  if (/^GET \/api\/profiles\/(tv|movie)$/.test(route)) return json(res, { profiles: [{ id: 1, name: "HD-1080p" }, { id: 2, name: "Ultra-HD" }] });
  if ((m = route.match(/^GET \/api\/discover\/(music|audiobook)$/))) {
    const kind = m[1];
    const q = (u.searchParams.get("q") ?? "").toLowerCase();
    // An author is found by its name or a book's title, and shows the books that matched.
    const hits = creators(kind)
      .flat()
      .filter((a) => a.title.toLowerCase().includes(q) || (kind === "audiobook" && a.albums.some((b) => b.title.toLowerCase().includes(q))));
    const about = (a) => (kind === "audiobook" ? a.albums.filter((b) => b.title.toLowerCase().includes(q)).slice(0, 3).map((b) => b.title).join(", ") || a.albums[0]?.title : a.overview);
    return setTimeout(() => json(res, { results: hits.map((a) => ({ kind, title: a.title, year: a.year, overview: about(a), mbid: a.mbid, work: kind === "audiobook" ? a.albums.find((b) => b.title.toLowerCase().includes(q))?.title : undefined, inLibrary: a.inLibrary, libraryId: a.inLibrary ? a.id : undefined })) }), 400);
  }
  if ((m = route.match(/^GET \/api\/(music|audiobook)\/mbid\/([^/]+)$/))) {
    const a = creatorByMbid(m[1], decodeURIComponent(m[2]));
    return a ? json(res, a) : notFound(res, `${m[1] === "music" ? "artist" : "author"} not found`);
  }
  if ((m = route.match(/^(GET|PATCH|DELETE|POST) \/api\/(music|audiobook)\/(\d+)(\/command\/(?:refresh|search))?$/))) {
    const [, method, kind, id, command] = m;
    const a = creatorById(kind, +id);
    if (!a) return notFound(res, "not found");
    if (method === "GET") return json(res, a);
    if (method === "PATCH") return kind === "music" && keepers().music === "lidarr" ? json(res, { ok: true }) : json(res, { error: `roarr's own ${kind} titles have no monitoring or quality profile yet` }, 400);
    if (method === "DELETE") {
      library.items = library.items.filter((x) => x.key !== a.key);
      publish({ remove: [a.key] });
      return json(res, { ok: true });
    }
    return json(res, { ok: true, message: `mock: ${command.split("/").pop()} ${a.title}` });
  }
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
    return d ? json(res, withLanguages("tv", d)) : json(res, { error: `sonarr found nothing for tvdb:${m[1]}` }, 500);
  }
  if ((m = route.match(/^GET \/api\/movie\/tmdb\/(\d+)$/))) {
    const d = movieByTmdb(+m[1]);
    return d ? json(res, withLanguages("movie", d)) : notFound(res, "movie not found");
  }
  if ((m = route.match(/^PUT \/api\/languages\/(tv|movie)\/(\d+)\/(audio|subtitles)$/))) {
    const key = `${m[1]}:${m[2]}`;
    return void readBody(req).then(({ languages }) => {
      titleLanguages.set(key, { ...titleLanguages.get(key), [m[3]]: languages });
      json(res, languagesOf(m[1], +m[2]));
    });
  }
  // A title of the library, and the things done to it.
  if ((m = route.match(/^(GET|PATCH|DELETE|POST) \/api\/(tv|movie)\/(\d+)(\/episodes|\/file|\/command\/(?:refresh|search))?$/))) {
    const [, method, kind, id, sub] = m;
    const op = `${method} ${sub ?? ""}`;
    const body = op === "PATCH " || op === "POST /episodes" ? await readBody(req) : null;
    const d = (kind === "tv" ? series : movieDetails).find((x) => x.id === +id);
    const item = library.items.find((x) => x.key === d?.key);
    if (!item) return notFound(res, `${kind === "tv" ? "series" : "movie"} not found`);
    if (op === "GET ") return json(res, withLanguages(kind, d));
    if (op === "DELETE ") {
      d.inLibrary = false;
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
      d.hasFile = false;
      d.file = undefined;
      item.have = d.have = 0;
      if (keepers().movie === "roarr" && !u.searchParams.has("keepMonitored")) d.monitored = item.monitored = false; // roarr stops monitoring what it deletes
      publish({ upsert: [item] });
      return json(res, { ok: true, message: "Deleted the file.", count: 1 });
    }
    if (op === "POST /episodes" && kind === "tv") {
      const { action, episodeIds = [], keepMonitored } = body;
      let eps = d.seasons.flatMap((x) => x.episodes).filter((e) => episodeIds.includes(e.id));
      if (action === "delete") {
        eps = eps.filter((e) => e.hasFile);
        for (const e of eps) (e.hasFile = false), (e.file = undefined), keepers().tv === "roarr" && !keepMonitored && (e.monitored = false);
        item.have = d.have = d.seasons.flatMap((x) => x.episodes).filter((e) => e.aired && e.hasFile).length;
      } else if (action === "monitor" || action === "unmonitor") for (const e of eps) e.monitored = action === "monitor";
      else if (action !== "search") return json(res, { error: `unknown action "${action}"` }, 400);
      if (action !== "search") publish({ upsert: [item] });
      return json(res, { ok: true, message: `mock: ${action} ${eps.length} episode(s)`, count: eps.length });
    }
  }

  if (route === "POST /api/grab") {
    readBody(req).then((g) =>
      json(
        res,
        g.release?.downloadUrl === "mock:unconfirmed" ? { ok: true, unconfirmed: true, message: "Could not check download history." } :
        g.release?.downloadUrl === "mock:dead" ? { ok: false, retryable: true, message: "The download link expired." } :
        g.kind === "music" || g.kind === "audiobook"
          ? { ok: true, via: "roarr", message: "Sent to qBittorrent; roarr imports it into the library when it finishes.", artistId: g.artistId || creatorByMbid(g.kind, g.mbid)?.id || undefined }
          : { ok: true, via: g.kind === "movie" ? "radarr" : "sonarr", message: "mock: grabbed", seriesId: g.seriesId || undefined, movieId: g.movieId || undefined },
      ),
    );
    return;
  }
  if (route === "POST /api/auto") {
    readBody(req).then((body) => {
      const r = autoResult(body);
      setTimeout(() => (r ? json(res, r) : notFound(res, "title not found")), 900);
    });
    return;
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
    if (q.get("kind") === "music" || q.get("kind") === "audiobook") {
      const kind = q.get("kind");
      const a = +q.get("id") ? creatorById(kind, +q.get("id")) : creatorByMbid(kind, q.get("mbid"));
      if (!a) return fail(`${kind === "music" ? "artist" : "author"} not found`);
      all = worksReleases(kind, a);
    } else if (q.get("kind") === "movie") {
      const ms = ints(q.get("tmdb")).map(movieByTmdb);
      if (!ms.length || ms.some((x) => !x)) return fail(ms.length ? "movie not found" : "tmdb ids required");
      all = ms.flatMap(movieReleases);
    } else {
      const s = +q.get("id") ? series.find((x) => x.id === +q.get("id")) : showByTvdb(+q.get("tvdb"));
      if (!s) return fail("series not found");
      all = releasesFor(s);
    }
    const names = ["AlphaRatio", "1337x", "YGG", "TorrentLeech"];
    send({ type: "plan", indexers: names.map((n, i) => ({ id: i + 1, name: n, queries: 1 })) });
    let failed = false;
    names.forEach((n, i) => {
      setTimeout(() => {
        if (failed) return;
        send({ type: "batch", batch: { indexerId: i + 1, indexer: n, label: "q", ms: 300 * (i + 1), cached: false }, releases: all.filter((r) => r.indexer === n) });
        if (SEARCH_ERROR && q.get("retry") !== "1") {
          failed = true;
          return fail(SEARCH_ERROR);
        }
        if (i === names.length - 1) {
          send({ type: "done", ms: 1200, total: all.length });
          res.end();
        }
      }, 250 * (i + 1));
    });
    return;
  }
  notFound(res, `mock: no route ${route}`);
}
