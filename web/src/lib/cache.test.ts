import { describe, expect, it, vi } from "vitest";
import { cached, forget, peek, put } from "./cache";

describe("cached", () => {
  it("can withhold expired discovery results while retaining the cached value", () => {
    const now = vi.spyOn(Date, "now").mockReturnValue(100);
    try {
      put("term", "old");
      now.mockReturnValue(109);
      expect(peek("term", 10)).toBe("old");
      now.mockReturnValue(110);
      expect(peek("term", 10)).toBeUndefined();
      expect(peek("term")).toBe("old");
    } finally {
      now.mockRestore();
    }
  });

  it("shares one request between callers and keeps the answer", async () => {
    const load = vi.fn(() => Promise.resolve(1));
    const [a, b] = await Promise.all([cached("a", load, 1000), cached("a", load, 1000)]);
    expect([a, b]).toEqual([1, 1]);
    expect(load).toHaveBeenCalledTimes(1);
    expect(peek("a")).toBe(1);
    await cached("a", load, 1000);
    expect(load).toHaveBeenCalledTimes(1);
  });

  it("loads again when the value is older than maxAge, and keeps the old value meanwhile", async () => {
    put("b", "old");
    let resolve!: (v: string) => void;
    const p = cached("b", () => new Promise<string>((r) => (resolve = r)), -1);
    expect(peek("b")).toBe("old");
    resolve("new");
    expect(await p).toBe("new");
    expect(peek("b")).toBe("new");
  });

  it("keeps the last good value when a reload fails, and forgets a failed first load", async () => {
    put("c", "good");
    await expect(cached("c", () => Promise.reject(new Error("x")), -1)).rejects.toThrow("x");
    expect(peek("c")).toBe("good");
    await expect(cached("d", () => Promise.reject(new Error("x")))).rejects.toThrow("x");
    expect(peek("d")).toBeUndefined();
    expect(await cached("d", async () => "retry")).toBe("retry");
  });

  it("does not let a late read replace a save or undo invalidation", async () => {
    const old = cached("settings", async () => "old");
    const search = cached("discover:old", async () => "old");
    put("settings", "saved");
    forget("discover:");
    expect(await Promise.all([old, search])).toEqual(["old", "old"]);
    expect(peek("settings")).toBe("saved");
    expect(peek("discover:old")).toBeUndefined();
  });

  it("keeps the forced refresh when an earlier hover finishes last", async () => {
    let resolve!: (value: string) => void;
    const hover = cached("movie:2", () => new Promise<string>((r) => (resolve = r)));
    const refresh = cached("movie:2", async () => "new", 15_000, true);
    resolve("old");
    expect(await Promise.all([hover, refresh])).toEqual(["old", "new"]);
    expect(peek("movie:2")).toBe("new");
  });

  it("forgets by prefix", () => {
    put("discover:a", 1);
    put("discover:b", 2);
    put("tv:1", 3);
    forget("discover:");
    expect([peek("discover:a"), peek("discover:b")]).toEqual([undefined, undefined]);
    expect(peek("tv:1")).toBe(3);
  });
});
