package app

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/verify"
)

func TestNativeVerifyPack(t *testing.T) {
	tools := verify.FindTools()
	if testing.Short() || tools.FFprobe == "" || tools.FFmpeg == "" {
		t.Skip("needs ffprobe and ffmpeg")
	}
	dir := t.TempDir()
	encode := func(name string, args ...string) string {
		t.Helper()
		out := filepath.Join(dir, name+".mkv")
		cmd := exec.CommandContext(t.Context(), tools.FFmpeg, append(append([]string{"-nostdin", "-v", "error"}, args...), out)...)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, b)
		}
		return out
	}
	video := encode("video", "-f", "lavfi", "-i", "testsrc2=size=480x180:rate=1/4:duration=320,crop=320:180:2*n:0",
		"-f", "lavfi", "-i", "anullsrc=r=8000:cl=mono:d=320", "-c:v", "libx264", "-threads", "1", "-g", "1", "-preset", "ultrafast", "-c:a", "aac")
	original := encode("original", "-i", video, "-c", "copy")
	audio := encode("audio", "-i", video, "-vn", "-c:a", "copy")
	silent := encode("silent", "-i", video, "-an", "-c:v", "copy")

	for _, tc := range []struct {
		name, first, second string
		outage              bool
	}{
		{"later fake", video, audio, false},
		{"probe returns to fake", silent, audio, true},
		{"probe returns to good video", video, video, true},
		{"early warning", silent, video, false},
		{"late warning", video, silent, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			download := filepath.Join(root, "downloads")
			if err := os.Mkdir(download, 0755); err != nil {
				t.Fatal(err)
			}
			link := func(src, name string) qbit.File {
				t.Helper()
				if err := os.Link(src, filepath.Join(download, name)); err != nil {
					t.Fatal(err)
				}
				info, err := os.Stat(src)
				if err != nil {
					t.Fatal(err)
				}
				return qbit.File{Name: name, Size: info.Size(), Priority: 1, Progress: 1}
			}
			first := link(tc.first, "Show.S01E01.mkv")
			second := link(tc.second, "Show.S01E02-E03.mkv")
			second.Index, second.Progress = 1, 0.1
			fq := &fakeQBit{prio: map[string]string{},
				torrent: qbit.Torrent{Hash: goodHash, Name: "Show.S01", SavePath: "/downloads", Progress: 0.6, State: "downloading", Category: "roarr", AddedOn: 123},
				files:   []qbit.File{first, second}}
			boot := func() *App {
				a := nativeTestApp(t, root, fq)
				a.Verify = newVerification(a, a.DataDir)
				a.Hooks.BeforeImport(a.Verify.beforeImport)
				return a
			}
			a := boot()
			show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7,
				Episodes: []importer.Episode{{Season: 1, Number: 1}, {Season: 1, Number: 2}, {Season: 1, Number: 3}}}
			if err := a.Native.Store().PutTitle(show); err != nil {
				t.Fatal(err)
			}
			var old importer.FileRecord
			if tc.outage || tc.second == audio {
				prior := link(original, "old.mkv")
				res, err := a.Native.Importer().Import(t.Context(), importer.Request{Title: show, Hash: deadHash,
					Placement: importer.Placement{Season: 1, Episodes: []int{2}, Video: importer.SourceFile{Path: filepath.Join(download, prior.Name), Rel: prior.Name}}})
				if err != nil {
					t.Fatal(err)
				}
				old, _ = a.Native.Store().Record(res.Path)
				if err := os.Remove(old.Source); err != nil {
					t.Fatal(err)
				}
			}
			assertOld := func() {
				t.Helper()
				rec, ok := a.Native.Store().Record(old.Path)
				before, _ := os.Stat(original)
				after, err := os.Stat(old.Path)
				if !ok || rec.Hash != deadHash || err != nil || !os.SameFile(before, after) || a.Native.Store().HasEpisode(show.Key(), 1, 3) {
					t.Fatalf("lost the good episode or imported unchecked media: %+v, %v", a.Native.Store().Files(show.Key()), err)
				}
			}
			if err := a.Native.Track(NativeJob{Hash: goodHash, SeedCategory: "roarr", Release: "Show.S01", Kind: media.TV, TitleName: show.Title, TitleKey: show.Key(), Wanted: [][2]int{{1, 1}, {1, 2}, {1, 3}}}); err != nil {
				t.Fatal(err)
			}
			a.Native.tick(t.Context())
			a = boot()
			r := a.Verify.mustRecord(goodHash)
			if !a.Native.Store().HasEpisode(show.Key(), 1, 1) || r.Verdict == nil || tc.first == video && r.Verdict.Level != verify.Pass || tc.first == silent && r.Verdict.Level != verify.Warn {
				t.Fatalf("first episode did not import on its own: %+v", r.Verdict)
			}
			fq.mu.Lock()
			fq.torrent.Progress, fq.torrent.State, fq.files[1].Progress = 1, "stoppedUP", 1
			fq.mu.Unlock()
			if tc.outage {
				a.Verify.tools.FFprobe = filepath.Join(root, "offline")
				a.Native.tick(t.Context())
				a.Native.started = time.Now().Add(-time.Hour)
				a.Native.jobs[goodHash].CompletedAt = a.Native.started
				a.Native.tick(t.Context())
				a.Native.cleanFinished(t.Context())
				a = boot()
				assertOld()
				r = a.Verify.mustRecord(goodHash)
				act := a.Native.activity()
				if r.State != "pending" || r.Verdict == nil || r.Verdict.Level != verify.Skip || r.Blocked() || len(act) != 1 || !strings.Contains(strings.Join(act[0].Messages, " "), "ffprobe") {
					t.Fatalf("missing retry state: %+v, activity %+v", r, act)
				}
				if tc.first == silent {
					// Keeping E01's warning must not let E02-E03 skip its probe.
					if _, err := a.Verify.Dismiss(goodHash); !errors.Is(err, ErrVerifyNotReady) {
						t.Fatalf("accepted an unresolved probe: %v", err)
					}
					name := filepath.Base(a.Native.Jobs()[0].Files[0].Dest)
					if _, err := a.Verify.DismissFile(goodHash, name); err != nil {
						t.Fatal(err)
					}
					a = boot()
					if got := a.Verify.mustRecord(goodHash); got.Dismissed || got.State != "pending" || got.FileVerdicts[name] != nil {
						t.Fatalf("dismissal affected a pending sibling: %+v", got)
					}
				}
			}
			a.Native.tick(t.Context())
			a = boot()
			r = a.Verify.mustRecord(goodHash)
			j := a.Native.Jobs()[0]
			if tc.second == audio {
				assertOld()
				if !j.Bad || !r.Failed() || !strings.Contains(r.Verdict.Summary, "no video stream") || !strings.HasSuffix(r.Verdict.File, second.Name) {
					t.Fatalf("wrong file judged: %+v, job %+v", r.Verdict, j)
				}
				r, err := a.Verify.Recheck(t.Context(), goodHash)
				if err != nil || !r.Failed() || !strings.HasSuffix(r.Verdict.File, second.Name) || r.Regrab != nil {
					t.Fatalf("manual recheck: %+v, %v", r, err)
				}
				return
			}
			if j.State != "done" || !a.Native.Store().HasEpisode(show.Key(), 1, 3) {
				t.Fatalf("video was not imported: %+v", j)
			}
			want := verify.Pass
			if tc.first == silent || tc.second == silent {
				want = verify.Warn
			}
			if r.State != "done" || r.Verdict.Level != want {
				t.Fatalf("wrong pack result: %+v", r.Verdict)
			}
			if want == verify.Warn {
				warned := j.Files[0].Dest
				if tc.second == silent {
					warned = j.Files[1].Dest
				}
				if len(r.FileVerdicts) != 1 || r.FileVerdicts[filepath.Base(warned)] == nil {
					t.Fatalf("warning on wrong file: %+v", r.FileVerdicts)
				}
			}
			if err := os.RemoveAll(download); err != nil {
				t.Fatal(err)
			}
			a = boot()
			r, err := a.Verify.Recheck(t.Context(), goodHash)
			if err != nil || r.Verdict.Level != want || !strings.HasPrefix(r.Verdict.File, filepath.Join(root, "tv")) {
				t.Fatalf("after cleanup: %+v, %v", r.Verdict, err)
			}
		})
	}
}

func TestNativeProbeWaitDoesNotExtendMissingFileTimeout(t *testing.T) {
	a, _ := nativeMovieApp(t, string(silentVideo))
	j := a.Native.jobs["abc"]
	src := filepath.Join(filepath.Dir(a.DataDir), "downloads", j.Release, j.Release+".mkv")
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	a.Native.tick(t.Context())
	a.Native.started = time.Now().Add(-time.Hour)
	j.CompletedAt = a.Native.started
	a.Native.tick(t.Context())
	if j.State != "failed" || j.Bad || !strings.Contains(j.Message, "never imported") {
		t.Fatalf("a missing source entered the verification wait: %+v", j)
	}
}

func TestNativeProbeSettings(t *testing.T) {
	for _, tc := range []struct {
		name                string
		enabled             *bool
		configured, pending bool
	}{
		{"off", ptr(false), true, false},
		{"auto without probe", nil, false, false},
		{"auto with configured probe", nil, true, true},
		{"on", ptr(true), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _, dir := nativeLibraryApp(t)
			if _, err := a.Settings.Update(func(s *config.Settings) { s.Verify.Enabled = tc.enabled }); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			t.Setenv("FFPROBE_PATH", "")
			if tc.configured {
				t.Setenv("FFPROBE_PATH", filepath.Join(dir, "ffprobe"))
			}
			v := newVerification(a, a.DataDir)
			src := filepath.Join(dir, "Show.S01E02.mkv")
			writeLib(t, src)
			c := importer.Candidate{Hash: goodHash, Title: importer.Title{Kind: media.TV, Title: "Show"}, Source: src}
			err := v.beforeImport(t.Context(), c)
			rec, ok := v.Record(goodHash)
			if tc.pending {
				if !errors.Is(err, importer.ErrRetryLater) || !ok || rec.State != "pending" || rec.Blocked() {
					t.Fatalf("probe outage: %+v, %v", rec, err)
				}
			} else if err != nil || ok {
				t.Fatalf("verification disabled: %+v, %v", rec, err)
			}
			// Restore the probe without restarting roarr.
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(exe, filepath.Join(dir, "ffprobe")); err != nil {
				t.Fatal(err)
			}
			v.runner = silentVideo
			if err := v.beforeImport(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			got, ok := v.Record(goodHash)
			if tc.enabled != nil && !*tc.enabled {
				if ok {
					t.Fatal("explicit off ignored after probe returned")
				}
			} else if !ok || got.State != "done" || got.Verdict.Level != verify.Warn {
				t.Fatalf("probe did not recover: %+v", got)
			}
		})
	}
}

func TestNativeRecheckAfterCleanup(t *testing.T) {
	a, qb, dir := nativeLibraryApp(t)
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7}
	store := a.Native.Store()
	if err := store.PutTitle(show); err != nil {
		t.Fatal(err)
	}
	file := importer.FileRecord{
		Hash: goodHash, TitleKey: show.Key(), Season: 1, Episodes: []int{1},
		Source: filepath.Join(dir, "downloads", "Show.S01E01.mkv"),
		Path:   filepath.Join(dir, "tv", "Show - S01E01.mkv"),
	}
	writeLib(t, file.Path)
	if err := store.Put(file); err != nil {
		t.Fatal(err)
	}
	// A pre-upgrade skip is the only surviving record of the download.
	old := savedVerification{VerifyRecord: &VerifyRecord{
		Hash: goodHash, Source: "roarr", Kind: show.Kind, TmdbID: show.TmdbID, Title: show.Title, State: "done", Added: time.Now().Add(-8 * 24 * time.Hour),
		Verdict: &verify.Verdict{Level: verify.Skip, File: file.Source, Checks: []verify.Check{{Name: "streams", Level: verify.Skip, Reason: "ffprobe could not start"}}},
	}, OutputPath: file.Source, Sidecars: []verify.Sidecar{{Name: "Show.S01E01.en.srt", Lang: "eng", Size: 800}}}
	b, err := json.Marshal([]savedVerification{old})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.DataDir, "verify.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	a.Native = newNative(a, a.DataDir)
	v := newVerification(a, a.DataDir)
	if got := v.mustRecord(goodHash); got.State != "pending" || got.Blocked() {
		t.Fatalf("lost outstanding stream check: %+v", got)
	}
	v.tools, v.runner = verify.Tools{FFprobe: "test"}, silentVideo
	v.tick(t.Context())
	v = newVerification(a, a.DataDir)
	r := v.mustRecord(goodHash)
	if r.State != "done" || r.Verdict.Level != verify.Warn || r.Verdict.File != file.Path || !slices.Contains(r.Verdict.Media.Subtitles, "eng srt sidecar") {
		t.Fatalf("lost the original file or its sidecars: %+v", r.Verdict)
	}

	v.tools, v.runner = verify.Tools{FFprobe: "test"}, probeRunner(`{"streams":[{"codec_type":"audio"}]}`)
	for _, mismatch := range []string{"hash", "source", "title"} {
		other := file
		switch mismatch {
		case "hash":
			other.Hash = deadHash
		case "source":
			other.Source += ".other.mkv"
		case "title":
			other.TitleKey = "tv:tmdb:8"
		}
		if err := a.Native.Store().Put(other); err != nil {
			t.Fatal(err)
		}
		if _, err := v.Recheck(t.Context(), goodHash); err == nil || v.mustRecord(goodHash).Verdict != r.Verdict {
			t.Fatalf("used another file with a different %s or lost the warning", mismatch)
		}
	}
	if err := a.Native.Store().Put(file); err != nil {
		t.Fatal(err)
	}
	r, err = v.Recheck(t.Context(), goodHash)
	if err != nil || !r.Failed() || r.Regrab != nil || r.Rejected || len(qb.got()) != 0 || !fileExists(file.Path) {
		t.Fatalf("manual recheck changed the library or scheduled replacement: %+v, %v", r, err)
	}
	v.tools, v.runner = verify.Tools{FFprobe: filepath.Join(dir, "offline")}, verify.ExecRunner{}
	if _, err := v.Recheck(t.Context(), goodHash); err == nil || !newVerification(a, a.DataDir).mustRecord(goodHash).Failed() {
		t.Fatal("a probe outage cleared an established failure")
	}
}

func TestNativeDismissalDoesNotClearAnotherVideo(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	v := newVerification(a, a.DataDir)
	v.tools, v.runner = verify.Tools{FFprobe: "test"}, silentVideo
	c := importer.Candidate{Hash: goodHash, Title: importer.Title{Kind: media.TV, Title: "Show"}, Source: filepath.Join(dir, "Show.S01E01.mkv")}
	writeLib(t, c.Source)
	if err := v.beforeImport(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Dismiss(goodHash); err != nil {
		t.Fatal(err)
	}
	v = newVerification(a, a.DataDir)
	v.tools, v.runner = verify.Tools{FFprobe: "test"}, probeRunner(`{"streams":[{"codec_type":"audio"}]}`)
	if err := v.beforeImport(t.Context(), c); err != nil {
		t.Fatalf("dismissal forgotten: %v", err)
	}
	c.Source = filepath.Join(dir, "Show.S01E02.mkv")
	writeLib(t, c.Source)
	if err := v.beforeImport(t.Context(), c); !errors.Is(err, importer.ErrBadRelease) || !v.mustRecord(goodHash).Failed() {
		t.Fatalf("dismissal accepted a sibling: %v", err)
	}
}

func TestNativePendingWithFailedSibling(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	show := importer.Title{Kind: media.TV, TmdbID: 7, Title: "Show"}
	first := importer.FileRecord{Hash: goodHash, TitleKey: show.Key(), Season: 1, Episodes: []int{1},
		Source: filepath.Join(dir, "downloads", "Show.S01E01.mkv"), Path: filepath.Join(dir, "tv", "Show - S01E01.mkv")}
	writeLib(t, first.Path)
	writeLib(t, first.Source)
	if err := a.Native.Store().Put(first); err != nil {
		t.Fatal(err)
	}
	v := newVerification(a, a.DataDir)
	v.tools.FFprobe = filepath.Join(dir, "offline")
	c := importer.Candidate{Hash: goodHash, Title: show, Source: first.Source, Dest: first.Path}
	if err := v.beforeImport(t.Context(), c); !errors.Is(err, importer.ErrRetryLater) {
		t.Fatal(err)
	}
	if err := os.Remove(first.Source); err != nil {
		t.Fatal(err)
	}
	c.Source, c.Dest = filepath.Join(dir, "downloads", "Show.S01E02.mkv"), filepath.Join(dir, "tv", "Show - S01E02.mkv")
	writeLib(t, c.Source)
	v.tools, v.runner = verify.Tools{FFprobe: "test"}, probeRunner(`{"streams":[{"codec_type":"audio"}]}`)
	if err := v.beforeImport(t.Context(), c); !errors.Is(err, importer.ErrBadRelease) {
		t.Fatal(err)
	}
	v.update(goodHash, func(r *VerifyRecord) {
		r.Rejected, r.Regrab = true, &VerifyRegrab{Auto: true, Message: "replaced"}
	})
	if err := v.save(); err != nil {
		t.Fatal(err)
	}
	v = newVerification(a, a.DataDir)
	v.tools, v.runner = verify.Tools{FFprobe: "test"}, silentVideo
	v.tick(t.Context())
	r := newVerification(a, a.DataDir).mustRecord(goodHash)
	warn := r.FileVerdicts[filepath.Base(first.Path)]
	if !r.Failed() || r.Verdict.File != c.Source || warn == nil || warn.Level != verify.Warn {
		t.Fatalf("pending check did not recover independently: %+v", r)
	}
	if r, err := v.DismissFile(goodHash, filepath.Base(first.Path)); err != nil || !r.Failed() || !r.Rejected || r.Regrab == nil || len(r.FileVerdicts) != 1 {
		t.Fatalf("keeping E01 cleared E02's failure: %+v, %v", r, err)
	}
}
