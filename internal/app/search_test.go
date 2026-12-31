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
	"github.com/noxaur/roarr/internal/verify"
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

func TestSearchRechecksSubtitlePreferences(t *testing.T) {
	const title = "The.Expanse.S02E01.1080p.WEB-DL.H264.FRENCHSUBS.SUBENGLISH-GRP"
	a := searchApp(t, []arr.SearchResult{{Title: title, Size: 1 << 30, Indexer: "one", Seeders: ptr(50)}})
	a.langs = openTitleLanguages("")
	show := testShow()
	for _, tc := range []struct {
		need   []string
		reject bool
	}{
		{nil, false},
		{[]string{"Spanish"}, true},
		{[]string{"German", "English"}, false},
		{[]string{"Spanish"}, true},
		{[]string{}, false},
	} {
		if err := a.SetLanguages(media.TV, show.TvdbID, "subtitles", tc.need); err != nil {
			t.Fatal(err)
		}
		s, err := a.Search(t.Context(), Target{Kind: media.TV, Series: show}, Scope{Seasons: []int{2}}, func(SearchEvent) {})
		if err != nil || s.count() != 1 {
			t.Fatalf("search: %v, %v", s, err)
		}
		got := s.All()[0]
		if got.Rejected != tc.reject || slices.Contains(got.Reasons, "French/English subtitles") != tc.reject {
			t.Fatalf("need %v: rejected %t, reasons %v", tc.need, got.Rejected, got.Reasons)
		}
		if tc.need == nil && a.parsed.byTitle[title].subs != nil {
			t.Fatal("parsed subtitle claims without a requirement")
		}
		if !slices.Contains(got.Info.Subtitles, "French") {
			t.Fatalf("search result lost its own subtitle tags: %v", got.Info.Subtitles)
		}
		got.Info.Subtitles[0] = "changed"
	}
	if got := a.parsed.byTitle[title].subs; !slices.Equal(got, []string{"fra", "eng"}) {
		t.Fatalf("cached subtitle tags: %v", got)
	}
}

func TestTitleCacheConcurrentMovieSubtitles(t *testing.T) {
	movies := []*MovieDetail{
		{LibraryItem: LibraryItem{Title: "Film", Year: 2024, TmdbID: 1}},
		{LibraryItem: LibraryItem{Title: "Film", Year: 2024, TmdbID: 2}},
	}
	need := map[int][]string{1: {"English"}, 2: {"French"}}
	an := newAnnotator(Target{Kind: media.Movie, Movies: movies}, release.DefaultPrefs(), func(_ media.Kind, id int) Languages {
		return Languages{SubtitleLanguages: need[id]}
	})
	an.parsed = &titleCache{}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			m := movies[i%2]
			for _, tag := range []string{"VOSTFR", "VOSTFR.Multi.Subs", "Untagged"} {
				row := arr.SearchResult{Title: "Film.2024.1080p.WEB-DL.H264." + tag + "-GRP", Size: 1 << 30, Seeders: ptr(50)}
				got := an.annotate(row, m)
				if got.Rejected != (m.TmdbID == 1 && tag == "VOSTFR") {
					t.Errorf("movie %d, %s: rejected %t, reasons %v", m.TmdbID, tag, got.Rejected, got.Reasons)
				}
			}
		})
	}
	wg.Wait()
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

// Keep the indexer response warm and vary only the parsed-title cache.
func BenchmarkSearchSubtitles(b *testing.B) {
	var rows []arr.SearchResult
	tags := []string{".ENG.SUBS", ".VOSTFR", ".Multi.Subs.ESub", ".SUBITA", ""}
	for i := range 100 {
		title := fmt.Sprintf("The.Expanse.S02E%02d.1080p.AMZN.WEB-DL.DDP5.1.H264%s-GRP%d", i%10+1, tags[i%len(tags)], i/10)
		rows = append(rows, arr.SearchResult{Title: title, Size: 1 << 30, Indexer: "one", Seeders: ptr(50), Protocol: "torrent"})
	}
	for _, tc := range []struct {
		name string
		need []string
	}{
		{"off", nil},
		{"on", []string{"English"}},
	} {
		for _, cache := range []string{"cold", "warm"} {
			b.Run(tc.name+"/"+cache, func(b *testing.B) {
				a := searchApp(b, rows)
				if _, err := a.Settings.Update(func(s *config.Settings) { s.Prefs.SubtitleLanguages = tc.need }); err != nil {
					b.Fatal(err)
				}
				target := Target{Kind: media.TV, Series: testShow()}
				run := func() {
					s, err := a.Search(b.Context(), target, Scope{Seasons: []int{2}}, func(SearchEvent) {})
					if err != nil || s.count() != len(rows) {
						b.Fatalf("expected %d releases, got %v, err %v", len(rows), s, err)
					}
				}
				run()
				b.ReportAllocs()
				for b.Loop() {
					if cache == "cold" {
						a.parsed = titleCache{}
					}
					run()
				}
			})
		}
	}
}

func setSearchResults(t *testing.T, a *App, results ...arr.SearchResult) {
	t.Helper()
	if a.clients.Search != nil {
		a.clients.Search.Close()
	}
	pr := httptest.NewServer(releasesProwlarr{results: results})
	t.Cleanup(pr.Close)
	a.clients.Prowlarr = arr.NewProwlarr(pr.URL, "k")
	a.clients.Search = search.NewEngine(a.clients.Prowlarr)
	t.Cleanup(a.clients.Search.Close)
}

func TestSearchRejectsWrongCatalogueIDsAndEpisodesAsMovies(t *testing.T) {
	show := testShow()
	tv := newAnnotator(Target{Kind: media.TV, Series: show}, release.DefaultPrefs(), noLanguages)
	if got := tv.annotate(arr.SearchResult{Title: "The.Expanse.S02E01.1080p.WEB-DL", TvdbID: 9999, Seeders: ptr(50)}, nil); got.Match || !got.Rejected || len(got.Covers) != 0 {
		t.Errorf("wrong TVDB id: %+v", got)
	}
	if got := tv.annotate(arr.SearchResult{Title: "Alias.S02E01.1080p.WEB-DL", TvdbID: show.TvdbID}, nil); !got.Match || len(got.Covers) != 1 {
		t.Errorf("matching TVDB id: %+v", got)
	}

	m := &MovieDetail{LibraryItem: LibraryItem{Title: "Movie", Year: 2024, TmdbID: 65, ImdbID: "tt0012345"}}
	movies := newAnnotator(Target{Kind: media.Movie, Movies: []*MovieDetail{m}}, release.DefaultPrefs(), noLanguages)
	for _, tc := range []struct {
		title      string
		tmdb, imdb int
		match      bool
	}{
		{"Movie.2024.1080p.WEB-DL", 66, 12345, false},
		{"Movie.2024.1080p.WEB-DL", 0, 12346, false},
		{"Movie.2024.1080p.WEB-DL", 0, 0, true},
		{"Alias.2024.1080p.WEB-DL", 0, 12345, true},
		{"Alias.2023.1080p.WEB-DL", 65, 0, true},
		{"Movie.2019.1080p.WEB-DL", 65, 0, false},
		{"[SubsPlease] Movie - 01 (1080p) [044E081D]", 65, 0, false},
	} {
		got := movies.annotate(arr.SearchResult{Title: tc.title, TmdbID: tc.tmdb, ImdbID: tc.imdb, Seeders: ptr(50)}, m)
		if got.Match != tc.match || !tc.match && !got.Rejected {
			t.Errorf("%+v: %+v", tc, got)
		}
	}
}

func TestNativeSearchExcludesUsenetBeforeMerging(t *testing.T) {
	a, q, show := replaceApp(t)
	usenet := arr.SearchResult{Title: "Show.S01E01.1080p.WEB-DL-GRP", Protocol: "usenet", IndexerID: 1, Indexer: "one", Size: 1 << 30, Seeders: ptr(50)}
	torrent := usenet
	torrent.Protocol, torrent.MagnetURL, torrent.Seeders = "torrent", "magnet:?xt=urn:btih:"+goodHash, ptr(10)
	setSearchResults(t, a, usenet, torrent)
	res, err := a.Auto(t.Context(), AutoRequest{Kind: media.TV, SeriesID: NativeID(show)})
	if err != nil || len(res.Grabs) != 1 || !res.Grabs[0].Result.OK || !q.has(goodHash) {
		t.Fatalf("torrent displaced by unusable cross-post: %+v %v", res, err)
	}

	arrApp := testApp(t, &Clients{})
	setSearchResults(t, arrApp, usenet)
	d := testShow()
	d.Title = show.Title
	s, err := arrApp.Search(t.Context(), Target{Kind: media.TV, Series: d}, Scope{Episodes: []int{1}}, func(SearchEvent) {})
	if err != nil || len(s.All()) != 1 || s.All()[0].Rejected {
		t.Fatalf("arr Usenet search: %+v %v", s, err)
	}
}

func TestAutoRecognisesBlocklistedMagnet(t *testing.T) {
	a, q, show := replaceApp(t)
	a.Blocklist().Add(Blocked{Hash: deadHash, Release: "Renamed", Reason: "fake"})
	res, err := a.Auto(t.Context(), AutoRequest{Kind: media.TV, SeriesID: NativeID(show)})
	if err != nil || len(res.Grabs) != 1 || q.has(deadHash) || !q.has(goodHash) {
		t.Fatalf("blocklisted magnet: %+v %v", res, err)
	}
}

func TestSearchUsesDownloadMagnetHash(t *testing.T) {
	a := testApp(t, &Clients{})
	target := Target{Kind: media.TV, Series: testShow()}
	magnet := "magnet:?xt=urn:btih:" + goodHash
	for _, tc := range []struct{ download, other, hash, want string }{
		{magnet, "magnet:?xt=urn:btih:" + deadHash, "", goodHash},
		{magnet, "", deadHash, deadHash},
		{"", "http://proxy/?xt=urn:btih:" + deadHash, "", ""},
	} {
		setSearchResults(t, a, arr.SearchResult{Title: "The.Expanse.S02E01.1080p.WEB-DL", IndexerID: 1, Indexer: "one", Protocol: "torrent", DownloadURL: tc.download, MagnetURL: tc.other, InfoHash: tc.hash})
		session, err := a.Search(t.Context(), target, Scope{Episodes: []int{11}}, func(SearchEvent) {})
		if err != nil {
			t.Fatal(err)
		}
		hits := session.All()
		if len(hits) != 1 {
			t.Fatalf("got %d results", len(hits))
		}
		got := hits[0]
		if got.InfoHash != tc.want {
			t.Errorf("%+v: got hash %q", tc, got.InfoHash)
		}
	}
}

func TestNativeSearchChecksBothHybridIDs(t *testing.T) {
	a, _, show := replaceApp(t)
	a.Blocklist().Add(Blocked{Hash: deadHash, Release: "Different Name", Reason: "fake"})
	a.Verify = &Verification{recs: map[string]*VerifyRecord{
		deadHash: {Hash: deadHash, Release: "Another Name", Rejected: true},
	}}
	magnet := "magnet:?xt=urn:btih:" + goodHash + "&xt=urn:btmh:1220" + deadHash + strings.Repeat("0", 24)
	setSearchResults(t, a, arr.SearchResult{Title: "Show.S01E01.1080p.WEB-DL-GRP", Protocol: "torrent", IndexerID: 1, Indexer: "one", Size: 1 << 30, Seeders: ptr(50), MagnetURL: magnet})
	d, err := a.Series(t.Context(), NativeID(show), true)
	if err != nil {
		t.Fatal(err)
	}
	s, err := a.Search(t.Context(), Target{Kind: media.TV, Series: d}, Scope{Episodes: []int{10001}}, func(SearchEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	if hits := s.All(); len(hits) != 1 || !hits[0].Rejected || !slices.Contains(hits[0].Reasons, "blocklisted: fake") || !slices.Contains(hits[0].Reasons, "thrown away after download") {
		t.Fatalf("blocked hybrid: %+v", hits)
	}
}

// Keep the search warm and vary only the verification history. Every
// twentieth download is blocked, and none match the 100 search results.
func BenchmarkSearchVerification(b *testing.B) {
	rows := make([]arr.SearchResult, 100)
	for i := range rows {
		rows[i] = arr.SearchResult{
			Title: fmt.Sprintf("The.Expanse.S02E%02d.1080p.AMZN.WEB-DL.ENG.DDP5.1.ENGLISH.SUBS.H264-GRP%d", i%10+1, i/10),
			Size:  1 << 30, Indexer: "one", IndexerID: 1, Seeders: ptr(50), Protocol: "torrent",
			InfoHash: fmt.Sprintf("%040x", i+1), DownloadURL: "http://example.invalid/download",
		}
	}
	for _, tc := range []struct {
		name    string
		history int
		rebuild bool
	}{
		{"empty", 0, false},
		{"one", 1, false},
		{"warm5000", 5000, false},
		{"rebuild5000", 5000, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			a := searchApp(b, rows)
			v := &Verification{recs: make(map[string]*VerifyRecord, tc.history)}
			a.Verify = v
			for i := range tc.history {
				hash := fmt.Sprintf("%040x", i+1_000_000)
				v.recs[hash] = &VerifyRecord{
					Hash: hash, Release: fmt.Sprintf("History.S01E%02d.1080p.AMZN.WEB-DL.H264-GRP%d", i%20+1, i/20),
					State: "done", Verdict: &verify.Verdict{Level: verify.Pass}, Rejected: i%20 == 0,
				}
			}
			target := Target{Kind: media.TV, Series: testShow()}
			run := func() {
				total := 0
				_, err := a.Search(b.Context(), target, Scope{Seasons: []int{2}}, func(ev SearchEvent) {
					total += len(ev.Releases)
				})
				if err != nil || total != len(rows) {
					b.Fatalf("got %d releases, err %v", total, err)
				}
			}
			run()
			changed := fmt.Sprintf("%040x", 1_000_000)
			b.ReportAllocs()
			for b.Loop() {
				if tc.rebuild {
					v.update(changed, func(r *VerifyRecord) { r.Rejected = !r.Rejected })
				}
				run()
			}
		})
	}
}
