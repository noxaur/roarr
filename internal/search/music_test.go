package search

import (
	"reflect"
	"testing"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/media"
)

// An indexer that takes artist and album fields gets them; others get free
// text; one without audio categories gets nothing.
func TestMusicQueries(t *testing.T) {
	fields := arr.Indexer{ID: 1}
	fields.Capabilities.MusicSearchParams = []string{"q", "artist", "album"}
	fields.Capabilities.Categories = []arr.Category{{ID: 3010}}
	text := arr.Indexer{ID: 2}
	video := arr.Indexer{ID: 3}
	video.Capabilities.Categories = []arr.Category{{ID: 5000}}

	jobs := (&Engine{}).plan(Request{Kind: media.Music, Title: "Sigur Rós", Albums: []string{"Ágætis byrjun", "( )"}, Broad: true}, []arr.Indexer{fields, text, video})
	type q struct {
		ix        int
		typ, term string
		label     string
	}
	var got []q
	for _, j := range jobs {
		if !reflect.DeepEqual(j.q.Categories, []int{3000}) || j.prio != PFocus {
			t.Errorf("job %+v", j)
		}
		got = append(got, q{j.ix.ID, j.q.Type, j.q.Term, j.label})
	}
	want := []q{
		{1, "music", "{Artist:Sigur Rós}{Album:Ágætis byrjun}", "Ágætis byrjun"},
		{1, "music", "{Artist:Sigur Rós}", "artist"},
		{2, "search", "Sigur Rós Ágætis byrjun", "Ágætis byrjun"},
		{2, "search", "Sigur Rós", "artist"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("\n got %v\nwant %v", got, want)
	}
}

// Public trackers file audiobooks under Books or Other: an indexer with
// only those is asked, by author and title fields; one with only video is not.
func TestAudiobookQueriesReachBooksAndOther(t *testing.T) {
	ix := arr.Indexer{ID: 1}
	ix.Capabilities.BookSearchParams = []string{"q", "author", "title"}
	ix.Capabilities.Categories = []arr.Category{{ID: 7000}}
	anime := arr.Indexer{ID: 2}
	anime.Capabilities.Categories = []arr.Category{{ID: 5000}}
	jobs := (&Engine{}).plan(Request{Kind: media.Audiobook, Title: "Andy Weir", Albums: []string{"Artemis"}}, []arr.Indexer{ix, anime})
	if len(jobs) != 2 || jobs[0].q.Type != "book" || jobs[0].q.Term != "{Author:Andy Weir}{Title:Artemis}" || jobs[1].q.Term != "{Author:Andy Weir}" {
		t.Fatalf("jobs = %+v", jobs)
	}
}
