package app

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/jellyfin"
)

// rootKinds are the libraries roarr sets up by itself: their Jellyfin
// collection type, the library name it adds, and the folder names it takes
// for one (the first is the one it makes).
var rootKinds = []struct {
	jellyfin, name string
	folders        []string
	root           func(*config.Import) *string
}{
	{"music", "Music", []string{"music"}, func(i *config.Import) *string { return &i.MusicRoot }},
	{"books", "Audiobooks", []string{"audiobooks", "books"}, func(i *config.Import) *string { return &i.AudiobookRoot }},
}

// autoRoots gives music and audiobooks a library folder, once, so they work
// without setup: the folder of Jellyfin's music or books library when roarr
// can write it, else a folder next to the TV or movie library ("/media/tv"
// gives "/media/music"), which Jellyfin then gets as a library too. A
// folder next to the others shares their disk, so imports still hardlink.
// It retries while Jellyfin is unreachable: in a compose stack roarr often
// starts first, and a library added without asking Jellyfin could be a
// second one.
func (a *App) autoRoots(ctx context.Context) {
	if !a.rootsMu.TryLock() {
		return // one is running; it reads the settings it needs
	}
	defer a.rootsMu.Unlock()
	for wait := 3 * time.Second; ; wait = min(wait*2, time.Minute) {
		if a.chooseRoots(ctx) || wait == time.Minute {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// chooseRoots sets the missing roots and reports whether it is done: it
// chose, or there is nothing to choose.
func (a *App) chooseRoots(ctx context.Context) bool {
	s := a.Settings.Get()
	imp := s.Import
	if imp.RootsChosen || (imp.MusicRoot != "" && imp.AudiobookRoot != "") {
		return true
	}
	var libs []jellyfin.Library
	jf := a.C().Jellyfin
	if jf != nil && s.Jellyfin.APIKey != "" {
		var err error
		if libs, err = jf.Libraries(ctx); err != nil {
			slog.Debug("library folders: jellyfin libraries", "err", err)
			return false
		}
	}
	parent := libraryParent(imp, libs)
	chosen := false
	for _, k := range rootKinds {
		if *k.root(&imp) != "" {
			continue
		}
		dir, own := "", false
		for _, l := range libs {
			if l.CollectionType == k.jellyfin && len(l.Locations) > 0 && writableDir(l.Locations[0]) {
				dir, own = l.Locations[0], true
				break
			}
		}
		if dir == "" && parent != "" {
			dir = filepath.Join(parent, k.folders[0])
			if ents, err := os.ReadDir(parent); err == nil {
				for _, e := range ents {
					if e.IsDir() && slices.Contains(k.folders, strings.ToLower(e.Name())) {
						dir = filepath.Join(parent, e.Name())
						break
					}
				}
			}
		}
		if dir == "" {
			continue
		}
		if err := os.MkdirAll(dir, 0o755); err != nil || !writableDir(dir) {
			slog.Warn("library folders: cannot use "+dir, "err", err)
			continue
		}
		*k.root(&imp) = dir
		chosen = true
		slog.Info("library folders: chose " + dir + " for " + k.jellyfin)
		if !own && sameView(libs, parent) && !slices.ContainsFunc(libs, func(l jellyfin.Library) bool { return l.CollectionType == k.jellyfin }) {
			if err := jf.AddLibrary(ctx, k.name, k.jellyfin, dir); err != nil {
				slog.Warn("library folders: adding the Jellyfin library", "folder", dir, "err", err)
			}
		}
	}
	if !chosen {
		return parent != "" // nothing to go next to yet: try again at the next settings change
	}
	if _, err := a.Settings.Update(func(cur *config.Settings) {
		for _, k := range rootKinds {
			if p := k.root(&cur.Import); *p == "" {
				*p = *k.root(&imp)
			}
		}
		cur.Import.RootsChosen = true
	}); err != nil {
		slog.Warn("library folders: saving", "err", err)
	}
	return true
}

// libraryParent is the folder that holds the TV or movie library, when
// roarr can write in it: the libraries' own folders first, else Jellyfin's
// TV and movie libraries, as roarr sees them.
func libraryParent(imp config.Import, libs []jellyfin.Library) string {
	dirs := []string{imp.TVRoot, imp.MovieRoot}
	for _, l := range libs {
		if l.CollectionType == "tvshows" || l.CollectionType == "movies" {
			dirs = append(dirs, l.Locations...)
		}
	}
	for _, d := range dirs {
		if d == "" {
			continue
		}
		if p := filepath.Dir(filepath.Clean(d)); p != d && writableDir(d) && writableDir(p) {
			return p
		}
	}
	return ""
}

// sameView reports whether Jellyfin sees parent at the path roarr does: one
// of its libraries is a folder in it. Otherwise a library roarr adds would
// point Jellyfin at a path it does not have.
func sameView(libs []jellyfin.Library, parent string) bool {
	if parent == "" {
		return false
	}
	for _, l := range libs {
		for _, loc := range l.Locations {
			if filepath.Dir(filepath.Clean(loc)) == parent {
				return true
			}
		}
	}
	return false
}
