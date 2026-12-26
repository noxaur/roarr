package app

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
)

func TestNativeActivityKeepsFailuresAndOrder(t *testing.T) {
	n := &Native{jobs: map[string]*NativeJob{
		"old":      {Hash: "old", Created: time.Unix(1, 0), State: "downloading", Kind: media.Movie},
		"done":     {Hash: "done", Created: time.Unix(2, 0), State: "done", Files: []NativeFile{{Imported: true}}},
		"new":      {Hash: "new", Created: time.Unix(3, 0), State: "downloading", Kind: media.Movie},
		"replaced": {Hash: "replaced", Created: time.Unix(4, 0), State: "replaced", Replacement: "new"},
		"failed": {
			Hash: "failed", Created: time.Unix(5, 0), State: "failed", Kind: media.TV, Message: "import failed",
			Files: []NativeFile{{Placement: importer.Placement{Video: importer.SourceFile{Rel: "show.mkv"}, Season: 1, Episodes: []int{2}}, Error: "disk full"}},
		},
	}}
	rows := n.activity()
	if len(rows) != 3 || rows[0].ID != "roarr:failed" || rows[1].ID != "roarr:new" || rows[2].ID != "roarr:old" {
		t.Fatalf("activity order: %+v", rows)
	}
	failed := rows[0]
	if failed.Status != "failed" || !slices.Equal(failed.Messages, []string{"import failed", "show.mkv: disk full"}) {
		t.Fatalf("failed row: %+v", failed)
	}
	if w := failed.Watch; w == nil || len(w.Files) != 1 || w.Files[0].Episode != 2 || w.Files[0].Error != "disk full" {
		t.Fatalf("watch: %+v", w)
	}
	jobs := n.Jobs()
	if len(jobs) != 5 || jobs[1].Replacement != "new" || len(jobs[3].Files) != 1 || !jobs[3].Files[0].Imported {
		t.Fatalf("history: %+v", jobs)
	}
}

func TestNativeActivitySkipsHistoryAllocations(t *testing.T) {
	n := &Native{jobs: map[string]*NativeJob{}}
	poll := func() { n.activity() }
	empty := testing.AllocsPerRun(10, poll)
	for i := range 100 {
		hash := fmt.Sprint(i)
		n.jobs[hash] = &NativeJob{Hash: hash, State: "done", Files: make([]NativeFile, 20)}
	}
	if got := testing.AllocsPerRun(10, poll); got > empty {
		t.Fatalf("activity allocated %.0f times with finished jobs, %.0f without", got, empty)
	}
}

func TestNativeActivityExplainsClientFailures(t *testing.T) {
	n := &Native{jobs: map[string]*NativeJob{
		"missing": {Hash: "missing", QState: "missingFiles", Kind: media.TV, Files: []NativeFile{
			{Placement: importer.Placement{Season: 1, Episodes: []int{8}}},
		}},
	}}
	row := n.activity()[0]
	if row.Subtitle != "S01E08" || row.Status != "failed" || !slices.Equal(row.Messages, []string{"qBittorrent cannot find the downloaded files. Check the download folder."}) {
		t.Fatalf("missing files: %+v", row)
	}
}
