package app

import (
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/search"
)

func TestNativePackCompletionChecksAssignments(t *testing.T) {
	for _, tc := range []struct {
		name, video, library string
		ids                  []int
		skipped              bool
		missing              int
	}{
		{"absent from pack", "E01", "", []int{10001, 10002}, false, 10002},
		{"protected standalone leaves gap", "E02-E03", "E02", []int{10003}, true, 10003},
		{"overlap leaves gap", "E02-E03", "E01-E02", []int{10003}, true, 10003},
		{"overlap already covered", "E02-E03", "E01-E02", []int{10002}, true, 0},
		{"other file on disk", "E01", "E02", []int{10001, 10002}, false, 0},
		{"combined file", "E01-E02", "", []int{10001, 10002}, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			video := "Show.S01" + tc.video + ".mkv"
			writeLib(t, filepath.Join(dir, "downloads", video))
			fq := &swarmQBit{torrents: map[string]qbit.Torrent{}, files: map[string][]qbit.File{
				deadHash: {{Name: video, Size: 5, Progress: 1, Priority: 1}},
			}}
			a := nativeTestApp(t, dir, fq)
			title := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7, Episodes: []importer.Episode{
				{Season: 1, Number: 1, AirDate: "2020-01-01"}, {Season: 1, Number: 2, AirDate: "2020-01-02"}, {Season: 1, Number: 3, AirDate: "2020-01-03"},
			}}
			n := a.Native
			if err := n.Store().PutTitle(title); err != nil {
				t.Fatal(err)
			}
			if tc.library != "" {
				writeLib(t, filepath.Join(n.Importer().TitleFolder(title), "Season 01", "Show.S01"+tc.library+".mkv"))
			}
			if tc.missing != 0 {
				if err := n.Store().Put(importer.FileRecord{TitleKey: title.Key(), Path: filepath.Join(dir, "gone.mkv"), Season: 1, Episodes: []int{tc.missing % 10000}}); err != nil {
					t.Fatal(err)
				}
			}
			res, err := a.Grab(t.Context(), GrabRequest{Kind: media.TV, SeriesID: 7, EpisodeIDs: tc.ids, Release: Release{
				Title: "Show.S01.1080p.WEB-DL-PACK", MagnetURL: "magnet:?xt=urn:btih:" + deadHash,
			}})
			if err != nil || !res.OK {
				t.Fatalf("grab: %+v %v", res, err)
			}
			if _, err := a.Series(t.Context(), 7, true); err != nil {
				t.Fatal(err)
			}
			if tc.missing == 10002 {
				fq.mu.Lock()
				fq.files[deadHash][0].Progress = 0.5
				fq.mu.Unlock()
				n.tick(t.Context())
				d, err := a.Series(t.Context(), 7, false)
				if err != nil || !episode(d, 1, 1).Queued || episode(d, 1, 2).Queued {
					t.Errorf("plan did not update cached queue: %+v, %v", d, err)
				}
			}
			fq.mu.Lock()
			fq.files[deadHash][0].Progress = 1
			fq.torrents[deadHash] = qbit.Torrent{Hash: deadHash, Progress: 1, State: "stoppedUP", SavePath: "/downloads", Category: "roarr", AddedOn: 123}
			fq.mu.Unlock()
			n.jobs[deadHash].Created = time.Now().Add(-8 * 24 * time.Hour)
			n.tick(t.Context())
			n.cleanFinished(t.Context())
			for _, n := range []*Native{n, newNative(a, a.DataDir)} {
				a.Native = n
				if tc.missing != 0 {
					n.tick(t.Context())
					if len(n.Jobs()) == 0 {
						t.Fatal("pruned the unresolved pack")
					}
				}
				j := n.Jobs()[0]
				if len(j.Files) != 1 || j.Files[0].Skipped != tc.skipped || j.Files[0].Imported == tc.skipped {
					t.Fatalf("unexpected placement: %+v", j)
				}
				rows := n.activity()
				if tc.missing == 0 {
					if j.State != "done" || len(rows) != 0 {
						t.Fatalf("satisfied: %+v, rows %+v", j, rows)
					}
					continue
				}
				label := fmt.Sprintf("S01E%02d", tc.missing%10000)
				if j.State != "failed" || j.SeedAddedOn != 0 || !fq.has(deadHash) || len(rows) != 1 || rows[0].Status != "failed" || !strings.Contains(strings.Join(rows[0].Messages, " "), label) {
					t.Fatalf("missing %s: job %+v, rows %+v", label, j, rows)
				}
				d, err := a.Series(t.Context(), 7, false)
				if err != nil {
					t.Fatal(err)
				}
				if e := episode(d, 1, tc.missing%10000); e.HasFile || e.Queued || !e.Monitored {
					t.Fatalf("unavailable episode: %+v", e)
				}
				req, _, err := a.missingRequest(t.Context(), title, false)
				if err != nil || !slices.Equal(req.EpisodeIDs, []int{tc.missing}) {
					t.Fatalf("retry targets: %+v, %v", req, err)
				}
			}
		})
	}
}

func TestNativeExtraInAnotherPackCannotSatisfyAssignment(t *testing.T) {
	dir := t.TempDir()
	fq := &swarmQBit{torrents: map[string]qbit.Torrent{}, files: map[string][]qbit.File{}}
	a := nativeTestApp(t, dir, fq)
	n := a.Native
	title := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7}
	if err := n.Store().PutTitle(title); err != nil {
		t.Fatal(err)
	}
	writeLib(t, filepath.Join(n.Importer().TitleFolder(title), "Season 01", "Show.S01E01-E02.mkv"))
	for _, video := range []string{"Show.S01E02-E03.mkv", "Show.S01E04.mkv"} {
		writeLib(t, filepath.Join(dir, video))
	}
	fq.torrents[goodHash] = qbit.Torrent{Hash: goodHash, State: "downloading", SavePath: dir}
	fq.files[goodHash] = []qbit.File{{Name: "Show.S01E02-E03.mkv", Size: 5, Priority: 1}}
	n.Track(NativeJob{Hash: goodHash, Kind: media.TV, TitleKey: title.Key(), Release: "Show.S01", Wanted: [][2]int{{1, 2}}})
	n.tick(t.Context())
	fq.mu.Lock()
	fq.torrents[deadHash] = qbit.Torrent{Hash: deadHash, Progress: 1, State: "uploading", SavePath: dir}
	fq.files[deadHash] = []qbit.File{{Name: "Show.S01E04.mkv", Size: 5, Progress: 1, Priority: 1}}
	fq.mu.Unlock()
	n.Track(NativeJob{Hash: deadHash, Kind: media.TV, TitleKey: title.Key(), Release: "Show.S01", Wanted: [][2]int{{1, 3}, {1, 4}}})
	n.tick(t.Context())
	fq.mu.Lock()
	fq.files[goodHash][0].Progress = 1
	fq.torrents[goodHash] = qbit.Torrent{Hash: goodHash, Progress: 1, State: "uploading", SavePath: dir}
	fq.mu.Unlock()
	n.tick(t.Context())
	n = newNative(a, a.DataDir)
	if !n.jobs[goodHash].Files[0].Skipped || n.jobs[deadHash].State != "failed" || !strings.Contains(n.jobs[deadHash].Message, "S01E03") {
		t.Fatalf("missing E03 lost: %+v", n.Jobs())
	}
}

func TestNativeWaitsForTorrentProgressAfterImport(t *testing.T) {
	dir := t.TempDir()
	fq := &fakeQBit{
		torrent: qbit.Torrent{Hash: goodHash, State: "downloading", Progress: 0.9783, SavePath: dir, AddedOn: 123, Category: "roarr"},
		files:   []qbit.File{{Name: "Show.S01E01.mkv", Size: 5, Progress: 1, Priority: 1}, {Index: 1, Name: "Show.S01E02.mkv", Size: 5, Progress: 1, Priority: 1}},
		prio:    map[string]string{},
	}
	a := nativeTestApp(t, dir, fq)
	for _, f := range fq.files {
		writeLib(t, filepath.Join(dir, f.Name))
	}
	title := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7}
	if err := a.Native.Store().PutTitle(title); err != nil {
		t.Fatal(err)
	}
	imports := 0
	a.Hooks.AfterImport(func(context.Context, importer.Event) { imports++ })
	a.Native.Track(NativeJob{Hash: goodHash, Kind: media.TV, TitleKey: title.Key(), Release: "Show.S01", Watch: true, SeedCategory: "roarr", Wanted: [][2]int{{1, 1}, {1, 2}}})
	a.Native.tick(t.Context())
	a.Native = newNative(a, a.DataDir)
	j := a.Native.Jobs()[0]
	if j.final() || j.Progress != 0.9783 || !j.CompletedAt.IsZero() || j.SeedAddedOn != 0 || j.FirstReady.IsZero() || imports != 2 {
		t.Fatalf("stale torrent snapshot: %+v, imports %d", j, imports)
	}
	fq.mu.Lock()
	fq.torrent.Progress, fq.torrent.State = 1, "uploading"
	fq.mu.Unlock()
	a.Native.tick(t.Context())
	done := newNative(a, a.DataDir).Jobs()[0]
	if done.State != "done" || done.Progress != 1 || done.QState != "uploading" || done.CompletedAt.IsZero() || done.SeedAddedOn != 123 || !done.FirstReady.Equal(j.FirstReady) || imports != 2 {
		t.Fatalf("final snapshot: %+v, imports %d", done, imports)
	}
}

func TestNativeSelectiveDownloadFinishesWithoutClaimingClientCompletion(t *testing.T) {
	dir, dl := t.TempDir(), t.TempDir()
	torrent := qbit.Torrent{Hash: goodHash, State: "downloading", Progress: 0.5, SavePath: dl, Category: "roarr", AddedOn: 123}
	files := []qbit.File{
		{Name: "Show.S01E01.mkv", Size: 5, Progress: 1, Priority: 1},
		{Index: 1, Name: "Show.S01E02.mkv", Size: 5, Priority: qbit.PrioSkip},
	}
	fq := &swarmQBit{torrents: map[string]qbit.Torrent{goodHash: torrent}, files: map[string][]qbit.File{goodHash: files}}
	a := nativeTestApp(t, dir, fq)
	title := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7}
	if err := a.Native.Store().PutTitle(title); err != nil {
		t.Fatal(err)
	}
	writeLib(t, filepath.Join(dl, files[0].Name))
	writeLib(t, filepath.Join(a.Native.Importer().TitleFolder(title), "Season 01", files[1].Name))
	a.Native.Track(NativeJob{Hash: goodHash, Kind: media.TV, TitleKey: title.Key(), Release: "Show.S01", Wanted: [][2]int{{1, 1}}})
	a.Native.tick(t.Context())
	j := newNative(a, a.DataDir).Jobs()[0]
	if j.State != "done" || !j.Files[0].Imported || !j.Files[1].Skipped || j.Progress != 0.5 || !j.CompletedAt.IsZero() {
		t.Fatalf("selective download: %+v", j)
	}
	a.Native = newNative(a, a.DataDir)
	fq.mu.Lock()
	torrent.Progress, torrent.State = 1, "stoppedUP"
	fq.torrents[goodHash] = torrent
	fq.mu.Unlock()
	a.Native.cleanFinished(t.Context())
	if !fq.has(goodHash) {
		t.Fatal("refresh deleted a torrent without cleanup ownership")
	}
	if j := newNative(a, a.DataDir).Jobs()[0]; j.Progress != 1 || j.CompletedAt.IsZero() || j.QState != "stoppedUP" {
		t.Fatalf("stale selective snapshot: %+v", j)
	}
}

func TestNativePartialReplacementKeepsGaps(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		t.Run(fmt.Sprintf("automatic=%v", automatic), func(t *testing.T) {
			a, fq, show := replaceApp(t)
			n := a.Native
			show.Episodes = append(show.Episodes, importer.Episode{Season: 1, Number: 2, AirDate: "2020-01-02"}, importer.Episode{Season: 1, Number: 3, AirDate: "2020-01-03"})
			if err := n.Store().PutTitle(show); err != nil {
				t.Fatal(err)
			}
			writeLib(t, filepath.Join(n.Importer().TitleFolder(show), "Season 01", "Show.S01E03.mkv"))
			grab, err := a.Grab(t.Context(), GrabRequest{Kind: media.TV, SeriesID: NativeID(show), EpisodeIDs: []int{10001, 10002, 10003},
				Release: Release{Title: "Show.S01.1080p.WEB-DL-DEAD", MagnetURL: "magnet:?xt=urn:btih:" + deadHash}})
			if err != nil || !grab.OK {
				t.Fatalf("grab: %+v %v", grab, err)
			}
			if automatic {
				n.failRelease(n.jobs[deadHash], "stalled")
			}
			n.jobs[deadHash].Created = time.Now().Add(-8 * 24 * time.Hour)
			res, err := n.Replace(t.Context(), deadHash, "retry", false)
			if err != nil || !slices.Equal(res.Missing, []int{10002}) || !fq.has(goodHash) {
				t.Fatalf("partial grab: %+v, %v", res, err)
			}
			n = newNative(a, a.DataDir)
			a.Native = n
			// Retry with E01 queued in one case and imported in the other.
			const video = "Show.S01E01.mkv"
			fq.mu.Lock()
			fq.files[goodHash] = []qbit.File{{Name: video, Size: 5, Priority: 1}}
			if automatic {
				writeLib(t, filepath.Join(filepath.Dir(a.DataDir), "downloads", video))
				fq.torrents[goodHash] = qbit.Torrent{Hash: goodHash, Progress: 1, State: "uploading", SavePath: "/downloads"}
				fq.files[goodHash][0].Progress = 1
			}
			fq.mu.Unlock()
			n.tick(t.Context())
			old := n.jobs[deadHash]
			if old == nil || old.State != "failed" || !strings.Contains(old.Replacement, "S01E02") || len(n.bad) != 0 || !slices.ContainsFunc(n.activity(), func(row ActivityItem) bool {
				return row.DownloadID == deadHash && row.Status == "failed"
			}) {
				t.Fatalf("partial result: %+v, rows %+v", old, n.activity())
			}
			if automatic && n.jobs[goodHash].State != "done" {
				t.Fatalf("first replacement: %+v", n.jobs[goodHash])
			}
			req, _, err := a.missingRequest(t.Context(), show, false)
			if err != nil || !slices.Equal(req.EpisodeIDs, []int{10002}) {
				t.Fatalf("missing: %+v %v", req, err)
			}
			const nextHash = "3333333333333333333333333333333333333333"
			pr := httptest.NewServer(releasesProwlarr{results: []arr.SearchResult{
				{Title: "Show.S01E02.720p.WEB-DL-NEXT", IndexerID: 1, Indexer: "one", Protocol: "torrent", Seeders: ptr(10), Size: 1 << 30, MagnetURL: "magnet:?xt=urn:btih:" + nextHash},
			}})
			t.Cleanup(pr.Close)
			p := arr.NewProwlarr(pr.URL, "k")
			a.clients.Search.Close()
			a.clients.Prowlarr, a.clients.Search = p, search.NewEngine(p)
			t.Cleanup(a.clients.Search.Close)
			fq.mu.Lock()
			fq.refuseDelete = true
			fq.mu.Unlock()
			res, err = n.Replace(t.Context(), deadHash, "retry", false)
			if err != nil || len(res.Missing) != 0 || len(res.Grabs) != 1 || !fq.has(nextHash) || !fq.has(goodHash) || n.jobs[deadHash].State != "replaced" || !slices.Equal(n.jobs[nextHash].Wanted, [][2]int{{1, 2}}) {
				t.Fatalf("retry: %+v %v jobs=%+v", res, err, n.Jobs())
			}
		})
	}
}
