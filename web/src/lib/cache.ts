// A small in-memory cache for API reads. Pages render what is cached at once
// and revalidate in the background; hovering a link fills the cache before
// the click, so most page changes need no network wait at all.

interface Entry<T> {
  at: number;
  value?: T;
  promise?: Promise<T>;
  edits?: ((value: T) => T)[];
}

const entries = new Map<string, Entry<unknown>>();
const MAX = 200;

export function peek<T>(key: string, maxAge = Infinity): T | undefined {
  return valueWithin(entries.get(key) as Entry<T> | undefined, maxAge);
}

function valueWithin<T>(entry: Entry<T> | undefined, maxAge: number) {
  if (entry && Date.now() - entry.at < maxAge) return entry.value;
}

/**
 * Resolves the value for a key. A value younger than maxAge comes from the
 * cache. A forced read supersedes any request already in flight.
 */
export function cached<T>(key: string, load: () => Promise<T>, maxAge = 0, fresh = false): Promise<T> {
  const e = entries.get(key) as Entry<T> | undefined;
  if (!fresh) {
    if (e?.promise) return e.promise;
    const value = valueWithin(e, maxAge);
    if (value !== undefined) return Promise.resolve(value);
  }
  const promise = load().then(
    (value) => {
      const cur = entries.get(key) as Entry<T> | undefined;
      if (cur?.promise === promise) {
        for (const edit of cur.edits ?? []) value = edit(value);
        put(key, value);
      }
      return value;
    },
    (err) => {
      const cur = entries.get(key);
      if (cur?.promise === promise) {
        if (cur.value === undefined) entries.delete(key);
        else entries.set(key, { at: cur.at, value: cur.value });
      }
      throw err;
    },
  );
  entries.set(key, { at: e?.at ?? 0, value: e?.value, promise });
  return promise;
}

/** Stores a value, for example the answer to a forced reload. */
export function put<T>(key: string, value: T) {
  entries.delete(key);
  entries.set(key, { at: Date.now(), value });
  // Oldest first: Map keeps insertion order.
  while (entries.size > MAX) entries.delete(entries.keys().next().value!);
}

/** Preserve the age of cached data and apply saved edits to reads already in flight. */
export function updateCached<T>(prefix: string, edit: (value: T) => T) {
  for (const [key, raw] of entries) {
    if (!key.startsWith(prefix)) continue;
    const entry = raw as Entry<T>;
    if (entry.value !== undefined) entry.value = edit(entry.value);
    if (entry.promise) (entry.edits ??= []).push(edit);
  }
}

/** Drops every key that starts with the prefix. */
export function forget(prefix: string) {
  for (const k of [...entries.keys()]) if (k.startsWith(prefix)) entries.delete(k);
}

export function forgetTitles() {
  for (const prefix of ["tv:", "tvdb:", "movie:", "tmdb:", "discover:"]) forget(prefix);
}
