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
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/jellyfin"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/search"
	"github.com/noxaur/roarr/internal/seerr"
	"github.com/noxaur/roarr/internal/transcode"
)

// Clients is one consistent set of upstream clients built from settings.
type Clients struct {
	Sonarr   *arr.Sonarr
	Radarr   *arr.Radarr
	Prowlarr *arr.Prowlarr
	Seerr    *seerr.Client
	Jellyfin *jellyfin.Client
	QBit     *qbit.Client
	Search   *search.Engine

	nativeImport bool
}

// Arr is the *arr app that keeps titles of a kind (Sonarr for shows,
// Radarr for movies), nil when it is not there.
func (c *Clients) Arr(k media.Kind) *arr.Client {
	switch {
	case k == media.TV && c.Sonarr != nil:
		return c.Sonarr.Client
	case k == media.Movie && c.Radarr != nil:
		return c.Radarr.Client
	}
	return nil
}

// App is the *arr app named source ("sonarr", "radarr"), nil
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
	}
	return nil
}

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
	// Hooks run around every native import; importHooks registers them.
	Hooks *importer.Hooks
	langs *titleLanguages
	air   sync.WaitGroup

	bypassMu  sync.Mutex // serializes temporary quality profile swaps
	searchKey string
	parsed    titleCache
	detailMu  sync.Mutex
	details   map[string]cachedDetail

	// Queue polls should neither evict search titles nor take the search cache lock.
	activityTitles titleCache
}

// New builds the app and starts background loops.
func New(ctx context.Context, store *config.Store, dataDir string) *App {
	a := &App{Settings: store, DataDir: dataDir, details: map[string]cachedDetail{}, Hooks: &importer.Hooks{}, langs: openTitleLanguages(dataDir)}
	a.Library = newLibrary(a)
	a.rebuild(store.Get())
	store.Subscribe(func(s config.Settings) {
		a.rebuild(s)
		a.Library.Refresh(context.Background())
	})
	a.Watch = newWatchFirst(a, dataDir)
	a.Verify = newVerification(a, dataDir)
	a.ActivityLive = newActivityFeed(a)
	a.VerifyLive = newVerifyFeed(a)
	a.RequestsLive = newRequestsFeed(a)
	a.Native = newNative(a, dataDir)
	a.startTranscode(ctx)
	a.importHooks()
	go a.Library.loop(ctx)
	go a.Watch.loop(ctx)
	go a.recoveryLoop(ctx)
	go a.Verify.loop(ctx)
	go a.Native.loop(ctx)
	go a.Native.missingLoop(ctx)
	a.air.Go(func() { a.Native.airLoop(ctx) })
	go a.Native.rssLoop(ctx)
	go a.Native.replaceLoop(ctx)
	go a.sweepLoop(ctx)
	go a.seerrLoop(ctx)
	return a
}

// Wait lets an in-flight file swap and the last episode checkpoint
// finish after cancellation.
func (a *App) Wait() {
	a.Transcode.Wait()
	a.air.Wait()
	a.Native.flushEpisodes() // retry a failed save if storage has recovered
}

// importHooks gives native imports what polling Sonarr and Radarr gives the
// others: no file enters the library before its download is verified, and
// every file that does is offered to the converter.
func (a *App) importHooks() {
	a.Hooks.BeforeImport(a.Verify.beforeImport)
	a.Hooks.AfterImport(func(_ context.Context, e importer.Event) {
		a.Transcode.Submit(transcode.Item{Path: e.Path, Title: e.Title.Title, Kind: e.Title.Kind})
	})
}

func (a *App) rebuild(s config.Settings) {
	c := &Clients{nativeImport: s.Import.Native()}
	if s.Sonarr.URL != "" && !s.Import.OwnsLibrary() {
		c.Sonarr = arr.NewSonarr(s.Sonarr.URL, s.Sonarr.APIKey)
	}
	if s.Radarr.URL != "" && !s.Import.OwnsLibrary() {
		c.Radarr = arr.NewRadarr(s.Radarr.URL, s.Radarr.APIKey)
	}
	searchKey := fmt.Sprint(s.Prowlarr, s.Behaviour.IndexerTimeout, s.Behaviour.CacheMinutes)
	if s.Seerr.URL != "" {
		c.Seerr = seerr.New(s.Seerr.URL, s.Seerr.APIKey)
	}
	if s.Jellyfin.URL != "" {
		c.Jellyfin = jellyfin.New(s.Jellyfin.URL, s.Jellyfin.APIKey)
	}
	if s.QBit.URL != "" {
		c.QBit = qbit.New(s.QBit.URL, s.QBit.Username, s.QBit.Password)
	}
	a.mu.Lock()
	old := a.clients
	if old != nil && old.Search != nil && a.searchKey == searchKey {
		c.Prowlarr, c.Search = old.Prowlarr, old.Search
	} else if s.Prowlarr.URL != "" {
		c.Prowlarr = arr.NewProwlarr(s.Prowlarr.URL, s.Prowlarr.APIKey)
		c.Search = search.NewEngine(c.Prowlarr)
		c.Search.Timeout = time.Duration(s.Behaviour.IndexerTimeout) * time.Second
		c.Search.TTL = time.Duration(s.Behaviour.CacheMinutes) * time.Minute
	}
	a.searchKey = searchKey
	a.setClientsLocked(c)
	a.mu.Unlock()
	if old != nil && old.Search != nil && old.Search != c.Search {
		old.Search.Close()
	}
	go a.discover(c, s)
}

// Service-local IDs can name different titles on a replacement server.
func (a *App) setClientsLocked(next *Clients) {
	if a.Library != nil && a.clients != nil {
		a.Library.changeSources(a.clients, next)
	}
	a.detailMu.Lock()
	a.clients = next
	clear(a.details)
	a.detailMu.Unlock()
}

// C returns the current clients.
func (a *App) C() *Clients {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.clients
}

func (c *Clients) waitingForLibrary(s config.Settings) bool {
	return c.Prowlarr != nil && c.Sonarr == nil && c.Radarr == nil && !s.Import.Native()
}

// discover fills gaps from what other services already know: Sonarr/Radarr
// URLs from Prowlarr's app links, and the qBittorrent host from either app's
// download client settings (the password must still come from config).
// In a compose stack roarr often starts before the others are listening, so
// failed lookups are retried for a few minutes.
func (a *App) discover(cur *Clients, s config.Settings) {
	for attempt, wait := 0, 3*time.Second; ; attempt++ {
		next, retry := discoverInStages(cur, s, a.publishDiscovered)
		if a.Library != nil && a.C() == next {
			if next != cur {
				a.Library.retryFailedLoad()
			} else if attempt == 0 && cur.waitingForLibrary(s) {
				// No linked servers. Release the initial load even for an empty library.
				a.Library.Refresh(context.Background())
			}
		}
		if !retry || attempt >= 8 {
			return
		}
		cur = next
		time.Sleep(wait)
		if a.C() != cur {
			return
		}
		wait = min(wait*2, time.Minute)
	}
}

func (a *App) publishDiscovered(cur, next *Clients) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.clients != cur {
		return false // settings changed meanwhile; a newer discover runs
	}
	a.setClientsLocked(next)
	if a.Library != nil && (cur.Sonarr != next.Sonarr || cur.Radarr != next.Radarr) {
		a.Library.Refresh(context.Background())
	}
	return true
}

// Takeover can look up sources without changing the running clients.
func discoverOnce(c *Clients, s config.Settings) (*Clients, bool) {
	return discoverInStages(c, s, nil)
}

func discoverInStages(c *Clients, s config.Settings, publish func(cur, next *Clients) bool) (*Clients, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	retry := false
	if c.Prowlarr != nil && (c.Sonarr == nil || c.Radarr == nil) && !s.Import.OwnsLibrary() {
		apps, err := c.Prowlarr.Applications(ctx)
		if err != nil {
			retry = true
			slog.Debug("discovery: prowlarr applications", "err", err)
		}
		next := *c
		for _, p := range apps {
			base, key := p.FieldString("baseUrl"), p.FieldString("apiKey")
			if base == "" || key == "" || strings.Trim(key, "*") == "" {
				continue // Prowlarr masks API keys in newer versions
			}
			switch p.Implementation {
			case "Sonarr":
				if next.Sonarr == nil {
					next.Sonarr = arr.NewSonarr(config.NormalizeURL(base), key)
					slog.Info("discovered Sonarr via Prowlarr", "url", base)
				}
			case "Radarr":
				if next.Radarr == nil {
					next.Radarr = arr.NewRadarr(config.NormalizeURL(base), key)
					slog.Info("discovered Radarr via Prowlarr", "url", base)
				}
			}
		}
		// The library can load even if the download client lookup times out.
		if next != *c {
			if publish != nil && !publish(c, &next) {
				return c, false
			}
			c = &next
		}
	}
	if c.QBit == nil && s.QBit.Password != "" {
		for _, kind := range media.Kinds {
			src := c.Arr(kind)
			if src == nil {
				continue
			}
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
				next := *c
				next.QBit = qbit.New(base, user, s.QBit.Password)
				slog.Info("discovered qBittorrent via "+src.Service, "url", base)
				if publish != nil && !publish(c, &next) {
					return c, false
				}
				return &next, retry
			}
		}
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
