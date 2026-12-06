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

// Backend returns the backend that grabs titles of a kind: the configured
// one, and roarr itself for a library roarr keeps (music without Lidarr).
func (a *App) Backend(kind media.Kind) Backend {
	if a.Settings.Get().Import.Native() || a.nativeLib(kind) {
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

// GrabAlbums is never reached: music without Lidarr is roarr's own library.
func (b arrBackend) GrabAlbums(ctx context.Context, g GrabRequest) (GrabResult, error) {
	return b.a.Native.GrabAlbums(ctx, g)
}
