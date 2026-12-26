import { afterEach, describe, expect, it, vi } from "vitest";
import type { ActivityItem, LibraryItem, VerifyRecord } from "./api";
import { LiveSync, applyMessage, sortLibrary, type SocketLike, type SyncState } from "./liveSync";

const item = (key: string, title: string, extra: Partial<LibraryItem> = {}): LibraryItem => ({
  key,
  kind: "tv",
  id: 1,
  title,
  monitored: true,
  have: 0,
  total: 1,
  ...extra,
});
const state = (over: Partial<SyncState> = {}): SyncState => ({ etag: "1", items: [], errors: {}, ...over });

const downloading: ActivityItem = {
  id: "a1",
  source: "sonarr",
  kind: "tv",
  title: "Severance",
  subtitle: "S02E07",
  release: "Severance.S02E07",
  status: "downloading",
  progress: 0.5,
  size: 1,
  sizeLeft: 1,
};
const checked: VerifyRecord = { hash: "c0ffee07", source: "sonarr", kind: "tv", title: "Severance", release: "Severance.S02E07", added: "2026-01-01T00:00:00Z", state: "done" };

describe("sortLibrary", () => {
  it("sorts by sort title, then title, then kind", () => {
    const a = item("tv:1", "Zeta");
    const b = item("movie:2", "alpha", { kind: "movie" });
    const c = item("tv:3", "Alpha", { sortTitle: "beta" });
    const d = item("tv:4", "Same");
    const e = item("movie:5", "Same", { kind: "movie" });
    expect(sortLibrary([a, b, c, d, e]).map((i) => i.key)).toEqual(["movie:5", "tv:4", "tv:1", "movie:2", "tv:3"]);
  });
});

describe("applyMessage", () => {
  it("replaces everything with a snapshot, in server order", () => {
    const r = applyMessage(state(), {
      type: "snapshot",
      etag: "2",
      items: [item("tv:1", "Zeta"), item("tv:2", "Alpha")],
      errors: { sonarr: "down" },
    });
    expect(r.resync).toBe(false);
    expect(r.changed).toBe(true);
    expect(r.state).toEqual({ etag: "2", items: [item("tv:2", "Alpha"), item("tv:1", "Zeta")], errors: { sonarr: "down" } });
  });

  it("keeps the copy when the server says it is current", () => {
    const s = state({ items: [item("tv:1", "Severance")] });
    expect(applyMessage(s, { type: "current", etag: "1" })).toEqual({ state: s, changed: false, resync: false });
  });

  it("resyncs when current names another etag", () => {
    const s = state();
    expect(applyMessage(s, { type: "current", etag: "2" })).toEqual({ state: s, changed: false, resync: true });
  });

  it("applies a patch on top of the copy it names", () => {
    const s = state({ items: [item("tv:1", "Severance"), item("tv:2", "The Expanse")] });
    const r = applyMessage(s, {
      type: "patch",
      from: "1",
      etag: "2",
      upsert: [item("tv:2", "The Expanse", { monitored: false }), item("tv:3", "Andor")],
      remove: ["tv:1"],
      errors: { radarr: "down" },
    });
    expect(r.resync).toBe(false);
    expect(r.state).toEqual({
      etag: "2",
      items: [item("tv:3", "Andor"), item("tv:2", "The Expanse", { monitored: false })],
      errors: { radarr: "down" },
    });
  });

  it("preserves object identity only for unchanged shelf items", () => {
    const a = item("tv:1", "Andor");
    const b = item("tv:2", "Severance");
    const r = applyMessage(state({ items: [a, b] }), {
      type: "patch",
      from: "1",
      etag: "2",
      upsert: [{ ...b, have: 1 }],
      remove: [],
      errors: {},
    });
    expect(r.state.items[0]).toBe(a);
    expect(r.state.items[1]).not.toBe(b);
    expect(r.state.items[1].have).toBe(1);
  });

  it("resyncs and keeps the copy when a patch names another etag", () => {
    const s = state({ items: [item("tv:1", "Severance")] });
    const r = applyMessage(s, { type: "patch", from: "0", etag: "2", upsert: [item("tv:2", "Andor")], remove: [], errors: {} });
    expect(r).toEqual({ state: s, changed: false, resync: true });
  });
});

describe("single-item library patches", () => {
  const patch = (items: LibraryItem[], upsert: LibraryItem[], remove: string[] = []) =>
    applyMessage(state({ items }), { type: "patch", from: "1", etag: "2", upsert, remove, errors: {} }).state.items;

  it("replaces an item in a tie without changing the previous snapshot", () => {
    const a = item("tv:1", "Andor");
    const b = item("tv:2", "Andor");
    const before = [a, b];
    const updated = { ...b, sortTitle: "Andor", have: 1 };
    const next = patch(before, [updated]);
    expect(next[0]).toBe(a);
    expect(next[1]).toBe(updated);
    expect(before).toEqual([a, b]);
    expect(b.have).toBe(0);
  });

  it("keeps prior order on either side of a tie and puts new entries last", () => {
    const a = item("tv:1", "A");
    const b = item("tv:2", "B");
    const c = item("tv:3", "C");
    const before = [a, b, c];
    const first = { ...a, sortTitle: "C" };
    const last = { ...c, title: "A" };
    const added = item("tv:4", "B");
    const movie = item("movie:5", "B", { kind: "movie" });
    expect(patch(before, [first])).toEqual([b, first, c]);
    expect(patch(before, [last])).toEqual([a, last, b]);
    expect(patch(before, [added])).toEqual([a, b, added, c]);
    expect(patch(before, [movie])).toEqual([a, movie, b, c]);
  });

  it("removes just the named key and leaves the previous array intact", () => {
    const a = item("tv:1", "Andor");
    const b = item("tv:2", "Severance");
    const before = [a, b];
    expect(patch(before, [], [a.key])).toEqual([b]);
    expect(patch(before, [], ["tv:3"])).toBe(before);
    expect(before).toEqual([a, b]);
  });

  it("matches a full stable sort over a repeatable sequence of changes", () => {
    let seed = 42;
    const random = (n: number) => {
      seed = (seed * 16807) % 2147483647;
      return seed % n;
    };
    let items: LibraryItem[] = [];
    for (let i = 0; i < 500; i++) {
      const id = random(24);
      const kind = id % 2 ? "tv" : "movie";
      const key = `${kind}:${id}`;
      const changed = item(key, String(random(5)), { kind, id, sortTitle: random(2) ? String(random(5)) : "", have: random(2) });
      const expected = new Map(items.map((it) => [it.key, it]));
      if (random(4) === 0) {
        expected.delete(key);
        items = patch(items, [], [key]);
      } else {
        expected.set(key, changed);
        items = patch(items, [changed]);
      }
      expect(items).toEqual(sortLibrary([...expected.values()]));
    }
  });
});

class FakeSocket implements SocketLike {
  onopen: (() => void) | null = null;
  onmessage: ((e: { data: unknown }) => void) | null = null;
  onclose: (() => void) | null = null;
  onerror: (() => void) | null = null;
  closed = false;

  constructor(readonly url: string) {}

  close() {
    this.closed = true;
  }
  open() {
    this.onopen?.();
  }
  message(msg: unknown) {
    this.onmessage?.({ data: JSON.stringify(msg) });
  }
  fail() {
    this.onclose?.();
  }
}

function setup() {
  const sockets: FakeSocket[] = [];
  const states: SyncState[] = [];
  const statuses: string[] = [];
  const synced = vi.fn();
  const activity = vi.fn();
  const verify = vi.fn();
  const appStatus = vi.fn();
  const requests = vi.fn();
  const sync = new LiveSync({
    initial: state({ items: [item("tv:1", "Severance")] }),
    url: (since) => `/live?since=${since}`,
    createSocket: (url) => {
      const s = new FakeSocket(url);
      sockets.push(s);
      return s;
    },
    onState: (s) => states.push(s),
    onSync: synced,
    onActivity: activity,
    onVerify: verify,
    onAppStatus: appStatus,
    onRequests: requests,
    onStatus: (s) => statuses.push(s),
  });
  return { sync, sockets, states, statuses, synced, activity, verify, appStatus, requests };
}

describe("LiveSync", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("connects with the held etag, goes live, and applies a snapshot", () => {
    const { sync, sockets, states, synced } = setup();
    sync.start();
    expect(sockets[0].url).toBe("/live?since=1");
    sockets[0].open();
    expect(sync.status).toBe("connecting");
    sockets[0].message({ type: "snapshot", etag: "2", items: [item("tv:2", "Andor")], errors: {} });
    expect(sync.status).toBe("live");
    expect(states.at(-1)).toEqual(state({ etag: "2", items: [item("tv:2", "Andor")] }));
    expect(synced).toHaveBeenCalled();
  });

  it("counts a current answer as a sync without changing the copy", () => {
    const { sync, sockets, states, synced } = setup();
    sync.start();
    sockets[0].open();
    sockets[0].message({ type: "current", etag: "1" });
    expect(states).toEqual([]);
    expect(synced).toHaveBeenCalledOnce();
  });

  it("keeps the array on an error-only patch and reconnects with its new etag", () => {
    const { sync, sockets, states } = setup();
    sync.start();
    const before = sync.state.items;
    const etag = '"0123456789abcdef"';
    sockets[0].message({ type: "patch", from: "1", etag, upsert: [], remove: [], errors: { sonarr: "down" } });
    expect(states[0].items).toBe(before);
    expect(states[0].errors).toEqual({ sonarr: "down" });
    sockets[0].message({ type: "patch", from: "1", etag: "3", upsert: [], remove: [], errors: {} });
    expect(sockets[1].url).toBe(`/live?since=${etag}`);
  });

  it("reconnects at once with the held etag when a patch does not follow it", () => {
    const { sync, sockets } = setup();
    sync.start();
    sockets[0].open();
    sockets[0].message({ type: "patch", from: "0", etag: "2", upsert: [], remove: [], errors: {} });
    expect(sockets[0].closed).toBe(true);
    expect(sockets).toHaveLength(2);
    expect(sockets[1].url).toBe("/live?since=1");
    expect(sync.status).toBe("connecting");
  });

  it("backs off and retries with a growing wait", () => {
    vi.useFakeTimers();
    const { sync, sockets, statuses } = setup();
    sync.start();
    sockets[0].fail();
    expect(statuses.at(-1)).toBe("backoff");
    vi.advanceTimersByTime(999);
    expect(sockets).toHaveLength(1);
    vi.advanceTimersByTime(1);
    expect(sockets).toHaveLength(2);
    sockets[1].fail();
    vi.advanceTimersByTime(1999);
    expect(sockets).toHaveLength(2);
    vi.advanceTimersByTime(1);
    expect(sockets).toHaveLength(3);
  });

  it("caps the wait at 30 seconds and resets it after a connection", () => {
    vi.useFakeTimers();
    const { sync, sockets } = setup();
    sync.start();
    for (let i = 0; i < 6; i++) {
      sockets.at(-1)!.fail();
      vi.advanceTimersByTime(30_000);
    }
    expect(sockets).toHaveLength(7);
    sockets.at(-1)!.fail();
    vi.advanceTimersByTime(29_999);
    expect(sockets).toHaveLength(7);
    vi.advanceTimersByTime(1);
    expect(sockets).toHaveLength(8);
    sockets.at(-1)!.open();
    sockets.at(-1)!.message({ type: "current", etag: "1" });
    sockets.at(-1)!.fail();
    vi.advanceTimersByTime(999);
    expect(sockets).toHaveLength(8);
    vi.advanceTimersByTime(1);
    expect(sockets).toHaveLength(9);
  });

  it("reconnects now when woken during backoff", () => {
    vi.useFakeTimers();
    const { sync, sockets } = setup();
    sync.start();
    sockets[0].fail();
    sync.wake();
    expect(sockets).toHaveLength(2);
    vi.advanceTimersByTime(1000);
    expect(sockets).toHaveLength(2);
  });

  it("goes live from a missed patch and keeps applying changes after reconnect", () => {
    vi.useFakeTimers();
    const { sync, sockets, synced } = setup();
    sync.start();
    sockets[0].fail();
    sync.wake();
    expect(sockets[1].url).toBe("/live?since=1");
    const show = item("tv:2", "Andor");
    sockets[1].message({ type: "patch", from: "1", etag: "2", upsert: [show], remove: ["tv:1"], errors: { radarr: "down" } });
    expect(sync.status).toBe("live");
    expect(synced).toHaveBeenCalledWith(state({ etag: "2", items: [show], errors: { radarr: "down" } }));
    sockets[1].message({ type: "patch", from: "2", etag: "3", upsert: [], remove: [], errors: {} });
    expect(sync.state).toEqual(state({ etag: "3", items: [show] }));
  });

  it("shows a local edit until the server's next change, then resyncs", () => {
    const { sync, sockets, states } = setup();
    sync.start();
    sockets[0].open();
    sockets[0].message({ type: "snapshot", etag: "1", items: [item("tv:1", "Severance")], errors: {} });
    sync.patch(["tv:1"], { monitored: false });
    expect(states.at(-1)?.items[0].monitored).toBe(false);
    expect(states.at(-1)?.etag).toBe("");
    sockets[0].message({ type: "patch", from: "1", etag: "2", upsert: [item("tv:2", "Andor")], remove: [], errors: {} });
    expect(sockets).toHaveLength(2);
    expect(sockets[1].url).toBe("/live?since=");
    sockets[1].message({ type: "snapshot", etag: "2", items: [item("tv:1", "Severance")], errors: {} });
    expect(sync.state).toEqual(state({ etag: "2", items: [item("tv:1", "Severance")] }));
  });

  it("delivers the feeds without touching the library copy", () => {
    const { sync, sockets, states, synced, activity, verify, appStatus, requests } = setup();
    sync.start();
    sockets[0].open();
    sockets[0].message({ type: "snapshot", etag: "1", items: [item("tv:1", "Severance")], errors: {} });
    const before = sync.state;
    states.length = 0;
    synced.mockClear();

    sockets[0].message({ type: "activity", items: [downloading], errors: { sonarr: "down" } });
    sockets[0].message({ type: "verify", enabled: true, items: [checked] });
    const status = { version: "1", importMode: "native", standalone: true, library: { tv: "roarr", movie: "roarr" }, seerrAutoFetch: true, languages: ["English"] };
    sockets[0].message({ type: "status", ...status });
    sockets[0].message({ type: "requests", pending: 3 });
    sockets[0].message({ type: "requests", pending: null });

    expect(activity).toHaveBeenCalledWith([downloading], { sonarr: "down" });
    expect(verify).toHaveBeenCalledWith([checked]);
    expect(appStatus).toHaveBeenCalledWith(status);
    expect(requests.mock.calls).toEqual([[3], [null]]);
    expect(sync.state).toBe(before);
    expect(states).toEqual([]);
    expect(synced).not.toHaveBeenCalled();
    expect(sync.status).toBe("live");
  });

  it("does not go live on a feed message alone", () => {
    const { sync, sockets, synced, activity } = setup();
    sync.start();
    sockets[0].open();
    sockets[0].message({ type: "activity", items: [downloading], errors: {} });
    expect(activity).toHaveBeenCalledOnce();
    expect(sync.status).toBe("connecting");
    expect(synced).not.toHaveBeenCalled();
  });
});
