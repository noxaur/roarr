import { once } from "node:events";
import { expect, test } from "vitest";
import { server } from "./server.mjs";

test("removed titles cannot publish stale library updates", async () => {
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  try {
    const base = `http://127.0.0.1:${server.address().port}/api`;
    for (const path of ["/tv/1", "/movie/11"]) {
      const url = base + path;
      expect((await fetch(url, { method: "DELETE" })).status).toBe(200);
      if (path.startsWith("/tv/")) {
        const body = JSON.stringify({ action: "monitor", episodeIds: [1000] });
        expect((await fetch(url + "/episodes", { method: "POST", body })).status).toBe(404);
      }
      expect((await fetch(url)).status).toBe(404);
      expect((await fetch(url, { method: "DELETE" })).status).toBe(404);
    }
  } finally {
    server.close();
  }
});
