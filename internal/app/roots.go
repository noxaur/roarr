package app

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/httpx"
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

// autoRoots gives music and audiobooks a library folder, once each, so they
// work without setup: the folder of Jellyfin's music or books library when
// roarr can write it, else a folder next to the TV or movie library
// ("/media/tv" gives "/media/music"), which Jellyfin then gets as a library
// too. A folder next to the others shares their disk, so imports still
// hardlink. It retries while Jellyfin is unreachable: in a compose stack
// roarr often starts first, and a library added without asking Jellyfin
// could be a second one.
func (a *App) autoRoots(ctx context.Context) {
	a.rootsMu.Lock() // a run waiting here reads the settings that woke it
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

// chooseRoots sets the roots of the kinds not yet chosen and reports whether
// it is done, rather than waiting for Jellyfin.
func (a *App) chooseRoots(ctx context.Context) bool {
	s := a.Settings.Get()
	imp := s.Import
	chosen := map[string]string{} // kind: the root roarr chose ("" when the user's)
	var todo []string
	for _, k := range rootKinds {
		switch {
		case slices.Contains(imp.RootsChosen, k.jellyfin):
		case *k.root(&imp) != "":
			chosen[k.jellyfin] = ""
		default:
			todo = append(todo, k.jellyfin)
		}
	}
	// A root the user set is marked at once, so clearing it during a
	// Jellyfin outage still turns that kind off.
	if len(chosen) > 0 {
		a.saveRoots(chosen)
		clear(chosen)
	}
	done := true
	if len(todo) > 0 {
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
		for _, k := range rootKinds {
			if !slices.Contains(todo, k.jellyfin) {
				continue
			}
			dir, own := "", false
			for _, l := range libs {
				for _, loc := range l.Locations {
					if dir == "" && l.CollectionType == k.jellyfin && writableDir(loc) {
						dir, own = loc, true
					}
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
				continue // nothing to go next to yet: try again at the next settings change
			}
			if err := os.MkdirAll(dir, 0o755); err != nil || !writableDir(dir) {
				slog.Warn("library folders: cannot use "+dir, "err", err)
				continue
			}
			if !own && sameView(libs, parent) && !slices.ContainsFunc(libs, func(l jellyfin.Library) bool { return l.CollectionType == k.jellyfin }) {
				if err := jf.AddLibrary(ctx, k.name, k.jellyfin, dir); err != nil {
					slog.Warn("library folders: adding the Jellyfin library", "folder", dir, "err", err)
					// A 4xx is Jellyfin refusing the folder (it may not mount
					// it): the folder is still roarr's. Otherwise the next
					// try lists Jellyfin again and adds it.
					if he := (*httpx.Error)(nil); !errors.As(err, &he) || he.Status < 400 || he.Status >= 500 {
						done = false
						continue
					}
				}
			}
			chosen[k.jellyfin] = dir
			slog.Info("library folders: chose " + dir + " for " + k.jellyfin)
		}
	}
	if len(chosen) == 0 {
		return done
	}
	// The folders were chosen next to the libraries read above; if those
	// changed meanwhile, choose again.
	if now := a.Settings.Get().Import; now.TVRoot != imp.TVRoot || now.MovieRoot != imp.MovieRoot {
		return false
	}
	a.saveRoots(chosen)
	return done
}

// saveRoots marks the kinds in chosen and sets the roots roarr chose (a
// kind mapped to "" is the user's: only marked).
func (a *App) saveRoots(chosen map[string]string) {
	if _, err := a.Settings.Update(func(cur *config.Settings) {
		for _, k := range rootKinds {
			dir, ok := chosen[k.jellyfin]
			if !ok || slices.Contains(cur.Import.RootsChosen, k.jellyfin) {
				continue
			}
			if p := k.root(&cur.Import); *p == "" {
				*p = dir // never the user's root, which may be only in the environment
			}
			cur.Import.RootsChosen = append(cur.Import.RootsChosen, k.jellyfin)
		}
	}); err != nil {
		slog.Warn("library folders: saving", "err", err)
	}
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
