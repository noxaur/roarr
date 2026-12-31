import { describe, expect, it } from "vitest";
import type { VerifySettings } from "./api";
import { badPathPairs, countChanges, setVerifyMode, verifyMode, withTakeover } from "./settings";

it("keeps the takeover and unsaved edits together on the next save", () => {
  const saved = { import: { mode: "arr" }, qbittorrent: { url: "" } };
  const current = { import: { mode: "native", standalone: true }, qbittorrent: { url: "http://qbit", username: "found" } };
  const draft = { import: { ...saved.import, tvRoot: "/tv" }, qbittorrent: { url: "", username: "edited", password: "new" } };
  expect(withTakeover(saved, saved, current)).toEqual(current);
  expect(withTakeover(draft, saved, current)).toEqual({
    import: { ...current.import, tvRoot: "/tv" },
    qbittorrent: { url: "http://qbit", username: "edited", password: "new" },
  });
});

describe("verify mode", () => {
  it("reads the tri-state", () => {
    expect(verifyMode({})).toBe("auto");
    expect(verifyMode({ enabled: null })).toBe("auto");
    expect(verifyMode({ enabled: true })).toBe("on");
    expect(verifyMode({ enabled: false })).toBe("off");
  });
  it("auto drops the key so the server sees it unset, and keeps the other fields", () => {
    const v: VerifySettings = { enabled: false, pathMap: "/a=/b" };
    setVerifyMode(v, "auto");
    expect(JSON.parse(JSON.stringify(v))).toEqual({ pathMap: "/a=/b" });
    setVerifyMode(v, "off");
    expect(v).toEqual({ pathMap: "/a=/b", enabled: false });
  });
});

describe("badPathPairs", () => {
  it("accepts well-formed maps and blanks", () => {
    expect(badPathPairs(undefined)).toEqual([]);
    expect(badPathPairs("")).toEqual([]);
    expect(badPathPairs("/downloads=/data/downloads, D:\\Torrents=/torrents,")).toEqual([]);
  });
  it("names the entries the server ignores", () => {
    expect(badPathPairs("/a=/b,/c;=/d\n/e=;/f=/g=h")).toEqual(["/c", "=/d", "/e="]);
  });
});

describe("countChanges", () => {
  it("counts leaves, including a key going from unset to false", () => {
    const a = { verify: {}, import: { mode: "arr" } };
    const b = { verify: { enabled: false }, import: { mode: "native" } };
    expect(countChanges(a, b)).toBe(2);
    expect(countChanges(a, structuredClone(a))).toBe(0);
  });
});
