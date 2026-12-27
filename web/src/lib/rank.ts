import type { DiscoverItem, LibraryItem } from "./api";
import { fold } from "./format";

// Live patches replace changed items. Reuse the other names across patches,
// and keep them in library order so each keystroke only needs one lookup.
const byItem = new WeakMap<LibraryItem, string[]>();
const byLibrary = new WeakMap<LibraryItem[], string[][]>();

export function foldedTitles(item: LibraryItem): string[] {
  let titles = byItem.get(item);
  if (!titles) {
    titles = item.aliases?.length ? [item.title, ...item.aliases].map(fold) : [fold(item.title)];
    byItem.set(item, titles);
  }
  return titles;
}

type Hit = { score: number; item: LibraryItem };
const byRank = (a: Hit, b: Hit) => b.score - a.score || a.item.title.localeCompare(b.item.title);

/** Ranks library hits: exact > prefix > word prefix > substring > all words. */
export function rankLibrary(items: LibraryItem[], q: string, limit?: number): LibraryItem[] {
  const f = fold(q);
  if (!f || limit === 0) return [];
  const wordPrefix = " " + f;
  const words = f.split(" ");
  let titles = byLibrary.get(items);
  if (!titles) {
    titles = items.map(foldedTitles);
    byLibrary.set(items, titles);
  }

  const hits: Hit[] = [];
  for (let i = 0; i < items.length; i++) {
    let score = 0;
    for (const title of titles[i]) {
      if (title === f) {
        score = 100;
        break;
      }
      if (score === 80) continue;
      const pos = title.indexOf(f);
      if (pos === 0) score = 80;
      else if (pos > 0) score = Math.max(score, title.includes(wordPrefix) ? 60 : 40);
      else if (!score && words.length > 1 && words.every((w) => title.includes(w))) score = 25;
    }
    if (!score) continue;
    const hit = { score, item: items[i] };
    if (limit === undefined) {
      hits.push(hit);
      continue;
    }
    let at = hits.length;
    while (at > 0 && byRank(hit, hits[at - 1]) < 0) at--;
    if (at < limit) {
      hits.splice(at, 0, hit);
      if (hits.length > limit) hits.pop();
    }
  }
  if (limit === undefined) hits.sort(byRank);
  return hits.map((hit) => hit.item);
}

export function libraryHref(it: Pick<LibraryItem, "kind" | "id">): string {
  return `/${it.kind}/${it.id}`;
}

export function discoverHref(r: DiscoverItem): string {
  if (r.inLibrary && r.libraryId) return `/${r.kind}/${r.libraryId}`;
  if (r.kind === "movie") return `/movie/tmdb/${r.tmdbId}`;
  return `/tv/tvdb/${r.tvdbId ?? 0}${r.tmdbId ? `?tmdb=${r.tmdbId}` : ""}`;
}
