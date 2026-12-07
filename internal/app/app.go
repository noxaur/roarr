// Package app is roarr's domain layer: it ties the upstream clients together
// into library browsing, streaming search, grabbing, watch-first downloads
// and the activity feed. HTTP handlers live in internal/server.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/audible"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/jellyfin"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/musicbrainz"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/search"
	"github.com/noxaur/roarr/internal/seerr"
	"github.com/noxaur/roarr/internal/slskd"
	"github.com/noxaur/roarr/internal/transcode"
)

// Clients is one consistent set of upstream clients built from settings.
type Clients struct {
	Sonarr   *arr.Sonarr
	Radarr   *arr.Radarr
	Lidarr   *arr.Lidarr
	Prowlarr *arr.Prowlarr
	Seerr    *seerr.Client
	Jellyfin *jellyfin.Client
	QBit     *qbit.Client
	Slskd    *slskd.Client
	Search   *search.Engine
}

// Arr is the *arr app that keeps titles of a kind (Sonarr for shows,
// Radarr for movies, Lidarr for music), nil when it is not there.
func (c *Clients) Arr(k media.Kind) *arr.Client {
	switch {
	case k == media.TV && c.Sonarr != nil:
		return c.Sonarr.Client
	case k == media.Movie && c.Radarr != nil:
		return c.Radarr.Client
	case k == media.Music && c.Lidarr != nil:
		return c.Lidarr.Client
	}
	return nil
}

// App is the *arr app named source ("sonarr", "radarr", "lidarr"), nil
// when it is not there.
func (c *Clients) App(source string) *arr.Client {
	for _, k := range media.Kinds {
		if cl := c.Arr(k); cl != nil && cl.Service == source {
			return cl
		}
	}
	return nil
}

// rescan asks the *arr app that keeps a title to read its folder again.
func (c *Clients) rescan(ctx context.Context, k media.Kind, id int) error {
	switch {
	case k == media.TV && c.Sonarr != nil:
		return c.Sonarr.RescanSeries(ctx, id)
	case k == media.Movie && c.Radarr != nil:
		return c.Radarr.RefreshMovie(ctx, id)
	case k == media.Music && c.Lidarr != nil:
		return c.Lidarr.RefreshArtist(ctx, id)
	}
	return nil
}

// App is the running application.
type App struct {
	Settings *config.Store
	DataDir  string

	mu      sync.RWMutex
	clients *Clients

	Library      *Library
	Watch        *WatchFirst
	Verify       *Verification
	ActivityLive *Feed
	VerifyLive   *Feed
	RequestsLive *Feed
	Transcode    *transcode.Manager
	// Native is roarr's own download + import backend (IMPORT_MODE=native).
	Native *Native
	// MusicBrainz is shared by every request, as its rate limit is.
	MusicBrainz *musicbrainz.Client
	Audible     *audible.Client
	// Hooks run around every native import; importHooks registers them.
	Hooks *importer.Hooks
	langs *titleLanguages

	bypassMu sync.Mutex // serializes temporary quality profile swaps
	rootsMu  sync.Mutex // one autoRoots at a time
	slsk     soulseekCache
	// searchKey is the settings the current search engine was built from.
	searchKey string
	detailMu  sync.Mutex
	details   map[string]cachedDetail
}

// New builds the app and starts background loops.
func New(ctx context.Context, store *config.Store, dataDir string) *App {
	a := &App{Settings: store, DataDir: dataDir, details: map[string]cachedDetail{}, Hooks: &importer.Hooks{}, langs: openTitleLanguages(dataDir)}
	a.rebuild(store.Get())
	store.Subscribe(func(s config.Settings) {
		a.rebuild(s)
		a.Library.Refresh(context.Background())
		go a.autoRoots(ctx)
	})
	a.Library = newLibrary(a)
	a.Watch = newWatchFirst(a, dataDir)
	a.Verify = newVerification(a, dataDir)
	a.ActivityLive = newActivityFeed(a)
	a.VerifyLive = newVerifyFeed(a)
	a.RequestsLive = newRequestsFeed(a)
	a.Native = newNative(a, dataDir)
	a.MusicBrainz = musicbrainz.New(musicbrainz.Base)
	a.Audible = audible.New(audible.Base)
	a.startTranscode(ctx)
	a.importHooks()
	go a.Library.loop(ctx)
	go a.Watch.loop(ctx)
	go a.Verify.loop(ctx)
	go a.Native.loop(ctx)
	go a.Native.missingLoop(ctx)
	go a.Native.airLoop(ctx)
	go a.Native.rssLoop(ctx)
	go a.Native.replaceLoop(ctx)
	go a.sweepLoop(ctx)
	go a.seerrLoop(ctx)
	go a.autoRoots(ctx)
	return a
}

// importHooks gives native imports what polling Sonarr and Radarr gives the
// others: no file enters the library before its download is verified, and
// every file that does is offered to the converter.
func (a *App) importHooks() {
	a.Hooks.BeforeImport(a.Verify.beforeImport)
	a.Hooks.AfterImport(func(_ context.Context, e importer.Event) {
		if !e.Title.Kind.ByCreator() { // AV1 is a video codec
			a.queueTranscode(transcode.Item{Path: e.Path, Title: e.Title.Title, Kind: e.Title.Kind})
		}
	})
}

func (a *App) rebuild(s config.Settings) {
	c := &Clients{}
	if s.Sonarr.URL != "" && !s.Import.OwnsLibrary() {
		c.Sonarr = arr.NewSonarr(s.Sonarr.URL, s.Sonarr.APIKey)
	}
	if s.Radarr.URL != "" && !s.Import.OwnsLibrary() {
		c.Radarr = arr.NewRadarr(s.Radarr.URL, s.Radarr.APIKey)
	}
	if s.Lidarr.URL != "" && !s.Import.OwnsLibrary() {
		c.Lidarr = arr.NewLidarr(s.Lidarr.URL, s.Lidarr.APIKey)
	}
	// A change that leaves Prowlarr and search as they were keeps the
	// engine, so a running search and its cache live through it.
	searchKey := fmt.Sprint(s.Prowlarr, s.Behaviour.IndexerTimeout, s.Behaviour.CacheMinutes)
	if s.Prowlarr.URL != "" {
		c.Prowlarr = arr.NewProwlarr(s.Prowlarr.URL, s.Prowlarr.APIKey)
		c.Search = search.NewEngine(c.Prowlarr)
		c.Search.Timeout = time.Duration(s.Behaviour.IndexerTimeout) * time.Second
		c.Search.TTL = time.Duration(s.Behaviour.CacheMinutes) * time.Minute
	}
	if s.Seerr.URL != "" {
		c.Seerr = seerr.New(s.Seerr.URL, s.Seerr.APIKey)
	}
	if s.Jellyfin.URL != "" {
		c.Jellyfin = jellyfin.New(s.Jellyfin.URL, s.Jellyfin.APIKey)
	}
	if s.QBit.URL != "" {
		c.QBit = qbit.New(s.QBit.URL, s.QBit.Username, s.QBit.Password)
	}
	if s.Slskd.URL != "" {
		c.Slskd = slskd.New(s.Slskd.URL, s.Slskd.APIKey)
	}
	a.mu.Lock()
	old := a.clients
	if old != nil && old.Search != nil && c.Search != nil && a.searchKey == searchKey {
		c.Search.Close()
		c.Prowlarr, c.Search = old.Prowlarr, old.Search
	}
	a.clients, a.searchKey = c, searchKey
	a.mu.Unlock()
	if old != nil && old.Search != nil && old.Search != c.Search {
		old.Search.Close()
	}
	go a.discover(c, s)
}

// C returns the current clients.
func (a *App) C() *Clients {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.clients
}

// discover fills gaps from what other services already know: Sonarr/Radarr
// URLs from Prowlarr's app links, and the qBittorrent host from Sonarr's
// download client settings (the password must still come from config).
// In a compose stack roarr often starts before the others are listening, so
// failed lookups are retried for a few minutes.
func (a *App) discover(orig *Clients, s config.Settings) {
	cur := orig
	for attempt, wait := 0, 3*time.Second; ; attempt++ {
		next, retry := discoverOnce(cur, s)
		if next != cur {
			a.mu.Lock()
			swapped := a.clients == cur
			if swapped {
				a.clients = next
			}
			a.mu.Unlock()
			if !swapped {
				return // settings changed meanwhile; a newer discover runs
			}
			cur = next
			if a.Library != nil {
				a.Library.Refresh(context.Background())
			}
		}
		if !retry || attempt >= 8 {
			return
		}
		time.Sleep(wait)
		if a.C() != cur {
			return
		}
		wait = min(wait*2, time.Minute)
	}
}

// discoverOnce returns c, or a copy with discovered clients filled in, and
// whether a lookup failed in a way worth retrying.
func discoverOnce(orig *Clients, s config.Settings) (*Clients, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cp := *orig
	c := &cp
	changed, retry := false, false
	if c.Prowlarr != nil && (c.Sonarr == nil || c.Radarr == nil || c.Lidarr == nil) && !s.Import.OwnsLibrary() {
		apps, err := c.Prowlarr.Applications(ctx)
		if err != nil {
			retry = true
			slog.Debug("discovery: prowlarr applications", "err", err)
		}
		for _, p := range apps {
			base, key := p.FieldString("baseUrl"), p.FieldString("apiKey")
			if base == "" || key == "" || strings.Trim(key, "*") == "" {
				continue // Prowlarr masks API keys in newer versions
			}
			switch p.Implementation {
			case "Sonarr":
				if c.Sonarr == nil {
					c.Sonarr = arr.NewSonarr(config.NormalizeURL(base), key)
					changed = true
					slog.Info("discovered Sonarr via Prowlarr", "url", base)
				}
			case "Radarr":
				if c.Radarr == nil {
					c.Radarr = arr.NewRadarr(config.NormalizeURL(base), key)
					changed = true
					slog.Info("discovered Radarr via Prowlarr", "url", base)
				}
			case "Lidarr":
				if c.Lidarr == nil {
					c.Lidarr = arr.NewLidarr(config.NormalizeURL(base), key)
					changed = true
					slog.Info("discovered Lidarr via Prowlarr", "url", base)
				}
			}
		}
	}
	if c.QBit == nil && s.QBit.Password != "" {
		var srcs []*arr.Client
		if c.Sonarr != nil {
			srcs = append(srcs, c.Sonarr.Client)
		}
		if c.Radarr != nil {
			srcs = append(srcs, c.Radarr.Client)
		}
		for _, src := range srcs {
			dcs, err := src.DownloadClients(ctx)
			if err != nil {
				retry = true
				slog.Debug("discovery: download clients", "service", src.Service, "err", err)
				continue
			}
			for _, d := range dcs {
				if d.Implementation != "QBittorrent" || !d.Enable {
					continue
				}
				scheme := "http"
				if d.FieldBool("useSsl") {
					scheme = "https"
				}
				base := scheme + "://" + d.FieldString("host") + ":" + d.FieldString("port") + "/" + strings.Trim(d.FieldString("urlBase"), "/")
				base = strings.TrimRight(base, "/")
				user := s.QBit.Username
				if user == "" {
					user = d.FieldString("username")
				}
				c.QBit = qbit.New(base, user, s.QBit.Password)
				changed = true
				slog.Info("discovered qBittorrent via "+src.Service, "url", base)
				break
			}
			if c.QBit != nil {
				break
			}
		}
	}
	if !changed {
		return orig, retry
	}
	return c, retry
}

func (a *App) sweepLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if c := a.C(); c.Search != nil {
				c.Search.Sweep()
			}
			a.detailMu.Lock()
			for k, d := range a.details {
				if time.Since(d.at) > 10*time.Minute {
					delete(a.details, k)
				}
			}
			a.detailMu.Unlock()
		}
	}
}
