// Port of internal/release/plan.go so the "best plan" can update live as
// indexers answer, without a round trip. Keep the constants in sync.

export interface Option {
  key: string;
  score: number;
  rejected: boolean;
  covers: number[];
}

export interface Pick {
  key: string;
  fills: number[];
  extras: number;
}

export interface Plan {
  picks: Pick[];
  missing: number[];
}

export const PER_GRAB = 8.0;
export const WASTE_FACTOR = 0.35;

interface RankedOption {
  index: number;
  count: number;
  extras: number;
  rate: number;
}

function planRate(score: number, count: number, extras: number) {
  return (score * count - WASTE_FACTOR * score * extras - PER_GRAB) / count;
}

function better(a: RankedOption, b: RankedOption) {
  if (a.rate !== b.rate) return a.rate > b.rate;
  if (a.count !== b.count) return a.count > b.count;
  return a.index < b.index;
}

function siftDown(heap: RankedOption[], i: number) {
  while (2 * i + 1 < heap.length) {
    let child = 2 * i + 1;
    if (child + 1 < heap.length && better(heap[child + 1], heap[child])) child++;
    if (!better(heap[child], heap[i])) break;
    [heap[i], heap[child]] = [heap[child], heap[i]];
    i = child;
  }
}

export function planEpisodes(wanted: number[], opts: Option[]): Plan {
  const remaining = new Set(wanted);
  const used = new Set<string>();
  const picks: Pick[] = [];
  if (!remaining.size) return { picks, missing: [] };

  // Extras stay fixed and fills can only shrink. Each rate is an upper
  // bound, so only the leader of the max-heap needs to be checked again.
  const heap: RankedOption[] = [];
  for (let index = 0; index < opts.length; index++) {
    const o = opts[index];
    if (o.rejected || o.score <= 0) continue;
    let count = 0;
    for (const id of o.covers) if (remaining.has(id)) count++;
    if (!count) continue;
    const extras = o.covers.length - count;
    const rate = planRate(o.score, count, extras);
    if (rate <= 0) continue;
    const candidate = { index, count, extras, rate };
    if (remaining.size === 1 && heap.length) {
      if (better(candidate, heap[0])) heap[0] = candidate;
    } else {
      heap.push(candidate);
    }
  }
  for (let i = Math.floor(heap.length / 2) - 1; i >= 0; i--) siftDown(heap, i);

  while (remaining.size && heap.length && heap[0].rate > 0) {
    const best = heap[0];
    const o = opts[best.index];
    const fills = used.has(o.key) ? [] : o.covers.filter((id) => remaining.has(id));
    if (fills.length > 0 && fills.length < best.count) {
      best.count = fills.length;
      best.rate = planRate(o.score, best.count, best.extras);
      siftDown(heap, 0);
      continue;
    }
    if (fills.length > 0) {
      used.add(o.key);
      for (const id of fills) remaining.delete(id);
      picks.push({ key: o.key, fills, extras: best.extras });
    }
    heap[0] = heap[heap.length - 1];
    heap.pop();
    siftDown(heap, 0);
  }
  return { picks, missing: [...remaining].sort((a, b) => a - b) };
}
