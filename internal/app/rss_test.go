package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/seerr"
)

func TestRSSMatchFindsWhatMonitoredTitlesMiss(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	n := a.Native
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339)
	show := importer.Title{Kind: media.TV, Title: "Overgeared", Aliases: []string{"Tensai Kajiya"}, TmdbID: 9, MetaAt: now,
		Episodes: []importer.Episode{{Season: 1, Number: 9, AirDate: "2020-01-01"}, {Season: 1, Number: 10, AirDate: "2020-01-08"}, {Season: 1, Number: 11, AirDate: time.Now().AddDate(0, 0, 5).Format(time.DateOnly)}, {Season: 1, Number: 12, AirDate: "2999-01-01"}}}
	other := importer.Title{Kind: media.TV, Title: "Other Show", TmdbID: 10, MetaAt: now, Episodes: []importer.Episode{{Season: 1, Number: 1, AirDate: "2020-01-01"}}}
	movie := importer.Title{Kind: media.Movie, Title: "Perfect Days", Year: 2023, TmdbID: 976893}
	for _, x := range []importer.Title{show, other, movie} {
		if err := n.Store().PutTitle(x); err != nil {
			t.Fatal(err)
		}
	}
	// Episode 9 is on disk; 10 is missing; 11 is listed to air in five days
	// but is out (a simulcast); 12 is far off. Other Show is not monitored.
	_, _ = n.Store().UpdateTitle(show.Key(), func(x *importer.Title) { x.Monitor = []int{10009, 10010, 10011, 10012} })
	_, _ = n.Store().UpdateTitle(other.Key(), func(x *importer.Title) { x.Unmonitored = true })
	e9 := filepath.Join(dir, "tv", "Overgeared", "Season 01", "Overgeared - S01E09.mkv")
	writeLib(t, e9)
	_ = n.Store().Put(importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{9}, Path: e9, Hash: "h9", Release: "Overgeared.S01E09.1080p.WEB-DL-GRP"})

	feed := []arr.SearchResult{
		{Title: "Overgeared.S01E09.1080p.WEB-DL.x264-GRP", IndexerID: 1},
		{Title: "[SubsPlease] Tensai Kajiya - S01E10 (1080p)", TvdbID: 123, IndexerID: 2},
		{Title: "Overgeared.S01E11.1080p.WEB-DL.x264-GRP", IndexerID: 3},
		{Title: "Overgeared.S01E12.1080p.WEB-DL.x264-GRP", IndexerID: 8},
		{Title: "Other.Show.S01E01.1080p.WEB-DL.x264-GRP", IndexerID: 4},
		{Title: "Perfect.Days.2019.1080p.BluRay.x264-GRP", IndexerID: 5},
		{Title: "Perfect.Days.2023.1080p.BluRay.x264-GRP", IndexerID: 6},
		{Title: "Perfect.Days.S01E01.1080p.WEB-DL.x264-GRP", IndexerID: 7},
	}
	got := n.rssMatch(ctx, feed, nil)
	if len(got) != 2 {
		t.Fatalf("finds: %+v", got)
	}
	byKind := map[media.Kind]rssFind{}
	for _, f := range got {
		byKind[f.title.Kind] = f
	}
	tv := byKind[media.TV]
	if len(tv.reqs) != 1 || tv.reqs[0].Upgrade || !slices.Equal(tv.reqs[0].EpisodeIDs, []int{10010, 10011}) || !slices.Equal(tv.indexers, []int{2, 3}) {
		t.Fatalf("show: %+v", tv)
	}
	mv := byKind[media.Movie]
	if len(mv.reqs) != 1 || mv.reqs[0].Kind != media.Movie || mv.reqs[0].MovieTmdb[0] != 976893 || len(mv.indexers) != 1 || mv.indexers[0] != 6 {
		t.Fatalf("movie: %+v", mv)
	}

	// An episode that is downloading is not wanted again.
	n.Track(NativeJob{Hash: "q", Kind: media.TV, TitleKey: show.Key(), Wanted: [][2]int{{1, 10}}})
	again := n.rssMatch(ctx, feed, nil)
	i := slices.IndexFunc(again, func(f rssFind) bool { return f.title.Key() == show.Key() })
	if i < 0 || len(again[i].reqs) != 1 || !slices.Equal(again[i].reqs[0].EpisodeIDs, []int{10011}) {
		t.Fatalf("want only the unqueued episode: %+v", again)
	}
}

func TestRSSMatchUsesSharedIDsBeforeNamesInFeedOrder(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	n := a.Native
	show := importer.Title{Kind: media.TV, Title: "Show", TvdbID: 1, TmdbID: 2, Year: 2020,
		Aliases: []string{"The Café (2020)", "Café (2020)"}, Monitor: []int{10001},
		Episodes: []importer.Episode{{Season: 1, Number: 1, AirDate: "2020-01-01"}}}
	movie := importer.Title{Kind: media.Movie, Title: "Movie", Year: 2020, TmdbID: 3, ImdbID: "tt0012345"}
	for _, title := range []importer.Title{show, movie} {
		if err := n.Store().PutTitle(title); err != nil {
			t.Fatal(err)
		}
	}
	feed := []arr.SearchResult{
		{Title: "Show.S01E01.1080p", TvdbID: 2, IndexerID: 1},
		{Title: "Renamed.S01E01.1080p", TvdbID: 1, IndexerID: 2},
		{Title: "Film.2021.1080p", ImdbID: 12345, IndexerID: 3},
		{Title: "Cafe.S01E01.1080p", TmdbID: 99, IndexerID: 4},
		{Title: "Show.2020.1080p", TvdbID: 1, IndexerID: 5},
		{Title: "Movie.2020.1080p", TmdbID: 99, ImdbID: 12345, IndexerID: 6},
		{Title: "Renamed.2021.1080p", TmdbID: 3, ImdbID: 99, IndexerID: 7},
		{Title: "Movie.2020.1080p", ImdbID: 99, IndexerID: 8},
		{Title: "Show.S01E01.1080p", IndexerID: 2},
	}
	st := map[string]*rssState{}
	for _, r := range feed {
		st[rssKey(r)] = &rssState{}
	}
	got := n.rssMatch(t.Context(), feed, st)
	if len(got) != 2 {
		t.Fatalf("finds %+v", got)
	}
	for key, item := range st {
		if item.retry {
			t.Errorf("unexpected retry for %s", key)
		}
	}
	if got[0].title.Key() != movie.Key() || !slices.Equal(got[0].indexers, []int{3, 7}) {
		t.Fatalf("movie: %+v", got[0])
	}
	want := []arr.SearchResult{feed[1], feed[3], feed[8]}
	if got[1].title.Key() != show.Key() || !slices.Equal(got[1].indexers, []int{2, 4}) ||
		!slices.EqualFunc(got[1].items, want, func(h rssItem, r arr.SearchResult) bool { return h.r == r }) {
		t.Fatalf("show: %+v", got[1])
	}
}

func TestRSSRetriesItemsOfUnknownEpisodes(t *testing.T) {
	n := rssRetryFixture(t)
	item := arr.SearchResult{Title: "Show.S01E02.1080p.WEB-DL-GRP", GUID: "e2"}
	st := map[string]*rssState{rssKey(item): {}}
	got := n.rssMatch(t.Context(), []arr.SearchResult{item}, st)
	if len(got) != 0 || !st[rssKey(item)].retry {
		t.Fatalf("finds %+v state %+v", got, st[rssKey(item)])
	}
}

func TestRSSSyncRechecksOnlyMatchedTitle(t *testing.T) {
	defer func(old time.Duration) { missingPause = old }(missingPause)
	missingPause = 0
	n := rssRetryFixture(t)
	// A second show shares the name but lacks this episode. Its metadata
	// lookup fails, so another library scan would ask Seerr again.
	other := importer.Title{Kind: media.TV, Title: "Other", Aliases: []string{"Show"}, TmdbID: 6}
	if err := n.Store().PutTitle(other); err != nil {
		t.Fatal(err)
	}
	var refreshes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/tv/6" {
			refreshes.Add(1)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	n.app.clients.Seerr = seerr.New(srv.URL, "k")
	item := arr.SearchResult{IndexerID: 1, Title: "Show.S01E01.1080p.WEB-DL", GUID: "e1"}
	setSearchResults(t, n.app, item)
	st := map[string]*rssState{}
	n.rssSync(t.Context(), st)
	if s := st[rssKey(item)]; s == nil || !s.retry || s.tries != 1 {
		t.Fatalf("expected one unsuccessful search: %+v", s)
	}
	if got := refreshes.Load(); got != 1 {
		t.Fatalf("refreshed the other show %d times, want once during discovery", got)
	}
}

func TestRSSRecheckUsesCurrentShow(t *testing.T) {
	n := rssRetryFixture(t)
	key := n.Store().Titles()[0].Key()
	items := []rssItem{parseRSSItem(arr.SearchResult{Title: "Show.S01E01E02.1080p.WEB-DL", TvdbID: 42})}
	update := func(change func(*importer.Title)) {
		t.Helper()
		if ok, err := n.Store().UpdateTitle(key, change); !ok || err != nil {
			t.Fatalf("update show: tracked=%v err=%v", ok, err)
		}
	}
	want := func(ids ...int) {
		t.Helper()
		got := n.rssRecheck(t.Context(), key, items)
		if len(ids) == 0 {
			if len(got) != 0 {
				t.Fatalf("unexpected requests: %+v", got)
			}
			return
		}
		if len(got) != 1 || got[0].Upgrade || !slices.Equal(got[0].EpisodeIDs, ids) {
			t.Fatalf("want missing %v, got %+v", ids, got)
		}
	}
	want(10001)
	update(func(x *importer.Title) { x.Unmonitored = true })
	want()
	update(func(x *importer.Title) { x.Unmonitored, x.TvdbID = false, 99 })
	want() // the new TVDB id rules out the name match
	update(func(x *importer.Title) {
		x.TvdbID = 42
		x.Episodes = append(x.Episodes, importer.Episode{Season: 1, Number: 2, AirDate: "2020-01-08"})
		x.Monitor = []int{10002}
	})
	want(10002)
	if err := n.Track(NativeJob{Hash: "q", Kind: media.TV, TitleKey: key, Wanted: [][2]int{{1, 2}}}); err != nil {
		t.Fatal(err)
	}
	want()
}

func TestRSSRecheckKeepsMovieIdentity(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	n := a.Native
	movie := importer.Title{Kind: media.Movie, Title: "Perfect Days", Year: 2023, TmdbID: 976893}
	other := movie
	other.TmdbID = 1
	for _, m := range []importer.Title{movie, other} {
		if err := n.Store().PutTitle(m); err != nil {
			t.Fatal(err)
		}
	}
	items := []rssItem{parseRSSItem(arr.SearchResult{Title: "Perfect.Days.2023.1080p.BluRay"})}
	if got := n.rssRecheck(t.Context(), movie.Key(), items); len(got) != 1 || got[0].Upgrade || !slices.Equal(got[0].MovieTmdb, []int{movie.TmdbID}) {
		t.Fatalf("wrong movie: %+v", got)
	}
	writeLib(t, filepath.Join(n.Importer().TitleFolder(movie), "Perfect.Days.2023.720p.WEB-DL.mkv"))
	if got := n.rssRecheck(t.Context(), movie.Key(), items); len(got) != 1 || !got[0].Upgrade {
		t.Fatalf("expected an upgrade after import: %+v", got)
	}
	if err := n.Store().RemoveTitle(movie.Key()); err != nil {
		t.Fatal(err)
	}
	if got := n.rssRecheck(t.Context(), movie.Key(), items); len(got) != 0 {
		t.Fatalf("deleted movie still wanted: %+v", got)
	}
}

func TestRSSRetriesMultiEpisodeItemsWithAnUnknownEpisode(t *testing.T) {
	defer func(old time.Duration) { missingPause = old }(missingPause)
	missingPause = 0
	n := rssRetryFixture(t)
	item := arr.SearchResult{IndexerID: 1, Title: "Show.S01E01E02.1080p.WEB-DL-GRP", GUID: "e12"}
	setSearchResults(t, n.app, item)
	st := map[string]*rssState{}
	n.rssSync(t.Context(), st)
	state := st[rssKey(item)]
	match := func() []rssFind { return n.rssMatch(t.Context(), []arr.SearchResult{item}, nil) }
	got := match()
	if len(got) != 1 || !slices.Equal(got[0].reqs[0].EpisodeIDs, []int{10001}) || state == nil || !state.retry || state.tries != 1 {
		t.Fatalf("finds %+v state %+v", got, state)
	}
	for range 4 {
		n.rssSync(t.Context(), st)
	}
	if !state.retry || state.tries != 4 {
		t.Fatalf("exhausted searches should only recheck metadata: %+v", state)
	}
	show := n.Store().Titles()[0]
	if _, err := n.Store().UpdateTitle(show.Key(), func(t *importer.Title) {
		t.Episodes = append(t.Episodes, importer.Episode{Season: 1, Number: 2, AirDate: "2020-01-08"})
		t.Monitor = append(t.Monitor, 10002)
	}); err != nil {
		t.Fatal(err)
	}
	n.rssSync(t.Context(), st)
	got = match()
	if len(got) != 1 || !slices.Equal(got[0].reqs[0].EpisodeIDs, []int{10001, 10002}) || state.tries != 1 {
		t.Fatalf("newly covered episode should reopen search: %+v %+v", got, state)
	}
}

func TestRSSKeyIsPerIndexer(t *testing.T) {
	a := arr.SearchResult{GUID: "magnet:?xt=urn:btih:abc", IndexerID: 1}
	b := a
	b.IndexerID = 2
	if rssKey(a) == rssKey(b) {
		t.Fatal("two indexers' copies of one release share a key")
	}
}

func rssRetryFixture(t *testing.T) *Native {
	t.Helper()
	a, _, _ := nativeLibraryApp(t)
	n := a.Native
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 5, MetaAt: time.Now().UTC().Format(time.RFC3339),
		Monitor: []int{10001}, Episodes: []importer.Episode{{Season: 1, Number: 1, AirDate: "2020-01-01"}}}
	if err := n.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRSSRetriesAnUnknownSeasonPack(t *testing.T) {
	defer func(old time.Duration) { missingPause = old }(missingPause)
	missingPause = 0
	a, qb, show := replaceApp(t)
	a.clients.Seerr = seerr.New(fakeArr(t, map[string]string{
		"/api/v1/tv/5":          `{"seasons":[{"seasonNumber":1},{"seasonNumber":2}]}`,
		"/api/v1/tv/5/season/1": `{"episodes":[{"episodeNumber":1,"airDate":"2020-01-01"}]}`,
		"/api/v1/tv/5/season/2": `{"episodes":[{"episodeNumber":1,"airDate":"2020-09-01"},{"episodeNumber":2,"airDate":"2020-09-08"}]}`,
	}), "k")
	item := arr.SearchResult{IndexerID: 1, Title: "Show.S02.1080p.WEB-DL-GRP", GUID: "s2",
		Protocol: "torrent", Size: 2 << 30, Seeders: ptr(10), MagnetURL: "magnet:?xt=urn:btih:" + goodHash}
	setSearchResults(t, a, item)
	st := map[string]*rssState{}
	a.Native.rssSync(t.Context(), st)
	if current, _ := a.Native.Store().Title(show.Key()); len(current.Episodes) != 1 || qb.has(goodHash) || len(a.Native.Jobs()) != 0 {
		t.Fatal("refreshed or grabbed season 2 while metadata was still fresh")
	}

	if _, err := a.Native.Store().UpdateTitle(show.Key(), func(t *importer.Title) {
		t.MetaAt = time.Now().Add(-2 * time.Hour).Format(time.RFC3339)
		t.Monitor = []int{20001}
	}); err != nil {
		t.Fatal(err)
	}
	a.Native.rssSync(t.Context(), st)
	jobs := a.Native.Jobs()
	if !qb.has(goodHash) || len(jobs) != 1 || !slices.Equal(jobs[0].Wanted, [][2]int{{2, 1}}) {
		t.Fatalf("want only S02E01 after metadata arrives, got %+v", jobs)
	}
}

func TestRSSForgottenRetryExpires(t *testing.T) {
	defer func(old time.Duration) { missingPause = old }(missingPause)
	missingPause = 0
	n := rssRetryFixture(t)
	item := arr.SearchResult{IndexerID: 1, Title: "Show.S01E01.1080p.WEB-DL", GUID: "early"}
	setSearchResults(t, n.app, item)
	key := rssKey(item)
	st := map[string]*rssState{}
	n.rssSync(t.Context(), st)
	if st[key] == nil || !st[key].retry || st[key].tries != 1 {
		t.Fatalf("expected one unsuccessful search: %+v", st[key])
	}
	seen := st[key].seen
	show := n.Store().Titles()[0]
	if !n.claimSearch(show.Key()) {
		t.Fatal("could not hold search")
	}
	n.rssSync(t.Context(), st)
	n.releaseSearch(show.Key())
	if st[key] == nil || !st[key].retry || st[key].tries != 1 || st[key].seen != seen {
		t.Fatalf("busy title changed pending retry: %+v", st[key])
	}
	st[key].seen = time.Now().Add(-rssSeenFor - time.Minute)
	setSearchResults(t, n.app, []arr.SearchResult{}...)
	n.rssSync(t.Context(), st)
	if len(st) != 0 {
		t.Fatalf("expired retry survived empty feed: %+v", st)
	}
}
