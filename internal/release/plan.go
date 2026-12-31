package release

import (
	"math/bits"
	"slices"
	"sort"
)

// Option is a candidate release from the planner's point of view.
type Option struct {
	Key      string // stable identifier of the release
	Score    float64
	Rejected bool
	Covers   []int // episode IDs
}

// Pick is one release chosen by the planner and the wanted episodes it
// is responsible for.
type Pick struct {
	Key    string `json:"key"`
	Fills  []int  `json:"fills"`
	Extras int    `json:"extras"` // episodes it brings that were not wanted
}

// Plan is the planner's answer: which releases to grab and which wanted
// episodes nothing could satisfy.
type Plan struct {
	Picks   []Pick `json:"picks"`
	Missing []int  `json:"missing"`
}

const maxPlanEpisodes = 10

// Scores come in tenths and an extra costs 7/20 of a score.
// Work in 1/200 points so decimal ties and the zero cutoff are exact.
func planGain(score float64, count, extras int) float64 {
	return score*10*float64(20*count-7*extras) - 8*200
}

type rankedOption struct {
	index, count, extras int
	rate                 float64
}

func planRate(score float64, count, extras int) float64 {
	return planGain(score, count, extras) / float64(count) / 200
}

func (a rankedOption) better(b rankedOption, opts []Option) bool {
	if a.rate != b.rate {
		return a.rate > b.rate
	}
	if a.count != b.count {
		return a.count > b.count
	}
	x, y := &opts[a.index], &opts[b.index]
	if x.Score != y.Score {
		return x.Score > y.Score
	}
	if x.Key != y.Key {
		return x.Key < y.Key
	}
	return slices.Compare(x.Covers, y.Covers) < 0
}

func siftDown(heap []rankedOption, i int, opts []Option) {
	if i >= len(heap) {
		return
	}
	item := heap[i]
	for 2*i+1 < len(heap) {
		child := 2*i + 1
		if child+1 < len(heap) && heap[child+1].better(heap[child], opts) {
			child++
		}
		if !heap[child].better(item, opts) {
			break
		}
		heap[i] = heap[child]
		i = child
	}
	heap[i] = item
}

// PlanEpisodes starts with the best value per new episode. For small
// selections with competing packs it also compares whole plans.
func PlanEpisodes(wanted []int, opts []Option) Plan {
	return planEpisodes(wanted, opts, true)
}

func planEpisodes(wanted []int, opts []Option, compact bool) Plan {
	remaining := intSet(wanted)
	if len(remaining) == 0 {
		return Plan{}
	}

	// Variants with identical covers lose fills together. On large shows
	// look up a likely match cheaply, then check the entire cover list.
	type span struct{ first, size int }
	var heap []rankedOption
	var slots map[span]int
	one := len(remaining) == 1
	if compact && len(remaining) > maxPlanEpisodes {
		slots = make(map[span]int, len(remaining))
		heap = make([]rankedOption, 0, min(len(opts), 2*len(remaining)))
	} else if !one {
		heap = make([]rankedOption, 0, len(opts))
	}
	hasPack := false
	for i, o := range opts {
		if o.Rejected || o.Score <= 0 {
			continue
		}
		count := 0
		if one {
			for _, id := range o.Covers {
				if id == wanted[0] {
					count++
				}
			}
		} else {
			for _, id := range o.Covers {
				if remaining[id] {
					count++
				}
			}
		}
		if count == 0 {
			continue
		}
		extras := len(o.Covers) - count
		rate := planRate(o.Score, count, extras)
		if rate <= 0 {
			continue
		}
		hasPack = hasPack || count > 1
		candidate := rankedOption{index: i, count: count, extras: extras, rate: rate}
		if one && len(heap) > 0 {
			if candidate.better(heap[0], opts) {
				heap[0] = candidate
			}
			continue
		}
		if slots != nil {
			group := span{o.Covers[0], len(o.Covers)}
			if pos, ok := slots[group]; ok && slices.Equal(o.Covers, opts[heap[pos].index].Covers) {
				if candidate.better(heap[pos], opts) {
					heap[pos] = candidate
				}
				continue
			}
			slots[group] = len(heap)
		}
		heap = append(heap, candidate)
	}
	for i := len(heap)/2 - 1; i >= 0; i-- {
		siftDown(heap, i, opts)
	}

	// A leader that fills everything already maximizes both value and
	// coverage in one grab. Otherwise bound the search to 1,024 masks.
	var search *planSearch
	if hasPack && len(remaining) <= maxPlanEpisodes && len(heap) > 1 && heap[0].count < len(remaining) {
		search = smallPlanSearch(wanted, opts, heap)
	}
	// Extras stay fixed and fills can only shrink. Each rate is an upper
	// bound, so only the leader of the max-heap needs to be checked again.
	used := make(map[string]bool)
	var value float64
	var plan Plan
	for len(remaining) > 0 && len(heap) > 0 && heap[0].rate > 0 {
		best := &heap[0]
		o := opts[best.index]
		var fills []int
		if !used[o.Key] {
			for _, id := range o.Covers {
				if remaining[id] {
					fills = append(fills, id)
				}
			}
		} else if slots != nil && slices.ContainsFunc(o.Covers, func(id int) bool { return remaining[id] }) {
			// Conflicting keys can make a runner-up necessary.
			return planEpisodes(wanted, opts, false)
		}
		if len(fills) > 0 && len(fills) < best.count {
			best.count = len(fills)
			best.rate = planRate(o.Score, best.count, best.extras)
			siftDown(heap, 0, opts)
			continue
		}
		if len(fills) > 0 {
			used[o.Key] = true
			value += planGain(o.Score, len(fills), best.extras)
			for _, id := range fills {
				delete(remaining, id)
			}
			plan.Picks = append(plan.Picks, Pick{Key: o.Key, Fills: fills, Extras: best.extras})
		}
		heap[0] = heap[len(heap)-1]
		heap = heap[:len(heap)-1]
		siftDown(heap, 0, opts)
	}
	for id := range remaining {
		plan.Missing = append(plan.Missing, id)
	}
	sort.Ints(plan.Missing)
	if search != nil {
		return search.improve(opts, plan, value)
	}
	return plan
}

type planChoice struct {
	rankedOption
	mask int
}

type planSearch struct {
	bit            map[int]int
	available      int
	packs, singles []planChoice
}

// Only distinct alternatives count towards the work limit. A lower scoring
// release with the same fills and extras can never win, even after overlap.
func smallPlanSearch(wanted []int, opts []Option, heap []rankedOption) *planSearch {
	s := &planSearch{bit: make(map[int]int)}
	for _, id := range wanted {
		if s.bit[id] == 0 {
			s.bit[id] = 1 << len(s.bit)
		}
	}
	keys := make(map[string]bool, len(heap))
	type group struct{ mask, extras int }
	unique := make(map[group]planChoice)
	for _, c := range heap {
		o := opts[c.index]
		mask := 0
		for _, id := range o.Covers {
			mask |= s.bit[id]
		}
		// One mask identifies all continuations only for unique keys and
		// set coverage. Keep the heap's semantics for other inputs.
		if keys[o.Key] || bits.OnesCount(uint(mask)) != c.count {
			return nil
		}
		keys[o.Key] = true
		g := group{mask, c.extras}
		if c.count == 1 {
			g.extras = 0 // A single's rate never changes.
		}
		if old, ok := unique[g]; !ok || c.better(old.rankedOption, opts) {
			unique[g] = planChoice{c, mask}
			if len(unique) > 32 {
				return nil
			}
		}
	}
	if len(unique) < 2 {
		return nil
	}
	for _, c := range unique {
		s.available |= c.mask
		if c.count == 1 {
			s.singles = append(s.singles, c)
		} else {
			s.packs = append(s.packs, c)
		}
	}
	for _, choices := range [][]planChoice{s.packs, s.singles} {
		sort.Slice(choices, func(i, j int) bool { return choices[i].better(choices[j].rankedOption, opts) })
	}
	return s
}

// Keep every greedy fill and at least its total net value. Within that
// budget prefer more coverage, then fewer grabs, then higher value.
func (s *planSearch) improve(opts []Option, greedy Plan, floor float64) Plan {
	required := 1<<len(s.bit) - 1
	for _, id := range greedy.Missing {
		required &^= s.bit[id]
	}

	// Singles can wait until just before the first pack covering them.
	// For any fixed number of singles before that pack, its charge and
	// remaining count are fixed, so take the strongest singles first.
	firstSingle := func(mask int) int {
		for _, single := range s.singles {
			if single.mask&mask != 0 {
				return single.mask
			}
		}
		return 0
	}
	choices := append(s.packs, s.singles...)

	// Visit one grab count at a time. At the same fills, a prefix with
	// higher value and no more grabs has the same continuations.
	type path struct {
		prev          *path
		pick          *planChoice
		filled, grabs int
		value         float64
	}
	best := make([]*path, 1<<len(s.bit))
	var winner *path
	most := 0
	for frontier := []*path{{}}; len(frontier) > 0; {
		var next []*path
		for _, p := range frontier {
			nextSingles := firstSingle(^p.filled)
			for i := range choices {
				c := &choices[i]
				added := c.mask &^ p.filled
				if added == 0 {
					continue
				}
				if c.count > 1 {
					nextSingles |= firstSingle(added)
				} else if added&nextSingles == 0 {
					continue
				}
				filled := p.filled | added
				gain := planGain(opts[c.index].Score, bits.OnesCount(uint(added)), c.extras)
				if gain <= 0 {
					continue
				}
				value := p.value + gain
				q := best[filled]
				if q != nil && q.value >= value {
					continue
				}
				if q == nil || q.grabs != p.grabs+1 {
					q = &path{filled: filled, grabs: p.grabs + 1}
					best[filled] = q
					next = append(next, q)
				}
				q.prev, q.pick, q.value = p, c, value
			}
		}
		for _, p := range next {
			if p.value < floor || p.filled&required != required {
				continue
			}
			// Later layers always cost more grabs.
			coverage := bits.OnesCount(uint(p.filled))
			if winner == nil || coverage > most || coverage == most && p.grabs == winner.grabs && p.value > winner.value {
				winner, most = p, coverage
			}
		}
		if winner != nil && winner.filled == s.available {
			break
		}
		frontier = next
	}
	if winner == nil || winner.filled == required && winner.grabs == len(greedy.Picks) && winner.value == floor {
		return greedy
	}
	plan := Plan{Picks: make([]Pick, winner.grabs)}
	for _, id := range greedy.Missing {
		if winner.filled&s.bit[id] == 0 {
			plan.Missing = append(plan.Missing, id)
		}
	}
	for p := winner; p.prev != nil; p = p.prev {
		o := opts[p.pick.index]
		pick := Pick{Key: o.Key, Extras: p.pick.extras}
		for _, id := range o.Covers {
			if s.bit[id]&(p.filled^p.prev.filled) != 0 {
				pick.Fills = append(pick.Fills, id)
			}
		}
		plan.Picks[p.grabs-1] = pick
	}
	return plan
}
