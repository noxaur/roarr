import { once } from "node:events";
import { request } from "node:http";
import { beforeEach, expect, test, vi } from "vitest";

let server, base;
beforeEach(async () => {
  vi.resetModules();
  ({ server } = await import("./server.mjs"));
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  base = `http://127.0.0.1:${server.address().port}/api`;
  return () => server.close();
});

async function api(path, body, method = body ? "POST" : "GET") {
  const res = await fetch(base + path, { method, body: JSON.stringify(body) });
  expect(res.ok, path).toBe(true);
  return res.json();
}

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
