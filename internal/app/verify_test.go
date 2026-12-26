package app

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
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
			{Name: "Show.S01E02.mkv", Priority: qbit.PrioNormal},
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
	v := newVerification(a, t.TempDir())
	v.learn("sonarr", []arr.QueueRecord{{DownloadID: hash}})

	// The first episode is complete but not yet visible at the save path.
	v.tick(t.Context())
	early := v.mustRecord(hash)
	if early.State != "pending" || !early.triedEarly || early.Verdict == nil || early.Verdict.Level != verify.Skip {
		t.Fatalf("early check = %+v", early)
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

func TestVerifyPathMap(t *testing.T) {
	pm := pathMap("VERIFY_PATH_MAP", ` /downloads = /data/downloads , D:\Torrents=/torrents,/downloads/tv=/tv,broken`)
	cases := map[string]string{
		"/downloads/movies/M (2020)/m.mkv": "/data/downloads/movies/M (2020)/m.mkv",
		"/downloads/tv/Show/s01e01.mkv":    "/tv/Show/s01e01.mkv", // longest prefix wins
		`D:\Torrents\Show\e01.mkv`:         "/torrents/Show/e01.mkv",
		`d:\torrents\Show\e01.mkv`:         "/torrents/Show/e01.mkv", // drive letters ignore case
		"/downloadsX/a.mkv":                "/downloadsX/a.mkv",      // not a path prefix
		"/other/a.mkv":                     "/other/a.mkv",
		// What the download client joins from a Windows save path.
		joinClientPath(`D:\Torrents\`, "Show/e01.mkv"): "/torrents/Show/e01.mkv",
	}
	for in, want := range cases {
		if got := pm.Map(in); got != want {
			t.Errorf("Map(%q) = %q, want %q", in, got, want)
		}
	}
	if got := joinClientPath(`D:\Torrents\`, "Show/e01.mkv"); got != "D:/Torrents/Show/e01.mkv" {
		t.Errorf("join = %q", got)
	}
}

func TestVerifyLearnAndBlock(t *testing.T) {
	v := &Verification{recs: map[string]*VerifyRecord{}}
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
		rec.State, rec.Verdict = "done", &verify.Verdict{Level: verify.Fail, Summary: "only archives"}
	})
	got := v.annotate(rel)
	if !got.Rejected || len(got.Reasons) != 1 || got.Reasons[0] != "failed verification: only archives" {
		t.Fatalf("annotate = %+v", got)
	}
	// Same torrent under another title is caught by its hash.
	if !v.annotate(Release{Title: "x", InfoHash: "ABCDEF0123456789ABCDEF0123456789ABCDEF01"}).Rejected {
		t.Fatal("hash match")
	}
	v.mu.Lock()
	v.recs[r.Hash].Dismissed = true
	v.mu.Unlock()
	if v.annotate(rel).Rejected {
		t.Fatal("dismissed release must not be blocked")
	}
	var nilV *Verification
	if nilV.annotate(rel).Rejected || nilV.Enabled() || nilV.Records(0, 0) != nil {
		t.Fatal("nil verification must be inert")
	}
}
