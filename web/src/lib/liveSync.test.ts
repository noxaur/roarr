import { afterEach, describe, expect, it, vi } from "vitest";
import type { ActivityItem, LibraryItem, VerifyRecord } from "./api";
import { cached, peek, put } from "./cache";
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

describe("library patches", () => {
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

  function tiedLibrary(groupSize: number) {
    let reads = 0;
    const before = Array.from({ length: 512 }, (_, i) => ({
      ...item(`tv:${i}`, String(Math.floor(i / groupSize)).padStart(3, "0")),
      get sortTitle() {
        reads++;
        return "";
      },
    }));
    return { before, reads: () => reads };
  }

  it("updates a small batch among ties without reading every sort title", () => {
    const { before, reads } = tiedLibrary(2);
    const first = { ...before[0], monitored: false };
    const last = { ...before[511], have: 1 };
    const next = patch(before, [{ ...last, have: 0 }, first, last]);
    expect(reads()).toBeLessThan(before.length);
    expect(next[0]).toBe(first);
    expect(next[1]).toBe(before[1]);
    expect(next[510]).toBe(before[510]);
    expect(next[511]).toBe(last);
    expect(before[0].monitored).toBe(true);
    expect(before[511].have).toBe(0);
  });

  it("does not rescan a long tie for every upsert", () => {
    const { before, reads } = tiedLibrary(512);
    const upsert = before.slice(-32).map((i) => ({ ...i, have: 1 }));
    const next = patch(before, upsert);
    expect(reads()).toBeLessThan(before.length * 3);
    expect(next).toEqual([...before.slice(0, -32), ...upsert]);
  });

  it("uses the original tie order when a later edit moves or adds a title", () => {
    const a = item("tv:1", "A");
    const b = item("tv:2", "B");
    const c = item("tv:3", "C");
    const before = [a, b, c];
    const changed = { ...b, have: 1 };
    const first = { ...a, sortTitle: "B" };
    const last = { ...c, title: "B" };
    const added = item("tv:4", "B");
    expect(patch(before, [changed, last, first])).toEqual([first, changed, last]);
    expect(patch(before, [changed, added])).toEqual([a, changed, added, c]);
    expect(patch(before, [changed, first], [b.key])).toEqual([first, c]);
    expect(before).toEqual([a, b, c]);
  });

  it("keeps one row per key when a batch follows a snapshot with duplicates", () => {
    const a = item("tv:1", "A");
    const b = item("tv:2", "B");
    const other = item("tv:1", "C");
    const updated = { ...a, have: 1 };
    expect(patch([a, b, other], [b, updated])).toEqual([updated, b]);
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

function setup(initial = state({ items: [item("tv:1", "Severance")] })) {
  const sockets: FakeSocket[] = [];
  const states: SyncState[] = [];
  const previews: LibraryItem[][] = [];
  const statuses: string[] = [];
  const synced = vi.fn();
  const activity = vi.fn();
  const verify = vi.fn();
  const appStatus = vi.fn();
  const requests = vi.fn();
  const sync = new LiveSync({
    initial,
    url: (since) => `/live?since=${since}`,
    createSocket: (url) => {
      const s = new FakeSocket(url);
      sockets.push(s);
      return s;
    },
    onState: (s) => states.push(s),
    onPreview: (items) => previews.push(items),
    onSync: synced,
    onActivity: activity,
    onVerify: verify,
    onAppStatus: appStatus,
    onRequests: requests,
    onStatus: (s) => statuses.push(s),
  });
  return { sync, sockets, states, previews, statuses, synced, activity, verify, appStatus, requests };
}

describe("LiveSync", () => {
  it("discards cached and in-flight titles when a library disappears", async () => {
    const { sync, sockets } = setup();
    sync.start();
    put("tv:1", "old");
    put("settings", "saved");
    const loading = cached("tvdb:42:0", async () => "old");
    sockets[0].message({ type: "patch", from: "1", etag: "2", upsert: [], remove: ["tv:1"], errors: {} });
    await loading;
    expect(peek("tv:1")).toBeUndefined();
    expect(peek("tvdb:42:0")).toBeUndefined();
    expect(peek("settings")).toBe("saved");
    sync.destroy();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it("keeps an early service preview editable and separate from the sorted batches", () => {
    const { sync, sockets, states, previews, synced } = setup(state({ etag: "" }));
    sync.start();
    const ws = sockets[0];
    const titles = Array.from({ length: 11 }, (_, i) => item(`tv:${i}`, `Show ${String(i).padStart(2, "0")}`));
    ws.message({ type: "preview", items: [titles[7], titles[1]] });
    expect(previews[0]).toEqual([titles[1], titles[7]]);
    sync.patch(["tv:7"], { monitored: false });
    ws.message({ type: "batch", offset: 0, items: titles.slice(0, 4) });
    expect(previews.at(-1)).toEqual([...titles.slice(0, 4), { ...titles[7], monitored: false }]);
    ws.message({ type: "batch", offset: 4, items: titles.slice(4, 10) });
    expect(previews.at(-1)).toEqual(titles.slice(0, 10).with(7, { ...titles[7], monitored: false }));
    expect(sync.status).toBe("connecting");
    expect(sync.state).toEqual(state({ etag: "" }));
    expect(states).toEqual([]);
    expect(synced).not.toHaveBeenCalled();
    ws.message({ type: "batch", offset: 10, items: titles.slice(10), etag: "2", errors: {} });
    expect(states).toEqual([state({ etag: "2", items: titles })]);
    expect(synced).toHaveBeenCalledOnce();
  });

  it("drops early edits on disconnect and replaces a withdrawn preview with a small first patch", () => {
    const { sync, sockets, previews, states } = setup(state({ etag: "" }));
    const show = item("tv:1", "Show");
    sync.start();
    sockets[0].message({ type: "preview", items: [show] });
    sync.patch([show.key], { monitored: false });
    sockets[0].fail();
    expect(previews.at(-1)).toEqual([]);
    sync.wake();
    expect(sockets[1].url).toBe("/live?since=");
    sockets[1].message({ type: "preview", items: [show] });
    expect(previews.at(-1)).toEqual([show]);
    put(show.key, "old");
    sockets[1].message({ type: "preview", items: [] });
    expect(previews.at(-1)).toEqual([]);
    expect(peek(show.key)).toBeUndefined();
    expect(states).toEqual([]);
    sockets[1].message({ type: "patch", from: "", etag: "2", upsert: [], remove: [], errors: { radarr: "down" } });
    expect(states).toEqual([state({ etag: "2", errors: { radarr: "down" } })]);
  });

  it("shows growing prefixes on a cold shelf and commits only the complete server copy", () => {
    const { sync, sockets, states, previews, synced, activity } = setup(state({ etag: "" }));
    sync.start();
    const titles = Array.from({ length: 9 }, (_, i) => item(`tv:${i}`, `Show ${i}`));
    const ws = sockets[0];
    ws.message({ type: "batch", offset: 0, items: titles.slice(0, 1) });
    expect(previews[0]).toEqual([titles[0]]);
    sync.patch(["tv:0"], { monitored: false });
    ws.message({ type: "activity", items: [downloading], errors: {} });
    expect(activity).toHaveBeenCalledWith([downloading], {});
    for (let offset = 1; offset < 8; offset++) ws.message({ type: "batch", offset, items: [titles[offset]] });
    expect(previews.map((p) => p.length)).toEqual([1, 1, 2, 4, 8]);
    expect(previews.at(-1)?.[0].monitored).toBe(false);
    expect(sync.status).toBe("connecting");
    expect(sync.state).toEqual(state({ etag: "" }));
    expect(states).toHaveLength(0);
    expect(synced).not.toHaveBeenCalled();

    ws.message({ type: "batch", offset: 8, items: [titles[8]], etag: "2", errors: { radarr: "down" } });
    expect(states).toEqual([state({ etag: "2", items: titles, errors: { radarr: "down" } })]);
    expect(synced).toHaveBeenCalledOnce();
    expect(sync.status).toBe("live");
    ws.message({ type: "patch", from: "2", etag: "3", upsert: [], remove: ["tv:0"], errors: {} });
    expect(sync.state).toEqual(state({ etag: "3", items: titles.slice(1) }));
  });

  it("keeps a stale shelf visible through a failed refresh and swaps it once on retry", () => {
    const { sync, sockets, states, previews, synced } = setup();
    sync.start();
    const held = sync.state;
    const a = item("tv:2", "Andor");
    const b = item("tv:3", "Beacon");
    sockets[0].message({ type: "preview", items: [a] });
    sockets[0].message({ type: "batch", offset: 0, items: [a] });
    sockets[0].fail();
    sync.wake();
    expect(sockets[1].url).toBe("/live?since=1");
    sockets[1].message({ type: "batch", offset: 0, items: [a] });
    expect(sync.state).toBe(held);
    expect(states).toEqual([]);
    expect(previews).toEqual([]);
    expect(synced).not.toHaveBeenCalled();
    sockets[1].message({ type: "batch", offset: 1, items: [b], etag: "2", errors: {} });
    expect(states).toEqual([state({ etag: "2", items: [a, b] })]);
  });

  it("keeps browser title order across UTF-8 batch boundaries, local edits and completion", () => {
    const { sync, sockets, previews } = setup(state({ etag: "" }));
    sync.start();
    const ws = sockets[0];
    const a = item("tv:1", "Ａ");
    const b = item("tv:2", "🅰");
    ws.message({ type: "batch", offset: 0, items: [a] });
    sync.patch([a.key], { monitored: false });
    ws.message({ type: "batch", offset: 1, items: [b] });
    expect(previews.at(-1)).toEqual([b, { ...a, monitored: false }]);
    ws.message({ type: "batch", offset: 2, items: [item("tv:3", "🦊")], etag: "2", errors: {} });
    expect(sync.state.items.map((i) => i.key)).toEqual(["tv:2", "tv:3", "tv:1"]);
  });

  it("applies a streamed patch once, preserving unchanged titles and removing only named keys", () => {
    const keep = item("tv:1", "Severance");
    const gone = item("tv:2", "Expanse");
    const updated = item("tv:3", "Andor");
    const added = item("tv:4", "Beacon");
    const { sync, sockets, states, previews } = setup(state({ items: [keep, gone, { ...updated, monitored: false }] }));
    sync.start();
    const ws = sockets[0];
    ws.message({ type: "current", etag: "1" });
    ws.message({ type: "batch", offset: 0, items: [updated] });
    expect(previews).toEqual([]);
    expect(states).toEqual([]);
    expect(sync.state.etag).toBe("1");
    ws.message({ type: "batch", offset: 1, items: [added], from: "1", remove: [gone.key], etag: "2", errors: { radarr: "down" } });
    expect(states).toEqual([state({ items: [updated, added, keep], etag: "2", errors: { radarr: "down" } })]);
    expect(sync.state.items[2]).toBe(keep);
  });

  it("resyncs when a streamed patch omits an optimistic edit", () => {
    const { sync, sockets, states, previews } = setup();
    sync.start();
    sockets[0].message({ type: "batch", offset: 0, items: [item("tv:2", "Andor")] });
    sync.patch(["tv:1"], { monitored: false });
    sockets[0].message({ type: "batch", offset: 1, items: [item("tv:3", "Beacon")], from: "1", etag: "2", remove: [], errors: {} });
    expect(sockets[1].url).toBe("/live?since=");
    expect(previews).toEqual([]);
    expect(states).toHaveLength(1);
    expect(sync.state.items[0].monitored).toBe(false);
  });

  it.each(["disconnect", "gap", "malformed", "destroy"])("discards an unfinished preview on %s and ignores late events", (failure) => {
    const { sync, sockets, states, previews, synced } = setup(state({ etag: "" }));
    sync.start();
    const ws = sockets[0];
    const late = ws.onmessage!;
    const a = item("tv:1", "Andor");
    ws.message({ type: "batch", offset: 0, items: [a] });
    if (failure === "destroy") sync.destroy();
    if (failure === "disconnect") ws.fail();
    if (failure === "gap") ws.message({ type: "batch", offset: 2, items: [a], etag: "bad" });
    if (failure === "malformed") late({ data: '{"type":"batch",' });
    late({ data: JSON.stringify({ type: "batch", offset: 1, items: [a], etag: "late" }) });
    expect(previews).toEqual([[a], []]);
    expect(states).toEqual([]);
    expect(synced).not.toHaveBeenCalled();
    expect(ws.closed).toBe(true);
    if (failure !== "destroy") {
      sync.wake();
      expect(sockets[1].url).toBe("/live?since=");
      sockets[1].message({ type: "snapshot", items: [], etag: "3", errors: {} });
      expect(sync.state).toEqual(state({ etag: "3" }));
    }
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

  it("discards stale title details when a reconnect replays missed edits without removals", async () => {
    const a = item("tv:1", "Andor", { tvdbId: 42 });
    const b = item("tv:2", "Beacon", { id: 2 });
    const { sync, sockets } = setup(state({ items: [a, b] }));
    sync.start();
    sockets[0].message({ type: "current", etag: "1" });
    put(a.key, a);
    put("settings", "saved");
    const loading = cached("tvdb:42:0", async () => a);
    sockets[0].fail();
    sync.wake();
    const updated = { ...a, monitored: false };
    sockets[1].message({ type: "patch", from: "1", etag: "3", upsert: [updated, { ...b, have: 1 }], remove: [], errors: {} });
    await loading;
    expect(sync.state.items[0]).toEqual(updated);
    expect(peek(a.key)).toBeUndefined();
    expect(peek("tvdb:42:0")).toBeUndefined();
    expect(peek("settings")).toBe("saved");
    sync.destroy();
  });

  it("keeps warm title details on current and error-only reconnects and ordinary live updates", () => {
    const { sync, sockets } = setup();
    sync.start();
    put("movie:5", "warm");
    sockets[0].message({ type: "current", etag: "1" });
    sockets[0].message({ type: "patch", from: "1", etag: "2", upsert: [item("tv:1", "New")], remove: [], errors: {} });
    sockets[0].fail();
    sync.wake();
    sockets[1].message({ type: "patch", from: "2", etag: "3", upsert: [], remove: [], errors: { radarr: "down" } });
    expect(peek("movie:5")).toBe("warm");
    sync.destroy();
  });

  it("confirms successive edits on the same socket and takes the full server row even on disagreement", async () => {
    const a = item("tv:1", "Andor");
    const b = item("tv:2", "Beacon");
    const { sync, sockets, states, synced } = setup(state({ items: [a, b] }));
    sync.start();
    const ws = sockets[0];
    const updated = { ...a, monitored: false, have: 1 };
    sync.patch(["tv:gone"], { monitored: false });
    expect(sync.state.etag).toBe("1");
    put(a.key, "old");
    const loading = cached("tvdb:42:0", async () => "old");
    sync.patch([a.key, "tv:gone"], { monitored: false });
    ws.message({ type: "patch", from: "1", etag: "2", upsert: [updated], remove: [], errors: {} });
    await loading;
    expect(peek(a.key)).toBeUndefined();
    expect(peek("tvdb:42:0")).toBeUndefined();
    expect(sync.state).toEqual(state({ etag: "2", items: [updated, b] }));
    expect(sync.state.items[1]).toBe(b);

    sync.patch([a.key], { monitored: true });
    const renamed = { ...updated, title: "Z" };
    ws.message({ type: "patch", from: "2", etag: "3", upsert: [renamed], remove: [], errors: { radarr: "down" } });
    expect(sockets).toHaveLength(1);
    expect(states.map((s) => s.etag)).toEqual(["", "2", "", "3"]);
    expect(synced).toHaveBeenLastCalledWith(state({ etag: "3", items: [b, renamed], errors: { radarr: "down" } }));
    sync.destroy();
  });

  it("accepts a complete streamed patch covering several edits by upsert or removal", () => {
    const a = item("tv:1", "Andor");
    const b = item("tv:2", "Beacon");
    const c = item("tv:3", "C");
    const { sync, sockets, states } = setup(state({ items: [a, b] }));
    sync.start();
    sync.patch([a.key], { monitored: false });
    const updated = { ...a, monitored: false };
    sockets[0].message({ type: "batch", offset: 0, items: [updated] });
    sync.patch([b.key], { monitored: false });
    expect(states.map((s) => s.etag)).toEqual(["", ""]);
    sockets[0].message({ type: "batch", offset: 1, items: [c], from: "1", etag: "2", remove: [b.key], errors: {} });
    expect(sockets).toHaveLength(1);
    expect(sync.state).toEqual(state({ etag: "2", items: [updated, c] }));
  });

  it("requests a snapshot when only one of several edited titles changed on the server", () => {
    const a = item("tv:1", "Andor");
    const b = item("tv:2", "Beacon");
    const { sync, sockets, synced } = setup(state({ items: [a, b] }));
    sync.start();
    sync.patch([a.key], { monitored: false });
    sync.patch([b.key], { monitored: false });
    sync.patch([b.key], { monitored: true });
    const updated = { ...a, monitored: false };
    sockets[0].message({ type: "patch", from: "1", etag: "2", upsert: [updated], remove: [], errors: {} });
    expect(synced).not.toHaveBeenCalled();
    expect(sync.state.etag).toBe("");
    expect(sockets[1].url).toBe("/live?since=");
    sockets[1].message({ type: "snapshot", etag: "2", items: [updated, b], errors: {} });
    expect(sync.state).toEqual(state({ etag: "2", items: [updated, b] }));
  });

  it("requires the pre-edit etag even if the patch covers the edited key", () => {
    const { sync, sockets, synced } = setup();
    sync.start();
    sync.patch(["tv:1"], { monitored: false });
    sockets[0].message({ type: "patch", from: "0", etag: "2", upsert: [], remove: ["tv:1"], errors: {} });
    expect(synced).not.toHaveBeenCalled();
    expect(sockets[1].url).toBe("/live?since=");
  });

  it("shows a local edit until an unrelated change forces a resync", () => {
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

  it("replaces an optimistic shelf with the first patch after a cold restart", () => {
    const { sync, sockets, states, previews } = setup();
    sync.start();
    sync.patch(["tv:1"], { monitored: false });
    put("tv:1", "old");
    sockets[0].fail();
    sync.wake();
    expect(sockets[1].url).toBe("/live?since=");
    const items = [item("tv:2", "Andor", { id: 2 })];
    sockets[1].message({ type: "preview", items });
    expect(previews).toEqual([]);
    sockets[1].message({ type: "patch", from: "", etag: "2", upsert: items, remove: [], errors: {} });
    expect(states.at(-1)).toEqual(state({ etag: "2", items }));
    expect(peek("tv:1")).toBeUndefined();
    sockets[1].message({ type: "current", etag: "2" });
    expect(sync.state.items).toEqual(items);
    sync.destroy();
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
    sockets[0].message({ type: "verify", enabled: false, items: [checked] });
    const status = { version: "1", importMode: "native", standalone: true, library: { tv: "roarr", movie: "roarr" }, seerrAutoFetch: true, languages: ["English"] };
    sockets[0].message({ type: "status", ...status });
    sockets[0].message({ type: "requests", pending: 3 });
    sockets[0].message({ type: "requests", pending: null });

    expect(activity).toHaveBeenCalledWith([downloading], { sonarr: "down" });
    expect(verify).toHaveBeenNthCalledWith(1, [checked], true);
    expect(verify).toHaveBeenNthCalledWith(2, [checked], false);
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
