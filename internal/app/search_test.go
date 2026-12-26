package app

import (
	"fmt"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/release"
	"github.com/noxaur/roarr/internal/search"
)

func TestTitleCacheReturnsIndependentInfo(t *testing.T) {
	var c titleCache
	const title = "[Group] The.Expanse.S02E01-E02.(01-12).1080p.NF.WEB-DL.ENG.FRENCHSUBS"
	want := release.Parse(title)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			got := c.parse(title)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("parsed %+v, want %+v", got, want)
				return
			}
			got.Seasons[0], got.Episodes[0], got.Absolute[0] = 99, 99, 99
			got.Languages[0], got.Subtitles[0] = "changed", "changed"
		})
	}
	wg.Wait()
	if len(c.order) != 1 || !reflect.DeepEqual(c.parse(title), want) {
		t.Fatal("a caller changed the cached parse")
	}
	lower := strings.Replace(title, ".NF.", ".nf.", 1)
	if got := c.parse(lower); !reflect.DeepEqual(got, release.Parse(lower)) {
		t.Fatal("normalized titles shared a parse despite different service tags")
	}
}

func TestTitleCacheBounds(t *testing.T) {
	var c titleCache
	for _, title := range []string{strings.Repeat("a", 513), "[Group] Show (01-1000) [1080p]"} {
		if got := c.parse(title); !reflect.DeepEqual(got, release.Parse(title)) || len(c.byTitle) != 0 {
			t.Fatalf("oversized release should be parsed without retaining it: %q", title)
		}
	}
	for i := range maxParsedTitles {
		c.add(fmt.Sprint(i), release.Info{})
	}
	c.add("1", release.Info{})
	c.parse("Show.S01E02.1080p.WEB")
	_, oldest := c.byTitle["0"]
	_, second := c.byTitle["1"]
	if len(c.byTitle) != maxParsedTitles || oldest || !second {
		t.Fatalf("cache has %d entries, oldest retained %t, second retained %t", len(c.byTitle), oldest, second)
	}
}

func searchApp(t testing.TB, rows []arr.SearchResult) *App {
	srv := httptest.NewServer(releasesProwlarr{results: rows})
	t.Cleanup(srv.Close)
	engine := search.NewEngine(arr.NewProwlarr(srv.URL, "k"))
	t.Cleanup(engine.Close)
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &App{Settings: store, clients: &Clients{Search: engine}, Native: &Native{blocklist: openBlocklist("")}}
}

func TestSearchRescoresRepeatedTitles(t *testing.T) {
	const title = "The.Expanse.S02E01.1080p.WEB-DL.H264-GRP"
	a := searchApp(t, []arr.SearchResult{
		{Title: title, Size: 1 << 30, Indexer: "one", Seeders: ptr(5), InfoHash: goodHash, DownloadURL: "http://one"},
		{Title: title, Size: 1 << 30, Indexer: "two", Seeders: ptr(50), InfoHash: deadHash, DownloadURL: "http://two"},
	})
	run := func(d *SeriesDetail) Release {
		t.Helper()
		total := 0
		sess, err := a.Search(t.Context(), Target{Kind: media.TV, Series: d}, Scope{Seasons: []int{2}}, func(ev SearchEvent) {
			if ev.Type == "done" {
				total = ev.Total
			}
		})
		if err != nil || total != 1 {
			t.Fatalf("total %d, err %v", total, err)
		}
		return sess.All()[0]
	}
	d := testShow()
	first := run(d)
	if first.Rejected || first.DownloadURL != "http://two" || !slices.Equal(first.Covers, []int{11}) || len(a.parsed.byTitle) != 1 {
		t.Fatalf("first search: %+v", first)
	}
	first.Info.Episodes[0] = 2
	d.Seasons[1].Episodes[0].ID = 111
	a.Blocklist().Add(Blocked{Hash: deadHash, Reason: "dead"})
	next := run(d)
	if next.Rejected || next.DownloadURL != "http://one" || next.InfoHash != goodHash || next.Score >= first.Score || !slices.Equal(next.Covers, []int{111}) {
		t.Fatalf("repeat search: %+v", next)
	}
}

// Five indexers post the same releases with different swarm sizes.
func BenchmarkSearchCached(b *testing.B) {
	var rows []arr.SearchResult
	for i := 1; i <= 5; i++ {
		for ep := 1; ep <= 10; ep++ {
			title := fmt.Sprintf("The.Expanse.S02E%02d.1080p.AMZN.WEB-DL.DDP5.1.H264-GRP", ep)
			rows = append(rows, arr.SearchResult{Title: title, Size: 1 << 30, Indexer: fmt.Sprint(i), Seeders: ptr(10 * i)})
		}
	}
	a := searchApp(b, rows)
	target := Target{Kind: media.TV, Series: testShow()}
	run := func() {
		if _, err := a.Search(b.Context(), target, Scope{Seasons: []int{2}}, func(SearchEvent) {}); err != nil {
			b.Fatal(err)
		}
	}
	run()
	b.ReportAllocs()
	for b.Loop() {
		run()
	}
}
