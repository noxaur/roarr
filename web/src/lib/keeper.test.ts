import { describe, expect, it } from "vitest";
import { ARR_KEEPERS, appNames } from "./keeper";

describe("appNames", () => {
  it("joins the distinct apps", () => {
    expect(appNames(ARR_KEEPERS)).toBe("Sonarr and Radarr");
    expect(appNames(ARR_KEEPERS, ["movie"])).toBe("Radarr");
    expect(appNames({ tv: "roarr", movie: "roarr" })).toBe("roarr");
    expect(appNames({ tv: "roarr", movie: "radarr" })).toBe("roarr and Radarr");
  });
});
