import { on, once } from "node:events";
import { request } from "node:http";
import { beforeEach, expect, onTestFinished, test, vi } from "vitest";

let server, base, timing;
async function startServer() {
  vi.resetModules();
  ({ server, timing } = await import("./server.mjs"));
  Object.assign(timing, { auto: async () => {}, verifyMs: 0, indexerMs: 0 });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  base = `http://127.0.0.1:${server.address().port}/api`;
}

beforeEach(async () => {
  await startServer();
  return () => server.close();
});

async function api(path, body, method = body ? "POST" : "GET") {
  const res = await fetch(base + path, { method, body: JSON.stringify(body) });
  expect(res.ok, path).toBe(true);
  return res.json();
}

async function live(query = "") {
  const upgrade = once(server, "upgrade");
  const ws = new WebSocket(base.replace("http:", "ws:") + "/live" + query);
  const messages = on(ws, "message");
  const [, socket] = await upgrade;
  onTestFinished(() => socket.destroy());
  return async (type) => {
    for (;;) {
      const [event] = (await messages.next()).value;
      const msg = JSON.parse(event.data);
      if (msg.type === type) return msg;
    }
  };
}

test("large fixture streams the whole library and keeps the request badge in sync", async () => {
  expect(await api("/requests")).toMatchObject({ configured: false, items: [] });
  server.close();
  vi.stubEnv("MOCK_LIBRARY_SIZE", "2000");
  vi.stubEnv("MOCK_REQUESTS", "1");
  onTestFinished(() => vi.unstubAllEnvs());
  await startServer();
  const next = await live("?stream=1");
  const items = [];
  for (const count of [64, 256, 1024, 656]) {
    const batch = await next("batch");
    expect(batch.offset).toBe(items.length);
    expect(batch.items).toHaveLength(count);
    items.push(...batch.items);
    expect(!!batch.etag).toBe(items.length === 2000);
  }
  expect(new Set(items.map(i => i.key)).size).toBe(2000);
  expect(items.filter(i => i.kind === "tv")).toHaveLength(1000);
  expect(await next("requests")).toMatchObject({ pending: 1 });
  const { items: [request] } = await api("/requests?filter=pending");
  expect(request.title).toBe("Dune");
  await api(`/requests/${request.id}/approve`, {});
  expect(await next("requests")).toMatchObject({ pending: 0 });
  expect((await api("/requests?filter=pending")).items).toHaveLength(0);
  expect((await api("/requests?filter=approved")).items).toMatchObject([{ id: request.id }]);

  const { settings } = await api("/settings");
  await api("/settings", { ...settings, seerr: { url: "", apiKey: "" } }, "PUT");
  expect(await next("requests")).toMatchObject({ pending: null });
  expect((await api("/status")).services.seerr.configured).toBe(false);
  expect(await api("/requests")).toMatchObject({ configured: false, items: [] });
});

test("re-grab publishes a pending check before the confirmed result", async () => {
  const next = await live();
  const hash = "c0ffee06";
  const record = async () => (await next("verify")).items.find(r => r.hash === hash);
  await record();
  const response = api(`/verify/${hash}/regrab`, {});
  const pending = await record();
  expect(pending.rejected).toBe(true);
  expect(pending.regrab).toBeUndefined();
  const done = await record();
  expect(done).toEqual(await response);
  expect(done.regrab.result.grabs).toMatchObject([{ fills: 1, result: { ok: true, seriesId: 1 } }]);
});

test("deleting files updates detail and live sizes without losing transcode job paths", async () => {
  const next = await live();
  const before = await api("/transcode/pause", {});
  const summary = await api("/transcode?summary=1");
  expect(summary.jobs.map(j => j.id)).toEqual(["t1", "t2", "t3"]);
  expect(summary.jobs[0]).toMatchObject({ paused: true, percent: before.jobs[0].percent });
  expect(before.jobs.map(j => j.path)).toContain("/movies/Blade Runner 2049 (2017)/Blade Runner 2049.mkv");
  await api("/movie/13/file", undefined, "DELETE");
  const movie = { key: "movie:13", hasFile: false, have: 0, sizeOnDisk: 0 };
  expect(await api("/movie/13")).toMatchObject(movie);
  expect((await next("patch")).upsert).toMatchObject([movie]);

  await api("/tv/1/episodes", { action: "delete", episodeIds: [1002, 1003] });
  const show = { key: "tv:1", have: 14, sizeOnDisk: 19_580_000_000 };
  expect(await api("/tv/1")).toMatchObject(show);
  expect((await next("patch")).upsert).toMatchObject([show]);

  await api("/tv/2/episodes", { action: "delete", episodeIds: [1020, 1021] });
  const after = await api("/transcode");
  expect(after.jobs.map(j => j.path).sort()).toEqual(before.jobs.map(j => j.path).sort());
  expect(after.counts).toEqual({ queued: 0, running: 0, done: 1, skipped: 4, failed: 1 });
  expect(after.bytesSaved).toBe(before.bytesSaved);
  expect((await api("/transcode?kind=tv&titleId=1")).jobs).toEqual([]);
  expect(await api("/transcode/resume?summary=1", {})).toMatchObject({ paused: false, jobs: [] });
});

test("removing a title invalidates pending updates and its discovery link", async () => {
  const update = request(base + "/tv/1/episodes", { method: "POST" });
  const response = once(update, "response");
  const received = once(server, "request");
  update.write('{"action":"monitor",');
  await received;
  const removed = await fetch(base + "/tv/1", { method: "DELETE" });
  update.end('"episodeIds":[1000]}');
  const [result] = await response;
  result.resume();
  expect(removed.status).toBe(200);
  expect(result.statusCode).toBe(404);

  const body = JSON.stringify({ action: "monitor", episodeIds: [1000] });
  expect((await fetch(base + "/tv/1/episodes", { method: "POST", body })).status).toBe(404);
  expect((await fetch(base + "/movie/11", { method: "DELETE" })).status).toBe(200);
  for (const path of ["/tv/1", "/movie/11"]) {
    expect((await fetch(base + path)).status).toBe(404);
    expect((await fetch(base + path, { method: "DELETE" })).status).toBe(404);
  }

  const { results } = await (await fetch(base + "/discover?q=Severance")).json();
  const show = results.find(r => r.title === "Severance");
  expect(show.inLibrary).toBe(false);
  expect(show.libraryId).toBeUndefined();
  const detail = await fetch(base + "/tv/tvdb/" + show.tvdbId);
  expect((await detail.json()).inLibrary).toBe(false);
});

test("saving Checks updates the live feed and the verification summary", async () => {
  const next = await live();
  const { settings } = await api("/settings");
  expect((await next("verify")).enabled).toBe(true);
  for (const enabled of [false, undefined]) {
    settings.verify.enabled = enabled;
    await api("/settings", settings, "PUT");
    const summary = await api("/verify?summary=1");
    expect(summary).toMatchObject({ enabled: enabled ?? true, items: [] });
    const feed = await next("verify");
    expect(feed.enabled).toBe(summary.enabled);
    expect(feed.items).toEqual((await api("/verify")).items);
  }
});

test("Admin limits conversion to compatible hardware and shows playback holds", async () => {
  vi.stubEnv("MOCK_PLAYBACK", "1");
  onTestFinished(() => vi.unstubAllEnvs());
  const { settings } = await api("/settings");
  expect(settings.transcode.mode).toBe("software");
  settings.transcode.mode = "hevc";
  settings.transcode.concurrency = 3;
  await api("/settings", settings, "PUT");
  const st = await api("/transcode?summary=1");
  expect(st).toMatchObject({ mode: "hevc", encoder: "hevc_vaapi", concurrency: 1, held: true, playbackHold: expect.any(String) });
  expect(st.jobs[0]).toMatchObject({ encoder: "hevc_vaapi", predictedSavings: expect.any(Number), paused: true });
  expect(st.jobs[0].crf).toBeUndefined();
  delete settings.transcode.mode;
  const saved = await api("/settings", settings, "PUT");
  expect(saved.settings.transcode).toMatchObject({ mode: "hevc", concurrency: 3 });
  settings.transcode.mode = "typo";
  const res = await fetch(base + "/settings", { method: "PUT", body: JSON.stringify(settings) });
  expect(res.status).toBe(400);
});

test("Admin respects locked and omitted settings and rejects unusable sign-in", async () => {
  const { settings } = await api("/settings");
  const { settings: saved } = await api("/settings", {
    ...settings, prowlarr: { url: "http://other" }, transcode: { nice: 0 }, import: { rssMinutes: 0 },
    authMode: "password", authPassword: "new password",
  }, "PUT");
  expect(saved.prowlarr).toEqual(settings.prowlarr);
  expect(saved.transcode.nice).toBe(settings.transcode.nice);
  expect(saved.import).toEqual({ ...settings.import, rssMinutes: 0 });
  expect(saved.authPassword).toBe("••••••••");
  await api("/settings", saved, "PUT");
  for (const edit of [{ authPassword: "" }, { authMode: "jellyfin" }, { authMode: "invalid" }]) {
    const res = await fetch(base + "/settings", { method: "PUT", body: JSON.stringify({ ...saved, ...edit }) });
    expect(res.status).toBe(400);
  }
  expect((await api("/settings")).settings).toEqual(saved);
});

test("standalone auto-fetch and takeover status follow the import mode", async () => {
  const { settings } = await api("/settings");
  settings.import.standalone = true;
  for (const mode of ["native", "arr"]) {
    settings.import.mode = mode;
    await api("/settings", settings, "PUT");
    const active = mode === "native";
    expect((await api("/status")).seerrAutoFetch).toBe(active);
    expect((await api("/requests")).autoFetch).toBe(active);
    expect((await api("/imports?summary=1")).standalone).toBe(active);
    expect((await api("/takeover")).standalone).toBe(active);
  }
});

test("a split UTF-8 character survives saving settings", async () => {
  const { settings } = await api("/settings");
  settings.import.tvRoot = "/media/å";
  const body = Buffer.from(JSON.stringify(settings));
  const split = body.indexOf("å") + 1;
  const update = request(base + "/settings", { method: "PUT", headers: { "Content-Length": body.length } });
  const response = once(update, "response");
  const received = new Promise(resolve => server.once("request", req => req.once("readable", resolve)));
  update.write(body.subarray(0, split));
  await received;
  update.end(body.subarray(split));
  const [result] = await response;
  result.resume();
  expect(result.statusCode).toBe(200);
  expect((await api("/settings")).settings.import.tvRoot).toBe("/media/å");
});

test("malformed JSON returns 400 and leaves the mock serving requests", async () => {
  for (const path of ["/auto", "/grab", "/settings", "/languages/tv/70001/audio", "/tv/1/episodes"]) {
    const method = path === "/settings" || path.startsWith("/languages") ? "PUT" : "POST";
    const res = await fetch(base + path, { method, body: "{" });
    expect(res.status, path).toBe(400);
    expect(await res.json()).toHaveProperty("error");
  }
  expect((await fetch(base + "/grab", { method: "POST", body: "null" })).status).toBe(400);
  expect((await api("/settings")).settings.import.mode).toBe("arr");
});

async function search(query) {
  const res = await fetch(base + "/search?" + query);
  return (await res.text()).trim().split("\n\n").map(line => JSON.parse(line.slice(6)));
}

test("removal leaves catalog previews and rejects stale local grabs", async () => {
  const tv = { kind: "tv", seriesId: 1, tvdbId: 70001 };
  const started = Promise.withResolvers();
  const resume = Promise.withResolvers();
  timing.auto = () => {
    started.resolve();
    return resume.promise;
  };
  const pending = fetch(base + "/auto", { method: "POST", body: JSON.stringify(tv) });
  await started.promise;
  await api("/tv/1?deleteFiles=1", undefined, "DELETE");
  resume.resolve();
  await api("/movie/11", undefined, "DELETE");
  await api("/tv/5", undefined, "DELETE");
  expect((await fetch(base + "/activity/5104e504/replace", { method: "POST" })).status).toBe(404);
  const preview = await api("/tv/tvdb/70001");
  const movie = await api("/movie/tmdb/693134");
  for (const d of [preview, movie]) {
    expect(d).toMatchObject({ id: 0, inLibrary: false, have: 0, sizeOnDisk: 0, monitored: false });
    expect(d.path).toBeUndefined();
    expect(d.file).toBeUndefined();
  }
  expect(movie.hasFile).toBe(false);
  expect(preview.synthetic).toBe(true);
  expect(preview.seasons[0].episodes[0].id).toBe(-10001);
  for (const e of preview.seasons.flatMap(s => s.episodes)) {
    expect(e.hasFile || e.file || e.queued || e.monitored).toBeFalsy();
  }

  expect(await search("kind=tv&id=1&tvdb=70001")).toMatchObject([{ type: "error" }]);
  const film = { kind: "movie", movieId: 11, tmdbId: 693134 };
  const [stale, shows, movies] = await Promise.all([
    Promise.all([["/grab", tv], ["/grab", film], ["/auto", tv]].map(([path, body]) =>
      fetch(base + path, { method: "POST", body: JSON.stringify(body) }))),
    api("/auto", { kind: "tv", tvdbId: 70001, seasons: [1] }),
    api("/auto", { kind: "movie", movies: [693134] }),
  ]);
  for (const res of [await pending, ...stale]) expect(res.status).toBe(404);
  expect(shows.grabs[0].result.seriesId).toBeUndefined();
  expect(movies.grabs[0].result.movieId).toBeUndefined();
});

test("streamed fixture names, coverage, audio and indexers describe the same releases", async () => {
  const streams = await Promise.all(["tv&id=1", "tv&id=3", "tv&tvdb=393189", "movie&tmdb=542178"].map(q => search("kind=" + q)));
  const [severance, frieren, andor, movies] = streams.map(([plan, ...events]) => {
    expect(events.at(-1).type).toBe("done");
    const rows = events.flatMap(event => event.releases ?? []);
    for (const r of rows) expect(plan.indexers).toContainEqual({ name: r.indexer, id: r.indexerId, queries: 1 });
    return rows;
  });
  const episode = severance.find(r => r.kind === "episode" && r.title.includes("1080p.ATVP"));
  expect(episode.title).toContain("Severance.S02E08.");
  expect(episode.covers).toEqual([1017]);
  expect(episode.info).toMatchObject({ title: "Severance", seasons: [2], episodes: [8], channels: "5.1", dualAudio: false });
  expect(severance.find(r => r.title.includes("GERMAN.DL")).info.dualAudio).toBe(true);
  expect(severance.find(r => r.title.includes("MULTi.VFF")).info.multi).toBe(true);
  expect(severance.find(r => r.title.includes("Multi-Subs")).info).toMatchObject({ multi: false, subtitles: ["Multi"] });
  expect(movies.find(r => r.title.includes("WEB-DL")).info).toMatchObject({ channels: "5.1", dualAudio: false });

  expect(frieren).toHaveLength(15);
  for (const r of frieren) {
    expect(r.info.title).toBe("Sousou no Frieren");
    expect(r.info.seasons).toEqual([1]);
    if (r.kind === "episode") {
      expect(r.title).toContain("Sousou.no.Frieren.S01E22.");
      expect(r.covers).toEqual([1106]);
    } else {
      expect(r.title).toContain("Sousou.no.Frieren.S01.");
      expect(r.covers).toHaveLength(28);
    }
  }
  const pack = andor.find(r => r.kind === "multi-season");
  expect(pack.title).toContain("Andor.S01-S02.");
  expect(pack.info.seasons).toEqual([1, 2]);
  expect(pack.covers).toHaveLength(24);
  expect(pack.covers).toContain(-20012);
});

test("exact episode and season searches can merge with the show stream without replacing unrelated releases", async () => {
  const [show, episodes, season] = await Promise.all(["show=1", "episodes=1000,1002", "seasons=1"].map(async scope =>
    (await search("kind=tv&id=1&" + scope)).flatMap(event => event.releases ?? [])));
  const picks = episodes.filter(r => r.kind === "episode" && r.title.endsWith("-SAMPA"));
  expect(picks).toMatchObject([
    { title: expect.stringContaining("S01E01."), covers: [1000] },
    { title: expect.stringContaining("S01E03."), covers: [1002] },
  ]);
  const pack = season.find(r => r.kind === "season");
  expect(pack.title).toContain("Severance.S01.");
  expect(episodes.find(r => r.title === pack.title).key).toBe(pack.key);
  const merged = new Map([...show, ...episodes, ...season].map(r => [r.key, r.title]));
  for (const r of [...show, ...episodes, ...season]) expect(merged.get(r.key)).toBe(r.title);
});

test("Auto skips complete seasons and queued or owned movies but permits explicit picks and upgrades", async () => {
  const tv = { kind: "tv", seriesId: 1 };
  const movie = { kind: "movie", movies: [976893, 335984, 335984] };
  const [show, season, films, upgrade, explicit, missing] = await Promise.all([
    api("/auto", { ...tv, seriesId: 2 }),
    api("/auto", { ...tv, seasons: [1] }),
    api("/auto", movie),
    api("/auto", { ...movie, upgrade: true }),
    api("/auto", { ...tv, episodeIds: [1000, 1016] }),
    api("/auto", tv),
  ]);
  for (const res of [show, season, films]) expect(res).toMatchObject({ grabs: [], message: "Nothing is missing." });
  expect(upgrade.grabs).toMatchObject([{ result: { movieId: 13 } }]);
  expect(explicit.grabs).toMatchObject([{ fills: 1, release: expect.stringContaining("Severance.S01E01.") }]);
  expect(missing.grabs).toMatchObject([{ fills: 1, release: expect.stringContaining("Severance.S02E08.") }]);

  const next = await live();
  await api("/activity/a3", undefined, "DELETE");
  expect((await next("patch")).upsert).toMatchObject([{ key: "movie:14", queued: false }]);
  await api("/activity/a1", undefined, "DELETE");
  const [retryMovie, retryShow] = await Promise.all([api("/auto", movie), api("/auto", tv)]);
  expect(retryMovie.grabs).toMatchObject([{ result: { movieId: 14 } }]);
  expect(retryShow.grabs).toMatchObject([{ fills: 2, release: expect.stringContaining("Severance.S02.") }]);
});

test("retrying the stalled season of Slow Horses leaves the next season alone", async () => {
  const retry = await api("/activity/5104e504/replace", {});
  expect(retry.grabs).toMatchObject([{ fills: 6, release: expect.stringContaining("Slow.Horses.S04.") }]);
});

test("Get missing respects episode monitoring without limiting a manual search", async () => {
  await api("/tv/1/episodes", { action: "unmonitor", episodeIds: [1017] });
  expect(await api("/tv/1")).toMatchObject({ have: 16, total: 17 });
  const show = { kind: "tv", seriesId: 1 };
  const [gaps, manual] = await Promise.all([api("/auto", { ...show, missingOnly: true }), api("/auto", show)]);
  expect(gaps.grabs).toEqual([]);
  expect(manual.grabs).toMatchObject([{ fills: 1 }]);
});

test("native files retain the verification link after leaving the queue", async () => {
  const { settings } = await api("/settings");
  settings.import.mode = "native";
  settings.import.standalone = true;
  await api("/settings", settings, "PUT");
  const { items } = await api("/verify");
  const movie = await api("/movie/13");
  const record = items.find((r) => r.hash === movie.file.downloadId);
  expect(record).toMatchObject({ source: "roarr", tmdbId: movie.tmdbId });
  expect(record.movieId).toBeUndefined();
  expect((await api(`/movie/tmdb/${movie.tmdbId}`)).file).toEqual(movie.file);
  expect(await api(`/verify/${record.hash}/dismiss`, {})).toEqual({ ...record, dismissed: true, rejected: false });
});

test("untracking a title leaves its conversions alone unless files are deleted", async () => {
  await api("/transcode/pause", {});
  await api("/movie/13", undefined, "DELETE");
  await api("/tv/1?deleteFiles=1", undefined, "DELETE");
  const st = await api("/transcode?summary=1");
  expect(st.paused).toBe(true);
  expect(st.jobs.map(j => j.id)).toEqual(["t3"]);
});
