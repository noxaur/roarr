package app

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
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
	got, _ := n.rssMatch(ctx, feed)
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
	again, _ := n.rssMatch(ctx, feed)
	for _, f := range again {
		if f.title.Kind == media.TV && slices.Contains(f.reqs[0].EpisodeIDs, 10010) {
			t.Fatalf("queued episode wanted: %+v", f)
		}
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
	got, retry := n.rssMatch(t.Context(), feed)
	if len(got) != 2 || len(retry) != 0 {
		t.Fatalf("finds %+v retry %+v", got, retry)
	}
	if got[0].title.Key() != movie.Key() || !slices.Equal(got[0].indexers, []int{3, 7}) {
		t.Fatalf("movie: %+v", got[0])
	}
	if got[1].title.Key() != show.Key() || !slices.Equal(got[1].indexers, []int{2, 4}) ||
		!reflect.DeepEqual(got[1].items, []arr.SearchResult{feed[1], feed[3], feed[8]}) {
		t.Fatalf("show: %+v", got[1])
	}
}

func TestRSSRetriesItemsOfUnknownEpisodes(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	n := a.Native
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 5, MetaAt: time.Now().UTC().Format(time.RFC3339),
		Episodes: []importer.Episode{{Season: 1, Number: 1, AirDate: "2020-01-01"}}}
	_ = n.Store().PutTitle(show)
	_, _ = n.Store().UpdateTitle(show.Key(), func(x *importer.Title) { x.Monitor = []int{10001} })
	got, retry := n.rssMatch(context.Background(), []arr.SearchResult{{Title: "Show.S01E02.1080p.WEB-DL-GRP", GUID: "e2"}})
	if len(got) != 0 || len(retry) != 1 || retry[0].GUID != "e2" {
		t.Fatalf("finds %+v retry %+v", got, retry)
	}
}

func TestRSSRetriesMultiEpisodeItemsWithAnUnknownEpisode(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	n := a.Native
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 5, MetaAt: time.Now().UTC().Format(time.RFC3339),
		Episodes: []importer.Episode{{Season: 1, Number: 1, AirDate: "2020-01-01"}}}
	_ = n.Store().PutTitle(show)
	_, _ = n.Store().UpdateTitle(show.Key(), func(x *importer.Title) { x.Monitor = []int{10001} })
	got, retry := n.rssMatch(context.Background(), []arr.SearchResult{{Title: "Show.S01E01E02.1080p.WEB-DL-GRP", GUID: "e12"}})
	if len(got) != 1 || !slices.Equal(got[0].reqs[0].EpisodeIDs, []int{10001}) || len(retry) != 1 {
		t.Fatalf("finds %+v retry %+v", got, retry)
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
