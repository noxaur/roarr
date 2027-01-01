package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/verify"
)

func TestVerifyTickWaitsForCompletionAfterEarlySkip(t *testing.T) {
	const hash = "abcdef0123456789abcdef0123456789abcdef01"
	fq := &fakeQBit{
		torrent: qbit.Torrent{Hash: hash, Progress: 0.5, SavePath: t.TempDir()},
		files: []qbit.File{
			{Name: "Show.S01E01.mkv", Priority: qbit.PrioNormal, Progress: 1},
			{Index: 1, Name: "Show.S01E02.mkv", Priority: qbit.PrioNormal},
		},
	}
	var info, files atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/torrents/info":
			info.Add(1)
		case "GET /api/v2/torrents/files":
			files.Add(1)
		}
		fq.ServeHTTP(w, r)
	}))
	defer srv.Close()
	a := testApp(t, &Clients{QBit: qbit.New(srv.URL, "", "")})
	dir := t.TempDir()
	v := newVerification(a, dir)
	v.learn("sonarr", []arr.QueueRecord{{DownloadID: hash}})

	// The first episode is complete but not yet visible at the save path.
	v.tick(t.Context())
	early := v.mustRecord(hash)
	if early.State != "pending" || !early.triedEarly || early.Verdict == nil || early.Verdict.Level != verify.Skip {
		t.Fatalf("early check = %+v", early)
	}
	v = newVerification(a, dir)
	early = v.mustRecord(hash)
	if early.State != "pending" || !early.triedEarly {
		t.Fatalf("early check after restart = %+v", early)
	}
	initial := files.Load()
	added := time.Now().Add(-time.Hour).Unix()
	fq.mu.Lock()
	fq.torrent.AddedOn = added
	fq.mu.Unlock()
	for range 10 {
		v.tick(t.Context())
	}
	waiting := files.Load() - initial
	if r := v.mustRecord(hash); r.State != "pending" || r.Added.Unix() != added || r.Verdict != early.Verdict {
		t.Fatalf("while waiting = %+v", r)
	}

	fq.mu.Lock()
	fq.torrent.Progress, fq.files[1].Progress = 1, 1
	fq.mu.Unlock()
	v.tick(t.Context())
	final := files.Load() - initial - waiting
	t.Logf("GETs: info=%d files=%d (early=%d waiting=%d final=%d)", info.Load(), files.Load(), initial, waiting, final)
	if info.Load() != 12 || initial != 1 || waiting != 0 || final != 1 {
		t.Error("want one info GET per tick and one file list GET each at the early and final checks")
	}
	if r := v.mustRecord(hash); r.State != "done" || r.Verdict == nil || r.Verdict == early.Verdict {
		t.Fatalf("final check = %+v", r)
	}
}

func TestJoinClientPath(t *testing.T) {
	if got := joinClientPath(`D:\Torrents\`, "Show/e01.mkv"); got != "D:/Torrents/Show/e01.mkv" {
		t.Errorf("join = %q", got)
	}
}

func TestVerifyLearnAndBlock(t *testing.T) {
	dir := t.TempDir()
	v := newVerification(&App{}, dir)
	q := []arr.QueueRecord{
		{ID: 1, SeriesID: 7, EpisodeID: 101, Title: "Show.S01.1080p.WEB-DL.x264-FAKE", DownloadID: "ABCDEF0123456789ABCDEF0123456789ABCDEF01"},
		{ID: 2, SeriesID: 7, EpisodeID: 102, Title: "Show.S01.1080p.WEB-DL.x264-FAKE", DownloadID: "ABCDEF0123456789ABCDEF0123456789ABCDEF01"},
		{ID: 3, Title: "no id"},
	}
	v.learn("sonarr", q)
	v.learn("sonarr", q) // idempotent
	recs := v.Records(0, 0)
	if len(recs) != 1 {
		t.Fatalf("records = %+v", recs)
	}
	r := recs[0]
	if r.Hash != "abcdef0123456789abcdef0123456789abcdef01" || r.Kind != media.TV || r.SeriesID != 7 || !reflect.DeepEqual(r.EpisodeIDs, []int{101, 102}) || r.State != "pending" {
		t.Fatalf("record = %+v", r)
	}
	if len(v.Records(8, 0)) != 0 || len(v.Records(7, 0)) != 1 {
		t.Fatal("series filter")
	}

	rel := Release{Title: "Show.S01.1080p.WEB-DL.x264-FAKE"}
	if v.annotate(rel).Rejected {
		t.Fatal("pending release must not be blocked")
	}
	v.update(r.Hash, func(rec *VerifyRecord) {
		rec.State, rec.Rejected, rec.Verdict = "done", true, &verify.Verdict{Level: verify.Fail, Summary: "only archives"}
	})
	got := v.annotate(rel)
	if !got.Rejected || len(got.Reasons) != 1 || got.Reasons[0] != "failed verification: only archives" {
		t.Fatalf("annotate = %+v", got)
	}
	// Same torrent under another title is caught by its hash.
	if !v.annotate(Release{Title: "x", InfoHash: "ABCDEF0123456789ABCDEF0123456789ABCDEF01"}).Rejected {
		t.Fatal("hash match")
	}
	if _, err := v.Dismiss(r.Hash); err != nil {
		t.Fatal(err)
	}
	if v.annotate(rel).Rejected {
		t.Fatal("dismissal must unblock an already-searched release")
	}
	v = newVerification(&App{}, dir)
	if v.annotate(rel).Rejected {
		t.Fatal("dismissed release must not be blocked")
	}
	var nilV *Verification
	if nilV.annotate(rel).Rejected || nilV.Enabled() || nilV.Records(0, 0) != nil {
		t.Fatal("nil verification must be inert")
	}
}

func TestVerifyAnnotateAfterRestartAndPrune(t *testing.T) {
	dir := t.TempDir()
	v := newVerification(&App{}, dir)
	v.follow(VerifyRecord{Hash: badHash, Release: "Show.Σ.S01", Added: time.Now().Add(-31 * 24 * time.Hour)})
	v.update(badHash, func(r *VerifyRecord) {
		r.State, r.Verdict = "done", &verify.Verdict{Level: verify.Fail, Summary: "no video"}
	})
	if err := v.save(); err != nil {
		t.Fatal(err)
	}
	v = newVerification(&App{}, dir)
	rel := Release{Title: "ſhow.ς.s01", Reasons: []string{"existing"}}
	if got := v.annotate(rel); !got.Rejected || !slices.Equal(got.Reasons, []string{"existing", "failed verification: no video"}) {
		t.Fatalf("case-folded release after restart = %+v", got)
	}
	v.update(badHash, func(r *VerifyRecord) {
		r.Release, r.Rejected, r.Verdict = "İ.S01", true, nil
	})
	if v.annotate(rel).Rejected || v.annotate(Release{Title: "i.S01"}).Rejected {
		t.Fatal("stale release name or a match outside strings.EqualFold")
	}
	renamed := Release{Title: "another name", InfoHash: goodHash}
	if got := v.annotate(renamed, badHash); !got.Rejected || !slices.Equal(got.Reasons, []string{"thrown away after download"}) {
		t.Fatalf("secondary hash after update = %+v", got)
	}
	v.prune()
	if v.annotate(renamed, badHash).Rejected || v.annotate(Release{Title: "İ.S01"}).Rejected {
		t.Fatal("pruned record still blocks a search result")
	}
}

func TestVerifyReasonForSharedRelease(t *testing.T) {
	dir := t.TempDir()
	v := newVerification(&App{}, dir)
	now := time.Now()
	v.follow(VerifyRecord{Hash: goodHash, Release: "Show.S01", Added: now.Add(-time.Hour), Rejected: true})
	v.follow(VerifyRecord{Hash: badHash, Release: "SHOW.S01", Added: now, Verdict: &verify.Verdict{Level: verify.Fail, Summary: "no video"}})
	if err := v.save(); err != nil {
		t.Fatal(err)
	}
	const failed, discarded = "failed verification: no video", "thrown away after download"
	check := func(hash, want string, others ...string) {
		t.Helper()
		got := v.annotate(Release{Title: "Show.S01", InfoHash: hash}, others...)
		if !got.Rejected || !slices.Equal(got.Reasons, []string{want}) {
			t.Fatalf("hash %q, alternatives %v: got %v, want %q", hash, others, got.Reasons, want)
		}
	}
	check("", failed)
	v = newVerification(&App{}, dir)
	check("", failed)
	check(goodHash, discarded, badHash)
	check(deadHash, discarded, goodHash)
	v.update(goodHash, func(r *VerifyRecord) { r.Added = now })
	check("", discarded) // equal timestamps, smaller hash first
	v.update(goodHash, func(r *VerifyRecord) { r.Added = now.Add(-time.Hour) })
	check("", failed)
	if _, err := v.Dismiss(badHash); err != nil {
		t.Fatal(err)
	}
	check("", discarded)
}

func TestSearchReflectsRecheckedHybrid(t *testing.T) {
	magnet := "magnet:?xt=urn:btih:" + goodHash + "&xt=urn:btmh:1220" + badHash + strings.Repeat("0", 24)
	a := searchApp(t, []arr.SearchResult{{
		Title: "The.Expanse.S02E01.1080p.WEB-DL.H264-GRP", Size: 1 << 30, Seeders: ptr(50),
		Indexer: "one", IndexerID: 1, Protocol: "torrent", MagnetURL: magnet,
	}})
	v := newVerification(a, t.TempDir())
	a.Verify = v
	v.tools, v.runner = verify.Tools{FFprobe: "test"}, silentVideo
	dir := t.TempDir()
	writeLib(t, filepath.Join(dir, "video.mkv"))
	v.learn("sonarr", []arr.QueueRecord{{DownloadID: badHash, Title: "Renamed", Status: "completed", OutputPath: dir}})
	check := func(want ...string) {
		t.Helper()
		s, err := a.Search(t.Context(), Target{Kind: media.TV, Series: testShow()}, Scope{Seasons: []int{2}}, func(SearchEvent) {})
		if err != nil || s.count() != 1 {
			t.Fatalf("search: %v, %v", s, err)
		}
		if got := s.All()[0]; got.Rejected != (len(want) > 0) || !slices.Equal(got.Reasons, want) {
			t.Fatalf("rejected %v, reasons %v, want %v", got.Rejected, got.Reasons, want)
		}
	}
	check()
	exe := filepath.Join(dir, "install.exe")
	writeLib(t, exe)
	r, err := v.Recheck(t.Context(), badHash)
	if err != nil || !r.Failed() {
		t.Fatalf("expected failed recheck: %+v, %v", r.Verdict, err)
	}
	check("failed verification: " + r.Verdict.Summary)
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	if r, err := v.Recheck(t.Context(), badHash); err != nil || r.Failed() {
		t.Fatalf("clean recheck: %+v, %v", r.Verdict, err)
	}
	check()
}

func TestRecheckReportsFileListFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/torrents/info" {
			w.Write([]byte(`[{"hash":"` + deadHash + `"}]`))
			return
		}
		http.Error(w, "file list unavailable", 503)
	}))
	defer srv.Close()
	a := testApp(t, &Clients{QBit: qbit.New(srv.URL, "", "")})
	v := newVerification(a, t.TempDir())
	v.tools.FFprobe = "ffprobe"
	v.learn("sonarr", []arr.QueueRecord{{DownloadID: deadHash}})
	if _, err := v.Recheck(t.Context(), deadHash); err == nil || !strings.Contains(err.Error(), "file list unavailable") {
		t.Fatalf("err=%v", err)
	}
}

func TestVerifyRecheckWaitsForTorrent(t *testing.T) {
	fq := &fakeQBit{torrent: qbit.Torrent{Hash: badHash, Progress: 0.25, SavePath: t.TempDir()}, files: []qbit.File{
		{Name: "Show.S01E04.mkv", Priority: qbit.PrioNormal, Size: 1 << 30},
		{Index: 1, Name: "Show.S01E03.mkv.!qB", Priority: qbit.PrioNormal, Size: 1 << 30},
		{Index: 2, Name: "Show.S01E01.mkv", Priority: qbit.PrioSkip, Size: 1 << 30, Progress: 1},
		{Index: 3, Name: "Show.S01E02.mkv", Priority: qbit.PrioNormal, Size: 1 << 20, Progress: 1},
		{Index: 4, Name: "Show.S01E01.Sample.mkv", Priority: qbit.PrioNormal, Size: 1 << 30, Progress: 1},
		{Index: 5, Name: "Show.S01E01.Other.mkv", Priority: qbit.PrioNormal, Size: 1 << 30, Progress: 1},
	}}
	a := nativeTestApp(t, t.TempDir(), fq)
	v := newVerification(a, a.DataDir)
	v.tools.FFprobe = "test"
	v.follow(VerifyRecord{Hash: badHash, Source: "sonarr", Kind: media.TV, planned: []int{0, 1, 2, 3, 4}})
	for _, progress := range []float64{0.25, 1} {
		fq.mu.Lock()
		fq.files[0].Progress = progress
		fq.mu.Unlock()
		r, err := v.Recheck(t.Context(), badHash)
		if !errors.Is(err, ErrVerifyNotReady) || r.State != "pending" || r.Verdict != nil {
			t.Fatalf("E04 at %v with E03 incomplete: %+v, %v", progress, r, err)
		}
	}
	fq.mu.Lock()
	fq.files[1].Progress = 1
	fq.mu.Unlock()
	r, err := v.Recheck(t.Context(), badHash)
	if err != nil || r.State != "pending" || !r.triedEarly || r.Verdict == nil || filepath.Base(r.Verdict.File) != "Show.S01E03.mkv" {
		t.Fatalf("early recheck: %+v, %v", r, err)
	}
}

func TestVerifyRejectsDeselectedExecutableBeforeVideoFinishes(t *testing.T) {
	fq := &fakeQBit{torrent: qbit.Torrent{Hash: badHash, Progress: 0.1}, files: []qbit.File{
		{Name: "Show.S01E01.mkv", Priority: qbit.PrioNormal, Progress: 0.1},
		{Index: 1, Name: "Show.S01E02.mkv", Priority: qbit.PrioNormal},
		{Index: 2, Name: "install.exe.!qB", Priority: qbit.PrioSkip},
	}}
	a := nativeTestApp(t, t.TempDir(), fq)
	v := newVerification(a, a.DataDir)
	v.tools.FFprobe = "test"
	v.learn("sonarr", []arr.QueueRecord{{DownloadID: badHash}})
	if r, err := v.Recheck(t.Context(), badHash); err != nil || !r.Failed() || r.Verdict.File != "" || !strings.Contains(r.Verdict.Summary, "install.exe") {
		t.Fatalf("deselected executable: %+v, %v", r.Verdict, err)
	}
}

func BenchmarkTorrentFilesPendingPack(b *testing.B) {
	for _, tc := range []struct {
		name     string
		finished int
	}{{"none", 0}, {"only-E02", 2}} {
		b.Run(tc.name, func(b *testing.B) {
			fq := &fakeQBit{torrent: qbit.Torrent{Hash: badHash, Progress: 0.1, SavePath: "/downloads"}}
			for i := range 240 {
				name := fmt.Sprintf("A.Show.Complete/Season %02d/A.Show.S%02dE%02d.1080p.WEB-DL.DDP5.1.H.264-GROUP.mkv", i/24+1, i/24+1, i%24+1)
				f := qbit.File{Index: i, Name: name, Size: 1 << 30, Priority: qbit.PrioNormal, Progress: 0.1}
				if i+1 == tc.finished {
					f.Progress = 1
				}
				fq.files = append(fq.files, f)
			}
			rand.New(rand.NewPCG(13, 17)).Shuffle(len(fq.files), func(i, j int) { fq.files[i], fq.files[j] = fq.files[j], fq.files[i] })
			srv := httptest.NewServer(fq)
			defer srv.Close()
			c := &Clients{QBit: qbit.New(srv.URL, "", "")}
			b.ReportAllocs()
			for b.Loop() {
				files, ready, err := torrentFiles(b.Context(), c, fq.torrent, VerifyRecord{Kind: media.TV}, nil)
				if err != nil || ready || len(files) != len(fq.files) {
					b.Fatalf("%d files, ready=%v, err=%v", len(files), ready, err)
				}
			}
		})
	}
}

const silentVideo = probeRunner(`{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1920,"height":1080}],"format":{"format_name":"matroska,webm","duration":"2400"}}`)

func TestVerifyRecheckUsesOriginalFilesAfterRestart(t *testing.T) {
	for _, native := range []bool{false, true} {
		name := "other client"
		if native {
			name = "native"
		}
		t.Run(name, func(t *testing.T) {
			a, _, dir := nativeLibraryApp(t)
			fq := &fakeQBit{torrent: qbit.Torrent{Hash: badHash, Progress: 1, SavePath: "/downloads"}, files: []qbit.File{
				{Name: "Show.S01E01.mkv", Priority: qbit.PrioNormal, Progress: 1},
				{Index: 1, Name: "other.exe", Priority: qbit.PrioNormal, Progress: 1},
			}}
			srv := httptest.NewServer(fq)
			defer srv.Close()
			a.clients.QBit = qbit.New(srv.URL, "", "")
			open := func() *Verification {
				v := newVerification(a, a.DataDir)
				v.tools, v.runner = verify.Tools{FFprobe: "test"}, silentVideo
				return v
			}
			v := open()
			hash := "nzb"
			src := filepath.Join(dir, "downloads", "Show.S01E01.mkv")
			writeLib(t, src)
			if native {
				hash = badHash
				if err := v.beforeImport(t.Context(), importer.Candidate{Title: importer.Title{Kind: media.TV, Title: "Show"}, Release: "Show.S01E01.1080p", Source: src, Hash: hash, Subtitles: []importer.SubtitleRef{{File: importer.SourceFile{Rel: "Show.en.srt", Size: 800}, Info: importer.SubtitleInfo{Lang: "en"}}}}); err != nil {
					t.Fatal(err)
				}
			} else {
				v.learn("sonarr", []arr.QueueRecord{{DownloadID: hash, Title: "Show.S01E01.1080p", Status: "completed", OutputPath: filepath.Dir(src)}})
				if _, err := v.Recheck(t.Context(), hash); err != nil {
					t.Fatal(err)
				}
			}
			before := v.mustRecord(hash)
			v = open()
			r, err := v.Recheck(t.Context(), hash)
			if err != nil || r.Verdict == nil || r.Verdict.File != src || r.Verdict.Level != verify.Warn || r.Verdict.Summary != before.Verdict.Summary {
				t.Fatalf("recheck of %s: %+v, %v", src, r.Verdict, err)
			}
			data, err := json.Marshal(r)
			if err != nil || strings.Contains(string(data), "outputPath") || strings.Contains(string(data), "Show.en.srt") {
				t.Fatalf("unexpected output path in API: %s, %v", data, err)
			}
			if native {
				if r.Verdict.Media == nil || !slices.Contains(r.Verdict.Media.Subtitles, "eng srt sidecar") {
					t.Fatalf("recheck lost matched subtitles: %+v", r.Verdict.Media)
				}
				if err := os.Remove(src); err != nil {
					t.Fatal(err)
				}
				if _, err := v.Recheck(t.Context(), hash); err == nil || v.mustRecord(hash).Verdict.Level != verify.Warn {
					t.Fatalf("missing source overwrote original warning: %v", err)
				}
			}
		})
	}
}

func TestVerifyLearnsDirectPacksOutsideTheQueue(t *testing.T) {
	dir := t.TempDir()
	const name = "Show.S02E05.mkv"
	writeLib(t, filepath.Join(dir, name))
	fq := &fakeQBit{torrent: qbit.Torrent{Hash: badHash, Progress: 1, SavePath: dir}, files: []qbit.File{
		{Name: "Show.S01E01.mkv", Progress: 1, Priority: qbit.PrioNormal},
		{Index: 1, Name: "Show.S01E05.mkv", Priority: qbit.PrioSkip},
		{Index: 2, Name: name, Progress: 1, Priority: qbit.PrioNormal},
	}}
	a := nativeTestApp(t, dir, fq)
	queued := arr.NewSonarr(fakeArr(t, map[string]string{
		"/api/v3/queue":    fmt.Sprintf(`{"totalRecords":1,"records":[{"downloadId":%q,"seriesId":7,"episodeId":105}]}`, badHash),
		"/api/v3/series/7": `{"id":7,"title":"Show","runtime":45}`,
	}), "k")
	a.clients.Sonarr = queued
	a.Watch = newWatchFirst(a, dir)
	a.Watch.Track(WatchJob{Hash: badHash, Title: "Show.S01-S02", SeriesID: 7, AddedPaused: true})
	v := newVerification(a, dir)
	v.tools, v.runner = verify.Tools{FFprobe: "test"}, silentVideo
	v.tick(t.Context())
	if got := v.mustRecord(badHash); got.Verdict != nil {
		t.Fatalf("judged the pack before an episode was selected: %+v", got.Verdict)
	}

	a.clients.Sonarr = arr.NewSonarr(fakeArr(t, map[string]string{
		"/api/v3/queue":    `{"totalRecords":0,"records":[]}`,
		"/api/v3/series/7": `{"id":7,"title":"Show","runtime":45}`,
	}), "k")
	a.Watch.Track(WatchJob{Hash: badHash, Title: "Show.S01-S02", SeriesID: 7, SeriesTitle: "Show", TvdbID: 17, AddedPaused: true, Started: true,
		Files: []WatchFile{
			{Index: 1, Name: "Show.S01E05.mkv", EpisodeIDs: []int{105}, Skipped: true},
			{Index: 2, Name: name, EpisodeIDs: []int{205}, Imported: true},
		}})
	a.Watch.jobs[badHash].State = "done"
	a.Watch.save()
	a.Watch = newWatchFirst(a, dir)
	v.tick(t.Context())
	r := v.mustRecord(badHash)
	if r.Source != "sonarr" || r.SeriesID != 7 || r.TvdbID != 17 || !reflect.DeepEqual(r.EpisodeIDs, []int{205}) || r.Verdict == nil || r.Verdict.File != filepath.Join(dir, name) || r.Verdict.Level != verify.Warn {
		t.Fatalf("direct pack %+v, verdict %+v", r, r.Verdict)
	}
	a.clients.Sonarr = queued
	a.Watch.Remove(badHash)
	v.tick(t.Context())
	if !slices.Equal(v.mustRecord(badHash).EpisodeIDs, []int{205}) {
		t.Errorf("queue added a skipped episode: %v", v.mustRecord(badHash).EpisodeIDs)
	}
	if got := v.Records(7, 0); len(got) != 1 || got[0].Verdict != r.Verdict {
		t.Fatalf("duplicate verification: %+v", got)
	}
	v = newVerification(a, dir)
	v.tools, v.runner = verify.Tools{FFprobe: "test"}, silentVideo
	checked, err := v.Recheck(t.Context(), badHash)
	if err != nil || checked.Verdict == nil || checked.Verdict.File != filepath.Join(dir, name) {
		t.Fatalf("recheck after watch job expired: %+v, %v", checked.Verdict, err)
	}
	fq.mu.Lock()
	fq.files[2].Priority = qbit.PrioSkip
	fq.mu.Unlock()
	if _, err := v.Recheck(t.Context(), badHash); err == nil || v.mustRecord(badHash).Verdict != checked.Verdict {
		t.Fatalf("no planned video left: %+v, %v", v.mustRecord(badHash), err)
	}
	fq.mu.Lock()
	fq.files = append(fq.files, qbit.File{Index: 3, Name: "install.exe", Priority: qbit.PrioSkip})
	fq.mu.Unlock()
	if got, err := v.Recheck(t.Context(), badHash); err != nil || !got.Failed() || !strings.Contains(got.Verdict.Summary, "install.exe") {
		t.Fatalf("deselected executable escaped verification: %+v, %v", got.Verdict, err)
	}
}

func TestVerifyLearnsLateQueueIDs(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	a.clients.Sonarr = arr.NewSonarr(fakeArr(t, map[string]string{
		"/api/v3/queue": `{"totalRecords":1,"records":[{"downloadId":"sonarr","seriesId":7,"episodeId":42,"series":{"title":"Show","tvdbId":71}}]}`,
	}), "k")
	a.clients.Radarr = arr.NewRadarr(fakeArr(t, map[string]string{
		"/api/v3/queue": `{"totalRecords":1,"records":[{"downloadId":"radarr","movie":{"id":9,"title":"Film","tmdbId":91}}]}`,
	}), "k")
	v := newVerification(a, dir)
	for _, source := range []string{"sonarr", "radarr"} {
		v.learn(source, []arr.QueueRecord{{DownloadID: source}})
		v.recs[source].State = "done"
	}
	v.save()
	v.tick(t.Context())
	v = newVerification(a, dir)
	v.learn("sonarr", []arr.QueueRecord{{DownloadID: "sonarr", SeriesID: 8, EpisodeID: 33}, {DownloadID: "radarr", SeriesID: 8, EpisodeID: 33}})
	if r := v.mustRecord("sonarr"); r.SeriesID != 7 || r.TvdbID != 71 || r.Title != "Show" || !reflect.DeepEqual(r.EpisodeIDs, []int{42}) {
		t.Errorf("series: %+v", r)
	}
	if r := v.mustRecord("radarr"); r.MovieID != 9 || r.TmdbID != 91 || r.Title != "Film" || r.SeriesID != 0 || len(r.EpisodeIDs) > 0 {
		t.Errorf("movie: %+v", r)
	}
}

func TestVerifyKeepsLateOutputPath(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "downloads", "Show.S01E01.mkv")
	sonarr := arr.NewSonarr(fakeArr(t, map[string]string{
		"/api/v3/queue": fmt.Sprintf(`{"totalRecords":1,"records":[{"downloadId":"nzb","status":"completed","outputPath":%q}]}`, filepath.Dir(src)),
	}), "k")
	a := testApp(t, &Clients{Sonarr: sonarr})
	v := newVerification(a, dir)
	v.learn("sonarr", []arr.QueueRecord{{DownloadID: "nzb"}})
	v.save()
	v.tick(t.Context())
	// The download folder becomes visible only after Sonarr clears its queue.
	a.clients.Sonarr = nil
	writeLib(t, src)
	v = newVerification(a, dir)
	v.tools, v.runner = verify.Tools{FFprobe: "test"}, silentVideo
	r, err := v.Recheck(t.Context(), "nzb")
	if err != nil || r.Verdict == nil || r.Verdict.File != src {
		t.Fatalf("recheck: %+v, %v", r.Verdict, err)
	}
}

type cancelProbe struct{ cancel context.CancelFunc }

func (p cancelProbe) Output(context.Context, string, ...string) ([]byte, error) {
	p.cancel()
	return nil, context.Canceled
}

func TestVerifyCanceledRecheckKeepsPreviousVerdict(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "video.mkv")
	writeLib(t, src)
	v := newVerification(testApp(t, &Clients{}), dir)
	v.tools, v.runner = verify.Tools{FFprobe: "test"}, silentVideo
	v.learn("sonarr", []arr.QueueRecord{{DownloadID: "nzb", Status: "completed", OutputPath: src}})
	before, err := v.Recheck(t.Context(), "nzb")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	v.runner = cancelProbe{cancel}
	_, err = v.Recheck(ctx, "nzb")
	if r := v.mustRecord("nzb"); !errors.Is(err, context.Canceled) || r.State != "done" || r.Verdict != before.Verdict {
		t.Fatalf("canceled recheck: %+v, %v", r, err)
	}
}

func TestVerifyReportsUnsavedActions(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "video.mkv")
	writeLib(t, src)
	v := newVerification(testApp(t, &Clients{}), dir)
	v.tools, v.runner = verify.Tools{FFprobe: "test"}, silentVideo
	v.learn("sonarr", []arr.QueueRecord{{DownloadID: "nzb", Status: "completed", OutputPath: src}})
	v.save()
	if err := os.Mkdir(v.path+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Recheck(t.Context(), "nzb"); err == nil {
		t.Error("recheck succeeded despite failed save")
	}
	if _, err := v.finishRegrab("nzb", false, "", &AutoResult{Message: "Nothing is missing."}, nil); err == nil {
		t.Error("re-grab succeeded despite failed save")
	}
	if err := os.Remove(v.path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	v.tick(t.Context())
	if got := newVerification(v.app, dir).mustRecord("nzb"); got.Verdict == nil || got.Regrab == nil {
		t.Fatalf("save did not recover: %+v", got)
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
