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
  const storage = new Map<string, string>();
  const setItem = vi.fn((key: string, value: string) => storage.set(key, value));
  vi.stubGlobal("localStorage", { getItem: (key: string) => storage.get(key) ?? null, setItem, removeItem: (key: string) => storage.delete(key) });
  const idle: (() => void)[] = [];
  vi.stubGlobal("window", { requestIdleCallback: (flush: () => void) => idle.push(flush) });
  rememberMe(me);
  setItem.mockClear();
  const writer = snapshotWriter(me.user);
  const flush = () => idle.shift()!();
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
  it("saves the latest whole state once per idle period, including an optimistic edit", () => {
    const { writer, idle, flush, setItem } = setup();
    writer.schedule(shelf);
    expect(setItem).not.toHaveBeenCalled();
    flush();
    expect(setItem).toHaveBeenCalledWith("roarr.library", JSON.stringify(shelf));

    const latest = { etag: "", items: [{ ...item, monitored: false }], errors: { sonarr: "down" } };
    for (let i = 0; i < 50; i++) writer.schedule({ ...shelf, etag: String(i) });
    writer.schedule(latest);
    expect(idle).toHaveLength(1);
    flush();
    expect(setItem).toHaveBeenCalledTimes(2);
    expect(setItem).toHaveBeenLastCalledWith("roarr.library", JSON.stringify(latest));
  });

  it("uses a timer without idle callbacks and saves when authentication is disabled", () => {
    vi.useFakeTimers();
    const { writer, setItem } = setup({ authMode: "none", authenticated: true });
    vi.stubGlobal("window", {});
    writer.schedule(shelf);
    writer.schedule({ ...shelf, etag: "2" });
    vi.runAllTimers();
    expect(setItem).toHaveBeenCalledOnce();
    expect(JSON.parse(localStorage.getItem("roarr.library")!).etag).toBe("2");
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
    expect(localStorage.getItem("roarr.library")).toBeNull();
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
    vi.useFakeTimers();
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
