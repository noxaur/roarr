import { afterEach, describe, expect, it, vi } from "vitest";
import type { LibraryItem } from "./api";
import type { SyncState } from "./liveSync";
import { forgetLocalCopy, lastMe, rememberMe, snapshotWriter, type Me } from "./store";

const account = { authMode: "jellyfin", authenticated: true, user: "sam" };
const item: LibraryItem = { kind: "tv", key: "tv:1", id: 1, title: "Andor", monitored: true, have: 0, total: 1 };
const shelf = { etag: "1", items: [item], errors: {} };

function overQuota(): never {
  throw new DOMException("full", "QuotaExceededError");
}

function setup(me: Me = account) {
  vi.useFakeTimers();
  const storage = new Map<string, string>();
  const setItem = vi.fn((key: string, value: string) => storage.set(key, value));
  vi.stubGlobal("localStorage", { getItem: (key: string) => storage.get(key) ?? null, setItem, removeItem: (key: string) => storage.delete(key) });
  const idle: (() => void)[] = [];
  vi.stubGlobal("window", { requestIdleCallback: (flush: () => void) => idle.push(flush) });
  rememberMe(me);
  setItem.mockClear();
  const writer = snapshotWriter(me.user);
  const flush = () => {
    vi.runAllTimers();
    idle.shift()!();
  };
  const save = (s: SyncState = shelf) => {
    writer.schedule(s);
    flush();
  };
  return { writer, idle, flush, save, setItem };
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("library snapshot", () => {
  it("queues the first save immediately and coalesces patches across idle periods", () => {
    const { writer, idle, flush, setItem } = setup();
    writer.schedule(shelf);
    expect(idle).toHaveLength(1);
    expect(setItem).not.toHaveBeenCalled();
    flush();
    expect(setItem).toHaveBeenCalledWith("roarr.library", JSON.stringify(shelf));

    for (let i = 0; i < 16; i++) {
      writer.schedule({ ...shelf, etag: String(i) });
      vi.advanceTimersByTime(95);
      expect(idle).toHaveLength(0);
    }
    vi.advanceTimersByTime(105);
    expect(idle).toHaveLength(1);
    const latest = { etag: "", items: [{ ...item, monitored: false }], errors: { sonarr: "down" } };
    writer.schedule(latest);
    expect(idle).toHaveLength(1);
    flush();
    expect(setItem).toHaveBeenCalledTimes(2);
    expect(setItem).toHaveBeenLastCalledWith("roarr.library", JSON.stringify(latest));
  });

  it("persists progress during a continuous stream even when the tab never goes idle", () => {
    const { writer, save, setItem } = setup();
    save();
    vi.stubGlobal("window", {
      requestIdleCallback: (cb: () => void, opts?: IdleRequestOptions) => {
        if (opts?.timeout) setTimeout(cb, opts.timeout);
      },
    });
    for (let i = 1; i <= 25; i++) {
      writer.schedule({ ...shelf, etag: String(i) });
      vi.advanceTimersByTime(100);
    }
    expect(setItem).toHaveBeenCalledTimes(2);
    expect(JSON.parse(localStorage.getItem("roarr.library")!).etag).toBe("25");
  });

  it("uses a timer without idle callbacks and saves sparse edits when authentication is disabled", () => {
    const { writer, setItem } = setup({ authMode: "none", authenticated: true });
    vi.stubGlobal("window", {});
    writer.schedule(shelf);
    writer.schedule({ ...shelf, etag: "2" });
    vi.runAllTimers();
    expect(setItem).toHaveBeenCalledOnce();
    expect(JSON.parse(localStorage.getItem("roarr.library")!).etag).toBe("2");
    for (const etag of ["3", "4"]) {
      writer.schedule({ ...shelf, etag });
      vi.advanceTimersByTime(420);
      expect(JSON.parse(localStorage.getItem("roarr.library")!).etag).toBe(etag);
    }
  });

  it("discards a delayed save when the store closes", () => {
    const { writer, save, idle, setItem } = setup();
    save();
    writer.schedule({ ...shelf, etag: "2" });
    writer.cancel();
    vi.runAllTimers();
    expect(idle).toHaveLength(0);
    expect(setItem).toHaveBeenCalledOnce();
  });

  it("discards a queued save when the store closes", () => {
    const { writer, flush, setItem } = setup();
    writer.schedule(shelf);
    writer.cancel();
    flush();
    expect(setItem).not.toHaveBeenCalled();
  });

  it("cannot restore a signed-out shelf, even after the same user signs back in", () => {
    const { writer, flush, save } = setup();
    save();
    writer.schedule(shelf);
    forgetLocalCopy();
    expect(lastMe()).toBeNull();
    rememberMe(account);
    flush();
    expect(localStorage.getItem("roarr.library")).toBeNull();
  });

  it("keeps the cached shelf for the same user and clears it on an account switch", () => {
    const { writer, flush, save } = setup();
    save();
    rememberMe(account);
    expect(localStorage.getItem("roarr.library")).toBe(JSON.stringify(shelf));
    rememberMe({ ...account, user: "jo" });
    expect(localStorage.getItem("roarr.library")).toBeNull();
    writer.schedule(shelf);
    snapshotWriter("jo").schedule({ ...shelf, etag: "new" });
    flush();
    expect(JSON.parse(localStorage.getItem("roarr.library")!).etag).toBe("new");
    flush();
    expect(JSON.parse(localStorage.getItem("roarr.library")!).etag).toBe("new");
  });

  it("checks for an account change in another tab before saving", () => {
    const { writer, flush } = setup();
    writer.schedule(shelf);
    localStorage.setItem("roarr.me", JSON.stringify({ ...account, user: "jo" }));
    flush();
    expect(localStorage.getItem("roarr.library")).toBeNull();
  });

  it("skips encoding after a quota failure until the shelf shrinks, then resumes normal saves", () => {
    const { save, setItem } = setup();
    const encode = vi.fn(() => item);
    const full = { ...shelf, items: [{ ...item, toJSON: encode }] };
    setItem.mockImplementationOnce(overQuota);
    save(full);
    save(full);
    save({ ...full, items: [...full.items, { ...item, id: 2, key: "tv:2" }] });
    expect(encode).toHaveBeenCalledOnce();
    expect(setItem).toHaveBeenCalledOnce();
    save({ ...shelf, items: [] });
    save(full);
    expect(setItem).toHaveBeenCalledTimes(3);
    expect(localStorage.getItem("roarr.library")).toBe(JSON.stringify(shelf));
  });

  it("retries the same count after a minute and does not back off for other errors", () => {
    const { save, setItem } = setup();
    setItem.mockImplementationOnce(overQuota);
    save();
    vi.advanceTimersByTime(60_000);
    setItem.mockImplementationOnce(() => {
      throw new DOMException("blocked", "SecurityError");
    });
    save();
    save();
    expect(setItem).toHaveBeenCalledTimes(3);
    expect(localStorage.getItem("roarr.library")).toBe(JSON.stringify(shelf));
  });
});
