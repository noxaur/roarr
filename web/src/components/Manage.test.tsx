import { renderToStaticMarkup } from "react-dom/server";
import { expect, it } from "vitest";
import { removeTitlePrompt } from "./Manage";

it.each([["roarr", "Film"], ["Sonarr and roarr", 2]] as const)("warns about unfinished downloads when removing titles from %s", (app, title) => {
  const prompt = removeTitlePrompt(app, title, true);
  expect(renderToStaticMarkup(prompt.body)).toContain("removal also deletes unfinished downloads and their data");
  expect(prompt.options?.map((o) => o.id)).toEqual(["files", "torrent"]);
  expect(prompt.options?.[1].label).toContain("finished torrents");
});

it("keeps native download options out of arr removals", () => {
  const prompt = removeTitlePrompt("Radarr", "Film", false, "/movies/Film");
  expect(renderToStaticMarkup(prompt.body)).not.toContain("downloads");
  expect(prompt.options).toMatchObject([{ id: "files", hint: "/movies/Film" }]);
});
