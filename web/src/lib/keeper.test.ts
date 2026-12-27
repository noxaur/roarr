import { describe, expect, it } from "vitest";
import { ARR_KEEPERS, appNames, titleKeepers } from "./keeper";

it("recognizes native titles before the first live status", () => {
  const movie = { kind: "movie" as const, key: "movie:5", id: 5, source: "roarr", title: "Film", monitored: true, have: 1, total: 1 };
  expect(titleKeepers([movie])).toEqual({ tv: "sonarr", movie: "roarr" });
});

describe("appNames", () => {
  it("joins the distinct apps", () => {
    expect(appNames(ARR_KEEPERS)).toBe("Sonarr and Radarr");
    expect(appNames(ARR_KEEPERS, ["movie"])).toBe("Radarr");
    expect(appNames({ tv: "roarr", movie: "roarr" })).toBe("roarr");
    expect(appNames({ tv: "roarr", movie: "radarr" })).toBe("roarr and Radarr");
  });
});
