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

const MAX_PLAN_EPISODES = 10;

// Scores are in tenths and an extra costs 7/20 of a score. As in Go,
// compute in 1/200 points so decimal ties and the zero cutoff are exact.
function planGain(score: number, count: number, extras: number) {
  return score * 10 * (20 * count - 7 * extras) - 8 * 200;
}

export function planRate(score: number, count: number, extras: number) {
  return planGain(score, count, extras) / count / 200;
}

interface RankedOption {
  index: number;
  count: number;
  extras: number;
  rate: number;
}

// Go compares UTF-8 strings in code point order. JS compares UTF-16 units.
const surrogate = /[\uD800-\uDBFF]/;
function keyBefore(a: string, b: string) {
  if (!surrogate.test(a) && !surrogate.test(b)) return a < b;
  for (let i = 0; i < a.length && i < b.length; i++) {
    if (a[i] !== b[i]) return a.codePointAt(i)! < b.codePointAt(i)!;
  }
  return a.length < b.length;
}

function compareCovers(a: number[], b: number[]) {
  for (let i = 0; i < Math.min(a.length, b.length); i++) {
    if (a[i] !== b[i]) return a[i] - b[i];
  }
  return a.length - b.length;
}

function better(a: RankedOption, b: RankedOption, opts: Option[]) {
  if (a.rate !== b.rate) return a.rate > b.rate;
  if (a.count !== b.count) return a.count > b.count;
  const x = opts[a.index], y = opts[b.index];
  if (x.score !== y.score) return x.score > y.score;
  if (x.key !== y.key) return keyBefore(x.key, y.key);
  return compareCovers(x.covers, y.covers) < 0;
}

function siftDown(heap: RankedOption[], i: number, opts: Option[]) {
  if (i >= heap.length) return;
  const item = heap[i];
  while (2 * i + 1 < heap.length) {
    let child = 2 * i + 1;
    if (child + 1 < heap.length && better(heap[child + 1], heap[child], opts)) child++;
    if (!better(heap[child], item, opts)) break;
    heap[i] = heap[child];
    i = child;
  }
  heap[i] = item;
}

export function planEpisodes(wanted: number[], opts: Option[]): Plan {
  return planWithHeap(wanted, opts, true);
}

function planWithHeap(wanted: number[], opts: Option[], compact: boolean): Plan {
  const remaining = new Set(wanted);
  const one = remaining.size === 1;
  // Variants with identical covers lose fills together. The first ID and
  // length give a likely match, then check the entire cover list.
  const slots = compact && remaining.size > MAX_PLAN_EPISODES ? new Array<Map<number, number>>() : undefined;
  const used = new Set<string>();
  const picks: Pick[] = [];
  if (!remaining.size) return { picks, missing: [] };

  // Extras stay fixed and fills can only shrink. Each rate is an upper
  // bound, so only the leader of the max-heap needs to be checked again.
  const heap: RankedOption[] = [];
  let hasPack = false;
  for (let index = 0; index < opts.length; index++) {
    const o = opts[index];
    if (o.rejected || o.score <= 0) continue;
    let count = 0;
    for (const id of o.covers) if (one ? id === wanted[0] : remaining.has(id)) count++;
    if (!count) continue;
    const extras = o.covers.length - count;
    const rate = planRate(o.score, count, extras);
    if (rate <= 0) continue;
    hasPack ||= count > 1;
    const candidate = { index, count, extras, rate };
    if (one && heap.length) {
      if (better(candidate, heap[0], opts)) heap[0] = candidate;
      continue;
    }
    if (slots) {
      const group = slots[o.covers.length] ??= new Map<number, number>();
      const pos = group.get(o.covers[0]);
      if (pos !== undefined && compareCovers(o.covers, opts[heap[pos].index].covers) === 0) {
        if (better(candidate, heap[pos], opts)) heap[pos] = candidate;
        continue;
      }
      group.set(o.covers[0], heap.length);
    }
    heap.push(candidate);
  }
  for (let i = Math.floor(heap.length / 2) - 1; i >= 0; i--) siftDown(heap, i, opts);

  // Skip a winning full pack and bound the search to 1,024 masks.
  const search = hasPack && remaining.size <= MAX_PLAN_EPISODES && heap.length > 1 && heap[0].count < remaining.size
    ? smallPlanSearch(wanted, opts, heap) : undefined;
  let value = 0;
  while (remaining.size && heap.length && heap[0].rate > 0) {
    const best = heap[0];
    const o = opts[best.index];
    const fills = o.covers.filter((id) => remaining.has(id));
    if (used.has(o.key)) {
      // Conflicting keys can make a runner-up necessary.
      if (slots && fills.length) return planWithHeap(wanted, opts, false);
      fills.length = 0;
    }
    if (fills.length > 0 && fills.length < best.count) {
      best.count = fills.length;
      best.rate = planRate(o.score, best.count, best.extras);
      siftDown(heap, 0, opts);
      continue;
    }
    if (fills.length > 0) {
      used.add(o.key);
      value += planGain(o.score, fills.length, best.extras);
      for (const id of fills) remaining.delete(id);
      picks.push({ key: o.key, fills, extras: best.extras });
    }
    heap[0] = heap[heap.length - 1];
    heap.pop();
    siftDown(heap, 0, opts);
  }
  const plan = { picks, missing: [...remaining].sort((a, b) => a - b) };
  return search ? improvePlan(search, opts, plan, value) : plan;
}

function popcount(mask: number) {
  let count = 0;
  for (; mask; mask &= mask - 1) count++;
  return count;
}

interface Choice extends RankedOption {
  mask: number;
}

interface PlanSearch {
  bit: Map<number, number>;
  available: number;
  packs: Choice[];
  singles: Choice[];
}

// Collapse variants before bounding the number of distinct alternatives.
function smallPlanSearch(wanted: number[], opts: Option[], heap: RankedOption[]): PlanSearch | undefined {
  const bit = new Map<number, number>();
  for (const id of wanted) if (!bit.has(id)) bit.set(id, 1 << bit.size);
  const keys = new Set<string>();
  const unique = new Map<number, Choice>();
  for (const c of heap) {
    const o = opts[c.index];
    let mask = 0;
    for (const id of o.covers) mask |= bit.get(id) ?? 0;
    if (keys.has(o.key) || popcount(mask) !== c.count) return;
    keys.add(o.key);
    // Extras distinguish packs, but a single's rate never changes.
    const group = c.count === 1 ? mask : mask | (c.extras << bit.size);
    const old = unique.get(group);
    if (!old || better(c, old, opts)) {
      unique.set(group, { ...c, mask });
      if (unique.size > 32) return;
    }
  }
  if (unique.size < 2) return;
  const packs: Choice[] = [], singles: Choice[] = [];
  let available = 0;
  for (const c of unique.values()) {
    available |= c.mask;
    if (c.count === 1) singles.push(c);
    else packs.push(c);
  }
  for (const choices of [packs, singles]) {
    choices.sort((a, b) => better(a, b, opts) ? -1 : better(b, a, opts) ? 1 : 0);
  }
  return { bit, available, packs, singles };
}

// Keep every greedy fill and at least its total net value. Within that
// budget prefer more coverage, then fewer grabs, then higher value.
function improvePlan({ bit, available, packs, singles }: PlanSearch, opts: Option[], greedy: Plan, floor: number) {
  let required = (1 << bit.size) - 1;
  for (const id of greedy.missing) required &= ~bit.get(id)!;

  // Singles can wait until the first pack covering them. For any fixed
  // count before that pack the strongest singles give the best value.
  function firstSingle(mask: number) {
    for (const s of singles) if (s.mask & mask) return s.mask;
    return 0;
  }
  const choices = [...packs, ...singles];
  type Path = { prev?: Path; pick?: Choice; filled: number; grabs: number; value: number };
  const best = new Array<Path | undefined>(1 << bit.size);
  let winner: Path | undefined;
  let most = 0;
  let frontier: Path[] = [{ filled: 0, grabs: 0, value: 0 }];
  while (frontier.length) {
    const next: Path[] = [];
    for (const p of frontier) {
      let nextSingles = firstSingle(~p.filled);
      for (const c of choices) {
        const added = c.mask & ~p.filled;
        if (!added) continue;
        if (c.count > 1) nextSingles |= firstSingle(added);
        else if (!(added & nextSingles)) continue;
        const filled = p.filled | added;
        const gain = planGain(opts[c.index].score, popcount(added), c.extras);
        if (gain <= 0) continue;
        const value = p.value + gain;
        let q = best[filled];
        if (q && q.value >= value) continue;
        if (!q || q.grabs !== p.grabs + 1) {
          q = { filled, grabs: p.grabs + 1, value };
          best[filled] = q;
          next.push(q);
        }
        q.prev = p;
        q.pick = c;
        q.value = value;
      }
    }
    for (const p of next) {
      if (p.value < floor || (p.filled & required) !== required) continue;
      const coverage = popcount(p.filled);
      if (!winner || coverage > most || (coverage === most && p.grabs === winner.grabs && p.value > winner.value)) {
        winner = p;
        most = coverage;
      }
    }
    if (winner && winner.filled === available) break;
    frontier = next;
  }
  if (!winner || (winner.filled === required && winner.grabs === greedy.picks.length && winner.value === floor)) return greedy;

  const missing = greedy.missing.filter((id) => !(winner.filled & bit.get(id)!));
  const picks = new Array<Pick>(winner.grabs);
  for (let p = winner; p.prev; p = p.prev) {
    const o = opts[p.pick!.index];
    const added = p.filled ^ p.prev.filled;
    const fills = o.covers.filter((id) => added & (bit.get(id) ?? 0));
    picks[p.grabs - 1] = { key: o.key, fills, extras: p.pick!.extras };
  }
  return { picks, missing };
}
