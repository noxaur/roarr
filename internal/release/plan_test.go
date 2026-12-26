package release

import (
	"fmt"
	"reflect"
	"testing"
)

func seq(a, b int) []int { return rangeInts(a, b) }

func TestPlanPrefersPackOnTie(t *testing.T) {
	opts := []Option{{Key: "pack", Score: 70, Covers: seq(1, 10)}}
	for e := 1; e <= 10; e++ {
		opts = append(opts, Option{Key: "single" + itoa(e), Score: 72, Covers: []int{e}})
	}
	p := PlanEpisodes(seq(1, 10), opts)
	if len(p.Picks) != 1 || p.Picks[0].Key != "pack" {
		t.Fatalf("want the pack, got %+v", p)
	}
}

func TestPlanPrefersClearlyBetterSingles(t *testing.T) {
	opts := []Option{{Key: "pack720", Score: 50, Covers: seq(1, 10)}}
	for e := 1; e <= 10; e++ {
		opts = append(opts, Option{Key: "single" + itoa(e), Score: 75, Covers: []int{e}})
	}
	p := PlanEpisodes(seq(1, 10), opts)
	if len(p.Picks) != 10 {
		t.Fatalf("want 10 singles, got %+v", p)
	}
}

func TestPlanSingleEpisodeAvoidsPack(t *testing.T) {
	opts := []Option{
		{Key: "pack", Score: 80, Covers: seq(1, 10)},
		{Key: "weaker", Score: 65, Covers: []int{3}},
		{Key: "e3", Score: 70, Covers: []int{3}},
		{Key: "tie", Score: 70, Covers: []int{3}},
	}
	p := PlanEpisodes([]int{3}, opts)
	if len(p.Picks) != 1 || p.Picks[0].Key != "e3" {
		t.Fatalf("want e3, got %+v", p)
	}
}

func TestPlanCompleteVsSeasons(t *testing.T) {
	opts := []Option{
		{Key: "complete", Score: 70, Covers: seq(1, 30)},
		{Key: "s1", Score: 70, Covers: seq(1, 10)},
		{Key: "s2", Score: 70, Covers: seq(11, 20)},
		{Key: "s3", Score: 70, Covers: seq(21, 30)},
	}
	p := PlanEpisodes(seq(1, 30), opts)
	if len(p.Picks) != 1 || p.Picks[0].Key != "complete" {
		t.Fatalf("want complete, got %+v", p)
	}
}

func TestPlanFillsGapsAndReportsMissing(t *testing.T) {
	opts := []Option{
		{Key: "s1", Score: 70, Covers: seq(1, 10)},
		{Key: "e12", Score: 60, Covers: []int{12}},
		{Key: "bad", Score: 90, Rejected: true, Covers: seq(11, 20)},
	}
	p := PlanEpisodes(seq(1, 13), opts)
	keys := []string{}
	for _, pk := range p.Picks {
		keys = append(keys, pk.Key)
	}
	if !reflect.DeepEqual(keys, []string{"s1", "e12"}) || !reflect.DeepEqual(p.Missing, []int{11, 13}) {
		t.Fatalf("got picks %v missing %v", keys, p.Missing)
	}
}

func TestPlanRescoresOverlappingPacks(t *testing.T) {
	got := PlanEpisodes(seq(1, 5), []Option{
		{Key: "first", Score: 100, Covers: []int{1}},
		{Key: "single", Score: 70, Covers: []int{5}},
		{Key: "pack", Score: 80, Covers: []int{3, 1, 2, 9}},
		{Key: "second", Score: 73, Covers: []int{4}},
	})
	// Losing episode 1 drops the pack from 68 to 62, tying the single.
	want := Plan{Picks: []Pick{
		{Key: "first", Fills: []int{1}},
		{Key: "second", Fills: []int{4}},
		{Key: "pack", Fills: []int{3, 2}, Extras: 1},
		{Key: "single", Fills: []int{5}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestPlanKeepsInputOrderOnTiesAndSkipsUsedKeys(t *testing.T) {
	got := PlanEpisodes([]int{10, 3, 1, 1, 2, 4, 5}, []Option{
		{Key: "same", Score: 100, Covers: []int{1}},
		{Key: "same", Score: 95, Covers: []int{2, 3}},
		{Key: "earlier", Score: 80, Covers: []int{2}},
		{Key: "later", Score: 80, Covers: []int{1, 3}},
		{Key: "duplicate", Score: 20, Covers: []int{4, 4, 8, 8}},
		{Key: "rejected", Score: 110, Rejected: true, Covers: []int{5, 10}},
		{Key: "drops to zero", Score: 8, Covers: []int{1, 5}},
	})
	want := Plan{Picks: []Pick{
		{Key: "same", Fills: []int{1}},
		{Key: "earlier", Fills: []int{2}},
		{Key: "later", Fills: []int{3}},
		{Key: "duplicate", Fills: []int{4, 4}, Extras: 2},
	}, Missing: []int{5, 10}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func BenchmarkPlanEpisodes(b *testing.B) {
	for _, n := range []int{1, 20, 300, 700} {
		for _, packScore := range []int{85, 60} {
			b.Run(fmt.Sprintf("wanted=%d/packScore=%d", n, packScore), func(b *testing.B) {
				wanted := seq(1, n)
				var opts []Option
				for start := 1; start <= n; start += 20 {
					season := seq(start, start+19)
					for j := range 3 {
						opts = append(opts, Option{Key: fmt.Sprintf("s%d-%d", start, j), Score: float64(packScore - j), Covers: season})
					}
					for _, id := range season {
						for j := range 10 {
							opts = append(opts, Option{Key: fmt.Sprintf("e%d-%d", id, j), Score: float64(80 - j*3), Rejected: j == 9, Covers: []int{id}})
						}
					}
				}
				b.ReportAllocs()
				for b.Loop() {
					PlanEpisodes(wanted, opts)
				}
			})
		}
	}
}
