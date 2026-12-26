package release

import "sort"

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

const (
	// perGrab is the score cost of every extra release in a plan. It makes
	// one season pack beat ten equivalent singles, while a clearly better
	// single (by more than ~perGrab points) still wins.
	perGrab = 8.0
	// wasteFactor is how much of an episode's value an unwanted episode
	// in a pack costs (bandwidth, disk, duplicate files).
	wasteFactor = 0.35
)

type rankedOption struct {
	index, count, extras int
	rate                 float64
}

func planRate(score float64, count, extras int) float64 {
	n := float64(count)
	return (score*n - wasteFactor*score*float64(extras) - perGrab) / n
}

func (a rankedOption) better(b rankedOption) bool {
	if a.rate != b.rate {
		return a.rate > b.rate
	}
	if a.count != b.count {
		return a.count > b.count
	}
	return a.index < b.index
}

func siftDown(heap []rankedOption, i int) {
	for 2*i+1 < len(heap) {
		child := 2*i + 1
		if child+1 < len(heap) && heap[child+1].better(heap[child]) {
			child++
		}
		if !heap[child].better(heap[i]) {
			break
		}
		heap[i], heap[child] = heap[child], heap[i]
		i = child
	}
}

// PlanEpisodes chooses releases that cover the wanted episodes with the
// best quality per episode, preferring fewer releases when quality ties.
// It is the greedy weighted set-cover heuristic: repeatedly take the release
// with the best value per newly covered episode.
func PlanEpisodes(wanted []int, opts []Option) Plan {
	remaining := make(map[int]bool, len(wanted))
	for _, id := range wanted {
		remaining[id] = true
	}
	if len(remaining) == 0 {
		return Plan{}
	}

	// Extras stay fixed and fills can only shrink. Each rate is an upper
	// bound, so only the leader of the max-heap needs to be checked again.
	var heap []rankedOption
	if len(remaining) > 1 {
		heap = make([]rankedOption, 0, len(opts))
	}
	for i, o := range opts {
		if o.Rejected || o.Score <= 0 {
			continue
		}
		count := 0
		for _, id := range o.Covers {
			if remaining[id] {
				count++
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
		candidate := rankedOption{index: i, count: count, extras: extras, rate: rate}
		if len(remaining) == 1 && len(heap) > 0 {
			if candidate.better(heap[0]) {
				heap[0] = candidate
			}
		} else {
			heap = append(heap, candidate)
		}
	}
	for i := len(heap)/2 - 1; i >= 0; i-- {
		siftDown(heap, i)
	}

	used := make(map[string]bool)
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
		}
		if len(fills) > 0 && len(fills) < best.count {
			best.count = len(fills)
			best.rate = planRate(o.Score, best.count, best.extras)
			siftDown(heap, 0)
			continue
		}
		if len(fills) > 0 {
			used[o.Key] = true
			for _, id := range fills {
				delete(remaining, id)
			}
			plan.Picks = append(plan.Picks, Pick{Key: o.Key, Fills: fills, Extras: best.extras})
		}
		heap[0] = heap[len(heap)-1]
		heap = heap[:len(heap)-1]
		siftDown(heap, 0)
	}
	for id := range remaining {
		plan.Missing = append(plan.Missing, id)
	}
	sort.Ints(plan.Missing)
	return plan
}
