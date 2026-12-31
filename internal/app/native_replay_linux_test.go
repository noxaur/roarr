package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
)

// Stop the actual native loop at each JSON write. The child can't return
// through the importer's normal rollback while the FIFO has no reader.
func TestNativeImportCrash(t *testing.T) {
	const video = "Show.S01E01.mkv"
	const sub = "Show.S01E01.en.srt"
	const late = "Show.S01E01.de.srt"
	title := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7}
	start := func(t *testing.T, dir, mode string) *Native {
		t.Helper()
		fq := &fakeQBit{prio: map[string]string{},
			torrent: qbit.Torrent{Hash: goodHash, State: "uploading", Progress: 1, SavePath: "/downloads"},
			files: []qbit.File{{Name: video, Size: 5, Progress: 1}, {Name: sub, Index: 1, Size: 5, Progress: 1},
				{Name: late, Index: 2, Size: 5}}}
		if fileExists(filepath.Join(dir, "downloads", late)) {
			fq.files[2].Progress = 1
		}
		a := nativeTestApp(t, dir, fq)
		if _, err := a.Settings.Update(func(s *config.Settings) { s.Import.Transfer = mode }); err != nil {
			t.Fatal(err)
		}
		mark := func(event string) {
			f, err := os.OpenFile(filepath.Join(dir, "events"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(event); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
		a.Hooks.BeforeImport(func(context.Context, importer.Candidate) error { mark("before"); return nil })
		a.Hooks.AfterImport(func(context.Context, importer.Event) { mark("after") })
		return a.Native
	}
	if dir := os.Getenv("ROARR_TEST_CRASH_DIR"); dir != "" {
		start(t, dir, os.Getenv("ROARR_TEST_CRASH_MODE")).tick(t.Context())
		t.Fatal("import passed the blocked save")
	}

	for _, mode := range []string{"hardlink", "copy", "move"} {
		for _, save := range []string{"library", "native"} {
			t.Run(mode+"/"+save, func(t *testing.T) {
				dir := t.TempDir()
				n := start(t, dir, mode)
				check := func(err error) {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
				}
				stat := func(path string) os.FileInfo {
					t.Helper()
					st, err := os.Stat(path)
					check(err)
					return st
				}
				source := filepath.Join(dir, "downloads", video)
				subSource := filepath.Join(dir, "downloads", sub)
				writeLib(t, source)
				writeLib(t, subSource)
				src, subSrc := stat(source), stat(subSource)
				check(n.store.PutTitle(title))
				season := filepath.Join(dir, "tv", "Show", "Season 01")
				dst := filepath.Join(season, "Show - S01E01.mkv")
				sidecar := filepath.Join(season, "Show - S01E01.en.srt")
				manual := filepath.Join(season, "Show - S01E01.fr.srt")
				writeLib(t, manual)
				hand := stat(manual)
				// A takeover assigned the other video to E02. Its German
				// subtitle is missing, but its path still belongs to E02.
				protected := filepath.Join(season, "Show - S01E01.mp4")
				reserved := filepath.Join(season, "Show - S01E01.de.srt")
				writeLib(t, protected)
				original := stat(protected)
				check(n.store.Put(importer.FileRecord{TitleKey: title.Key(), Season: 1, Episodes: []int{2},
					Path: protected, Hash: deadHash, Subtitles: []string{reserved}}))
				if mode != "move" {
					check(os.WriteFile(dst, []byte("old"), 0o644))
					check(n.store.Put(importer.FileRecord{TitleKey: title.Key(), Season: 1, Episodes: []int{1}, Path: dst, Hash: deadHash}))
				}
				job := NativeJob{Hash: goodHash, Kind: media.TV, Release: "Show.S01", TitleKey: title.Key()}
				if mode != "move" {
					job.Wanted = [][2]int{{1, 1}}
				}
				check(n.Track(job))
				pipe := filepath.Join(dir, "config", save+".json.tmp")
				check(syscall.Mkfifo(pipe, 0o600))
				cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestNativeImportCrash$")
				cmd.Env = append(os.Environ(), "ROARR_TEST_CRASH_DIR="+dir, "ROARR_TEST_CRASH_MODE="+mode)
				cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
				check(cmd.Start())
				events := func() string { b, _ := os.ReadFile(filepath.Join(dir, "events")); return string(b) }
				deadline := time.Now().Add(10 * time.Second)
				for !fileExists(sidecar) || save == "native" && events() != "beforeafter" {
					if time.Now().After(deadline) {
						_ = cmd.Process.Kill()
						_ = cmd.Wait()
						t.Fatal("never reached the save")
					}
					time.Sleep(time.Millisecond)
				}
				check(cmd.Process.Kill())
				_ = cmd.Wait()
				check(os.Remove(pipe))
				v, s := stat(dst), stat(sidecar)
				if os.SameFile(src, v) != (mode != "copy") || os.SameFile(subSrc, s) != (mode != "copy") {
					t.Fatal("wrong transfer method")
				}
				n = start(t, dir, mode)
				old, ok := n.store.Record(dst)
				if (ok && old.Hash == goodHash) != (save == "native") || n.Jobs()[0].Planned {
					t.Fatalf("missed %s boundary: %+v", save, old)
				}
				if mode == "copy" && save == "library" {
					// Neither equal bytes nor the journal's destination name
					// prove the file survived while roarr was stopped.
					check(os.Rename(dst, dst+".saved"))
					writeLib(t, dst)
					check(os.Chtimes(dst, v.ModTime(), v.ModTime()))
					other := stat(dst)
					n.tick(t.Context())
					if rec, _ := n.store.Record(dst); rec.Hash == goodHash || n.Jobs()[0].Files[0].Imported ||
						!os.SameFile(other, stat(dst)) || events() != "before" {
						t.Fatalf("claimed or replaced an unrelated file: %+v", rec)
					}
					check(os.Rename(dst+".saved", dst))
				}
				n.tick(t.Context())
				if !n.Jobs()[0].Files[0].waitingForSubs() {
					t.Fatal("lost pending subtitle on replay")
				}
				lateSource := filepath.Join(dir, "downloads", late)
				writeLib(t, lateSource)
				lateSrc := stat(lateSource)
				n = start(t, dir, mode)
				n.tick(t.Context())
				n = start(t, dir, mode)
				j := n.Jobs()[0]
				rec, ok := n.store.Record(dst)
				german := filepath.Join(season, "Show - S01E01.de.2.srt")
				if !ok || rec.Hash != goodHash || rec.Method != mode || !slices.Equal(rec.Subtitles, []string{sidecar, german}) ||
					j.State != "done" || !j.Files[0].Imported || j.Files[0].Dest != dst || !slices.Equal(j.Files[0].SubsPlaced, []string{sub, late}) {
					t.Fatalf("reopened job %+v, record %+v", j, rec)
				}
				if r, ok := n.store.Record(protected); !ok || r.Hash != deadHash || !slices.Equal(r.Subtitles, []string{reserved}) ||
					fileExists(reserved) || !os.SameFile(original, stat(protected)) || os.SameFile(lateSrc, stat(german)) != (mode != "copy") {
					t.Fatalf("late track crossed episode ownership: %+v", r)
				}
				if !os.SameFile(v, stat(dst)) || !os.SameFile(s, stat(sidecar)) || !os.SameFile(hand, stat(manual)) || events() != "beforeafter" {
					t.Fatalf("repeated placement or hooks: %q", events())
				}
				if fileExists(source) != (mode != "move") || fileExists(subSource) != (mode != "move") || fileExists(lateSource) != (mode != "move") {
					t.Fatal("incorrect source cleanup")
				}
				files, err := os.ReadDir(season)
				check(err)
				if len(files) != 5 {
					t.Fatalf("backup or duplicate subtitle left: %v", files)
				}
				files, err = os.ReadDir(filepath.Join(dir, "config"))
				check(err)
				for _, f := range files {
					if strings.HasPrefix(f.Name(), "library.json.") {
						t.Errorf("journal left behind: %s", f.Name())
					}
				}
			})
		}
	}
}
