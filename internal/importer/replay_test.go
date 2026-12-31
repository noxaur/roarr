package importer

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/noxaur/roarr/internal/media"
)

func TestInterruptedImportStages(t *testing.T) {
	for _, point := range []string{"staged", "rollback", "relocated", "subtitle"} {
		t.Run(point, func(t *testing.T) {
			im, dir, _ := newImporter(t)
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			src := filepath.Join(dir, "temp", "Film.mkv")
			write(t, src, "video")
			title := Title{Kind: media.Movie, Title: "Film", TmdbID: 2}
			req := Request{Title: title, Hash: "h", Replace: true, Placement: Placement{Video: SourceFile{Rel: "Film.mkv", Path: src}}}
			dst, err := im.Destination(title, req.Placement)
			check(err)
			write(t, dst, "old")
			tx := &pendingImport{journal: im.journal(dst), Record: FileRecord{TitleKey: title.Key(), Hash: req.Hash, Path: dst, Source: src, Origin: &importOrigin{Rel: "Film.mkv"}}}
			if point == "subtitle" {
				_, err := im.Import(t.Context(), req)
				check(err)
				tx.Record, _ = im.store.Record(dst)
				write(t, src+".srt", "sub")
				sub := SubtitleRef{File: SourceFile{Rel: "Film.srt", Path: src + ".srt"}}
				req.Placement.Subtitles = []SubtitleRef{sub}
				tx.stageSubtitles(req.Placement.Subtitles, ModeMove)
				check(writeJournal(tx.journal, tx))
				check(os.Rename(dst, dst+".saved"))
				write(t, dst, "other")
			} else {
				check(tx.backup(dst))
				tx.Record.Method, tx.Record.Origin.Video, err = tx.stage(req.Placement.Video, dst, ModeMove)
				check(err)
				if point != "staged" {
					check(writeJournal(tx.journal, tx))
				}
				switch point {
				case "rollback":
					check(os.Remove(tx.Install[0].From))
				case "relocated":
					check(tx.Backup[0].apply())
					check(tx.Install[0].apply())
					req.Placement.Video.Path = filepath.Join(dir, "Film.mkv")
					check(os.Rename(src, req.Placement.Video.Path))
				}
			}
			st, err := OpenStore(im.store.path)
			check(err)
			im = New(im.cfg, st, nil)
			_, err = im.Import(t.Context(), req)
			switch point {
			case "rollback":
				if !exists(dst) {
					t.Fatal("replay hid the restored video")
				}
			case "subtitle":
				if err == nil || !exists(src+".srt") || exists(filepath.Join(filepath.Dir(dst), "Film.srt")) {
					t.Fatal("replayed a track onto a changed video")
				}
			case "relocated":
				check(err)
				if exists(req.Placement.Video.Path) {
					t.Fatal("left relocated move source")
				}
			case "staged":
				check(err)
				entries, err := os.ReadDir(filepath.Dir(dst))
				check(err)
				if len(entries) != 1 {
					t.Fatalf("orphaned stage: %v", entries)
				}
			}
		})
	}
}
