import { once } from "node:events";
import { request } from "node:http";
import { expect, test } from "vitest";
import { server } from "./server.mjs";

test("removing a title invalidates pending updates and its discovery link", async () => {
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  try {
    const base = `http://127.0.0.1:${server.address().port}/api`;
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
  } finally {
    server.close();
  }
});
