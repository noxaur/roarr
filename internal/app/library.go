package app

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"reflect"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/media"
)

// LibraryItem is the compact, list-friendly view of a show or movie that is
// already in Sonarr/Radarr. The whole library is shipped to the browser once
// so typing in the search box filters it with zero network round-trips.
type LibraryItem struct {
	Key        string     `json:"key"` // "tv:12" | "movie:4"
	Kind       media.Kind `json:"kind"`
	ID         int        `json:"id"`
	Title      string     `json:"title"`
	SortTitle  string     `json:"sortTitle,omitempty"`
	Year       int        `json:"year,omitempty"`
	Poster     string     `json:"poster,omitempty"`
	Status     string     `json:"status,omitempty"`
	Network    string     `json:"network,omitempty"`
	Monitored  bool       `json:"monitored"`
	Have       int        `json:"have"`
	Total      int        `json:"total"`
	SizeOnDisk int64      `json:"sizeOnDisk,omitempty"`
	TvdbID     int        `json:"tvdbId,omitempty"`
	TmdbID     int        `json:"tmdbId,omitempty"`
	ImdbID     string     `json:"imdbId,omitempty"`
	MBID       string     `json:"mbid,omitempty"` // MusicBrainz artist
	Aliases    []string   `json:"aliases,omitempty"`
	Anime      bool       `json:"anime,omitempty"`
}

// Patch is what changed in the library between two etags. Upsert holds new or
// changed items, Remove the keys that are gone, and Errors the full current
// error map.
type Patch struct {
	From   string            `json:"from"`
	Etag   string            `json:"etag"`
	Upsert []LibraryItem     `json:"upsert"`
	Remove []string          `json:"remove"`
	Errors map[string]string `json:"errors"`
}

type subscriber struct {
	ch chan Patch
}

// Library caches the Sonarr + Radarr libraries in memory.
type Library struct {
	app *App

	mu     sync.RWMutex
	items  []LibraryItem
	byKey  map[string]int
	etag   string
	at     time.Time
	errors map[string]string
	kick   chan struct{}
	subs   map[*subscriber]struct{}
}

func newLibrary(a *App) *Library {
	return &Library{
		app: a, byKey: map[string]int{}, errors: map[string]string{},
		kick: make(chan struct{}, 1), subs: map[*subscriber]struct{}{},
	}
}

// Subscribe returns the current library and every patch after it. Snapshot
// and registration happen under one lock, so no patch falls between them.
// cancel may be called more than once; a subscriber that falls behind is
// dropped (its channel closes) and must resync.
func (l *Library) Subscribe() ([]LibraryItem, string, map[string]string, <-chan Patch, func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := &subscriber{ch: make(chan Patch, 8)}
	l.subs[s] = struct{}{}
	cancel := func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if _, ok := l.subs[s]; ok {
			delete(l.subs, s)
			close(s.ch)
		}
	}
	return l.items, l.etag, cloneErrors(l.errors), s.ch, cancel
}

func cloneErrors(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// Find returns an item by key ("tv:12").
func (l *Library) Find(key string) (LibraryItem, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if i, ok := l.byKey[key]; ok {
		return l.items[i], true
	}
	return LibraryItem{}, false
}

// FindTvdb returns the library series with this TVDB id.
func (l *Library) FindTvdb(id int) (LibraryItem, bool) {
	return l.findBy(func(it LibraryItem) bool { return it.Kind == media.TV && it.TvdbID == id })
}

// FindTmdbMovie returns the library movie with this TMDB id.
func (l *Library) FindTmdbMovie(id int) (LibraryItem, bool) {
	return l.findBy(func(it LibraryItem) bool { return it.Kind == media.Movie && it.TmdbID == id })
}

// FindTmdbShow returns the library series with this TMDB id.
func (l *Library) FindTmdbShow(id int) (LibraryItem, bool) {
	return l.findBy(func(it LibraryItem) bool { return it.Kind == media.TV && it.TmdbID == id })
}

// FindArtist finds a Lidarr artist by its MusicBrainz id.
func (l *Library) FindArtist(mbid string) (LibraryItem, bool) {
	return l.findBy(func(it LibraryItem) bool { return it.Kind == media.Music && it.MBID == mbid })
}

func (l *Library) findBy(f func(LibraryItem) bool) (LibraryItem, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	for _, it := range l.items {
		if f(it) {
			return it, true
		}
	}
	return LibraryItem{}, false
}

// Refresh asks the loop to reload soon (coalesced).
func (l *Library) Refresh(ctx context.Context) {
	select {
	case l.kick <- struct{}{}:
	default:
	}
}

// Load reloads synchronously.
func (l *Library) Load(ctx context.Context) {
	c := l.app.C()
	var (
		wg      sync.WaitGroup
		series  []arr.Series
		movies  []arr.Movie
		artists []arr.Artist
		albums  []arr.Album
		errs    = map[string]string{}
		emu     sync.Mutex
	)
	fetch := func(service string, f func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := f(); err != nil {
				emu.Lock()
				errs[service] = err.Error()
				emu.Unlock()
			}
		}()
	}
	if c.Sonarr != nil {
		fetch("sonarr", func() (err error) { series, err = c.Sonarr.AllSeries(ctx); return })
	}
	if c.Radarr != nil {
		fetch("radarr", func() (err error) { movies, err = c.Radarr.Movies(ctx); return })
	}
	if c.Lidarr != nil {
		fetch("lidarr", func() (err error) { artists, err = c.Lidarr.Artists(ctx); return })
		fetch("lidarr", func() (err error) { albums, err = c.Lidarr.Albums(ctx, 0); return })
	}
	wg.Wait()
	if errs["lidarr"] != "" {
		artists = nil
	}

	items := make([]LibraryItem, 0, len(series)+len(movies))
	for _, s := range series {
		items = append(items, seriesItem(s))
	}
	for _, m := range movies {
		items = append(items, movieItem(m))
	}
	byArtist := map[int][]arr.Album{}
	for _, al := range albums {
		byArtist[al.ArtistID] = append(byArtist[al.ArtistID], al)
	}
	for _, ar := range artists {
		items = append(items, artistItem(ar, byArtist[ar.ID]))
	}
	// Native mode without Sonarr/Radarr: roarr's own library.json.
	for _, kind := range media.Kinds {
		if l.app.nativeLib(kind) {
			items = append(items, l.app.Native.libraryItems(kind)...)
		}
	}
	l.apply(items, errs)
	for k, v := range errs {
		slog.Warn("library refresh failed", "service", k, "err", v)
	}
}

// apply installs a freshly loaded library and delivers the change to
// subscribers. The etag covers items and errors, so an error-only change is
// a patch too.
func (l *Library) apply(items []LibraryItem, errs map[string]string) {
	if items == nil {
		items = []LibraryItem{}
	}
	if errs == nil {
		errs = map[string]string{}
	}
	l.mu.Lock()
	// Keep the previous side of the library when one service failed.
	failed := map[media.Kind]bool{media.TV: errs["sonarr"] != "", media.Movie: errs["radarr"] != "", media.Music: errs["lidarr"] != ""}
	for _, old := range l.items {
		if failed[old.Kind] {
			items = append(items, old)
		}
	}
	sort.Slice(items, func(i, j int) bool { return sortKey(items[i]) < sortKey(items[j]) })
	byKey := make(map[string]int, len(items))
	for i, it := range items {
		byKey[it.Key] = i
	}
	etag := etagOf(items, errs)
	if etag == l.etag {
		l.at = time.Now()
		l.mu.Unlock()
		return
	}
	p := l.diffLocked(items, errs, etag)
	l.items, l.byKey, l.etag, l.at, l.errors = items, byKey, etag, time.Now(), errs
	l.publishLocked(p)
	l.mu.Unlock()
}

func etagOf(items []LibraryItem, errs map[string]string) string {
	h := sha1.New()
	b, _ := json.Marshal(items)
	h.Write(b)
	b, _ = json.Marshal(errs)
	h.Write(b)
	return `"` + hex.EncodeToString(h.Sum(nil)[:8]) + `"`
}

func (l *Library) diffLocked(items []LibraryItem, errs map[string]string, etag string) Patch {
	p := Patch{From: l.etag, Etag: etag, Upsert: []LibraryItem{}, Remove: []string{}, Errors: cloneErrors(errs)}
	old := make(map[string]LibraryItem, len(l.items))
	for _, it := range l.items {
		old[it.Key] = it
	}
	seen := make(map[string]bool, len(items))
	for _, it := range items {
		seen[it.Key] = true
		if o, ok := old[it.Key]; !ok || !reflect.DeepEqual(o, it) {
			p.Upsert = append(p.Upsert, it)
		}
	}
	for _, it := range l.items {
		if !seen[it.Key] {
			p.Remove = append(p.Remove, it.Key)
		}
	}
	return p
}

// publishLocked drops a subscriber whose buffer is full instead of blocking
// the load; the client reconnects with its etag and resyncs.
func (l *Library) publishLocked(p Patch) {
	for s := range l.subs {
		select {
		case s.ch <- p:
		default:
			delete(l.subs, s)
			close(s.ch)
		}
	}
}

func sortKey(it LibraryItem) string {
	t := it.SortTitle
	if t == "" {
		t = it.Title
	}
	return t + "\x00" + string(it.Kind)
}

func (l *Library) loop(ctx context.Context) {
	l.Load(ctx)
	t := time.NewTicker(90 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-l.kick:
			// Coalesce bursts of refresh requests (e.g. several grabs).
			time.Sleep(300 * time.Millisecond)
		}
		lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		l.Load(lctx)
		cancel()
	}
}

func seriesItem(s arr.Series) LibraryItem {
	it := LibraryItem{
		Key: "tv:" + strconv.Itoa(s.ID), Kind: media.TV, ID: s.ID, Title: s.Title, SortTitle: s.SortTitle, Year: s.Year,
		Poster: arr.Poster(s.Images), Status: s.Status, Network: s.Network, Monitored: s.Monitored,
		TvdbID: s.TvdbID, TmdbID: s.TmdbID, ImdbID: s.ImdbID, Anime: s.SeriesType == "anime",
	}
	if s.Statistics != nil {
		it.Have = s.Statistics.EpisodeFileCount
		it.Total = s.Statistics.EpisodeCount
		it.SizeOnDisk = s.Statistics.SizeOnDisk
	}
	seen := map[string]bool{s.Title: true}
	for _, a := range s.AlternateTitles {
		if !seen[a.Title] && len(it.Aliases) < 4 {
			it.Aliases = append(it.Aliases, a.Title)
			seen[a.Title] = true
		}
	}
	return it
}

// artistItem counts an artist's albums on disk out of those on disk or
// monitored, as roarr's own music library does.
func artistItem(ar arr.Artist, albums []arr.Album) LibraryItem {
	it := LibraryItem{
		Key: "music:" + strconv.Itoa(ar.ID), Kind: media.Music, ID: ar.ID, Title: ar.ArtistName, SortTitle: ar.SortName,
		Poster: arr.Poster(ar.Images), Monitored: ar.Monitored, MBID: ar.ForeignArtistID, SizeOnDisk: ar.Statistics.SizeOnDisk,
	}
	for _, al := range albums {
		on := al.Statistics.TrackFileCount > 0
		if on {
			it.Have++
		}
		if on || al.Monitored {
			it.Total++
		}
	}
	return it
}

func movieItem(m arr.Movie) LibraryItem {
	it := LibraryItem{
		Key: "movie:" + strconv.Itoa(m.ID), Kind: media.Movie, ID: m.ID, Title: m.Title, Year: m.Year,
		Poster: arr.Poster(m.Images), Status: m.Status, Network: m.Studio, Monitored: m.Monitored,
		TmdbID: m.TmdbID, ImdbID: m.ImdbID, Total: 1, SizeOnDisk: m.SizeOnDisk,
	}
	if m.HasFile {
		it.Have = 1
	}
	if m.OriginalTitle != "" && m.OriginalTitle != m.Title {
		it.Aliases = append(it.Aliases, m.OriginalTitle)
	}
	return it
}
