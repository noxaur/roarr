package release

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"testing"
)

func TestPlanPrefersPackOnTie(t *testing.T) {
	opts := []Option{{Key: "pack", Score: 70, Covers: rangeInts(1, 10)}}
	for e := 1; e <= 10; e++ {
		opts = append(opts, Option{Key: "single" + strconv.Itoa(e), Score: 72, Covers: []int{e}})
	}
	p := PlanEpisodes(rangeInts(1, 10), opts)
	if len(p.Picks) != 1 || p.Picks[0].Key != "pack" {
		t.Fatalf("want the pack, got %+v", p)
	}
}

func TestPlanPrefersClearlyBetterSingles(t *testing.T) {
	opts := []Option{{Key: "pack720", Score: 50, Covers: rangeInts(1, 10)}}
	for e := 1; e <= 10; e++ {
		opts = append(opts, Option{Key: "single" + strconv.Itoa(e), Score: 75, Covers: []int{e}})
	}
	p := PlanEpisodes(rangeInts(1, 10), opts)
	if len(p.Picks) != 10 {
		t.Fatalf("want 10 singles, got %+v", p)
	}
}

func TestPlanCompleteVsSeasons(t *testing.T) {
	opts := []Option{
		{Key: "complete", Score: 70, Covers: rangeInts(1, 30)},
		{Key: "s1", Score: 70, Covers: rangeInts(1, 10)},
		{Key: "s2", Score: 70, Covers: rangeInts(11, 20)},
		{Key: "s3", Score: 70, Covers: rangeInts(21, 30)},
	}
	p := PlanEpisodes(rangeInts(1, 30), opts)
	if len(p.Picks) != 1 || p.Picks[0].Key != "complete" {
		t.Fatalf("want complete, got %+v", p)
	}
}

func TestPlanFillsGapsAndReportsMissing(t *testing.T) {
	opts := []Option{
		{Key: "s1", Score: 70, Covers: rangeInts(1, 10)},
		{Key: "e12", Score: 60, Covers: []int{12}},
		{Key: "bad", Score: 90, Rejected: true, Covers: rangeInts(11, 20)},
	}
	p := PlanEpisodes(rangeInts(1, 13), opts)
	want := Plan{Picks: []Pick{
		{Key: "s1", Fills: []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}},
		{Key: "e12", Fills: []int{12}},
	}, Missing: []int{11, 13}}
	if !reflect.DeepEqual(p, want) {
		t.Fatalf("plan %+v, want %+v", p, want)
	}
}

func TestPlanParity(t *testing.T) {
	data, err := os.ReadFile("../../web/testdata/episode-plans.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name     string
		Wanted   []int
		Options  []Option
		Expected Plan
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			for range 2 {
				if got := PlanEpisodes(tc.Wanted, tc.Options); !reflect.DeepEqual(got, tc.Expected) {
					t.Fatalf("got %+v, want %+v", got, tc.Expected)
				}
				slices.Reverse(tc.Wanted)
				slices.Reverse(tc.Options)
			}
		})
	}
}

func BenchmarkPlanEpisodes(b *testing.B) {
	for _, n := range []int{1, 20, 300, 700} {
		for _, packScore := range []int{85, 60} {
			b.Run(fmt.Sprintf("wanted=%d/packScore=%d", n, packScore), func(b *testing.B) {
				wanted := rangeInts(1, n)
				var opts []Option
				for start := 1; start <= n; start += 20 {
					season := rangeInts(start, start+19)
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
