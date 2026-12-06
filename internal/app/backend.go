package app

import (
	"context"

	"github.com/noxaur/roarr/internal/media"
)

// Backend is who downloads and imports a grab. "arr" pushes releases to
// Sonarr/Radarr, which hand them to their download client and import the
// result; "native" sends torrents to qBittorrent itself and imports the
// finished files into the library folders (IMPORT_MODE).
type Backend interface {
	Name() string
	GrabEpisodes(ctx context.Context, g GrabRequest) (GrabResult, error)
	GrabMovie(ctx context.Context, g GrabRequest) (GrabResult, error)
	GrabAlbums(ctx context.Context, g GrabRequest) (GrabResult, error)
}

// Backend returns the backend that grabs titles of a kind: roarr itself
// for a library roarr keeps (music without Lidarr) and, in native mode, for
// Sonarr's and Radarr's. Lidarr always imports its own music: it files
// tracks by their tags, which roarr does not read.
func (a *App) Backend(kind media.Kind) Backend {
	if a.nativeLib(kind) || a.Settings.Get().Import.Native() && kind != media.Music {
		return a.Native
	}
	return arrBackend{a}
}

type arrBackend struct{ a *App }

func (b arrBackend) Name() string { return "arr" }

func (b arrBackend) GrabEpisodes(ctx context.Context, g GrabRequest) (GrabResult, error) {
	return b.a.grabEpisodes(ctx, g)
}

func (b arrBackend) GrabMovie(ctx context.Context, g GrabRequest) (GrabResult, error) {
	return b.a.grabMovie(ctx, g)
}

func (b arrBackend) GrabAlbums(ctx context.Context, g GrabRequest) (GrabResult, error) {
	return b.a.grabAlbums(ctx, g)
}
