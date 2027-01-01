package app

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
)

// The browser receives the whole library so typing in the search box
// filters it without a network round trip.
type LibraryItem struct {
	Key        string     `json:"key"` // "tv:12" | "movie:4"
	Kind       media.Kind `json:"kind"`
	Source     string     `json:"source,omitempty"`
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
	Aliases    []string   `json:"aliases,omitempty"`
	Anime      bool       `json:"anime,omitempty"`
}

type LibrarySnapshot struct {
	Etag   string            `json:"etag"`
	Items  []LibraryItem     `json:"items"`
	Errors map[string]string `json:"errors"`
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

const LibraryFirstBatch = 64

// LibraryUpdate carries either a patch or a temporary screen of titles.
// A non-nil, empty preview withdraws a screen that is no longer valid.
type LibraryUpdate struct {
	Patch
	Preview []LibraryItem
}

type libraryChange struct {
	from    string
	keys    []string
	removed bool
}

type Library struct {
	app *App

	mu    sync.RWMutex
	items []LibraryItem
	byKey map[string]int

	byTvdb      map[int]int
	byTmdbShow  map[int]int
	byTmdbMovie map[int]int

	etag               string
	started, published uint64
	retryOnError       uint64
	errors             map[string]string
	coldTV, coldMovies bool
	kick               chan struct{}
	subs               map[chan LibraryUpdate]struct{}
	preview            []LibraryItem
	last               Patch
	history            []libraryChange
}

func newLibrary(a *App) *Library {
	return &Library{
		app: a, errors: map[string]string{},
		coldTV: true, coldMovies: true,
		kick: make(chan struct{}, 1), subs: map[chan LibraryUpdate]struct{}{},
	}
}

// Subscribe captures the snapshot, the last small patch leading to it (if
// available) and registration under one lock, so no patch falls between them.
// cancel may be called more than once; a subscriber that falls behind is
// dropped (its channel closes) and must resync.
func (l *Library) Subscribe() (LibrarySnapshot, Patch, <-chan LibraryUpdate, func()) {
	return l.SubscribeSince("")
}

// SubscribeSince replaces the last patch with one covering all missed
// changes when the subscriber supplies a nonempty etag.
func (l *Library) SubscribeSince(since string) (LibrarySnapshot, Patch, <-chan LibraryUpdate, func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := make(chan LibraryUpdate, 8)
	if l.preview != nil {
		s <- LibraryUpdate{Preview: l.preview}
	}
	l.subs[s] = struct{}{}
	cancel := func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if _, ok := l.subs[s]; ok {
			delete(l.subs, s)
			close(s)
		}
	}
	snap := LibrarySnapshot{Etag: l.etag, Items: l.items, Errors: maps.Clone(l.errors)}
	patch := l.last
	if since != "" {
		patch = l.replayLocked(since, snap)
	}
	return snap, patch, s, cancel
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
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.findIDLocked(l.byTvdb, id)
}

// FindTmdbMovie returns the library movie with this TMDB id.
func (l *Library) FindTmdbMovie(id int) (LibraryItem, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.findIDLocked(l.byTmdbMovie, id)
}

// FindTmdbShow returns the library series with this TMDB id.
func (l *Library) FindTmdbShow(id int) (LibraryItem, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.findIDLocked(l.byTmdbShow, id)
}

func (l *Library) findIDLocked(index map[int]int, id int) (LibraryItem, bool) {
	if i, ok := index[id]; ok {
		return l.items[i], true
	}
	return LibraryItem{}, false
}

// A tab may still show the old library. Bind actions to the displayed
// source without including internal server addresses in the shelf.
func (c *Clients) librarySource(k media.Kind) string {
	if cl := c.Arr(k); cl != nil {
		sum := sha1.Sum([]byte(cl.Base))
		return hex.EncodeToString(sum[:8])
	}
	return "roarr"
}

func (l *Library) changeSources(old, next *Clients) {
	tv := old.librarySource(media.TV) != next.librarySource(media.TV)
	movie := old.librarySource(media.Movie) != next.librarySource(media.Movie)
	// Without an Arr client, turning native imports off removes the source.
	if old.nativeImport != next.nativeImport {
		tv = tv || next.Sonarr == nil
		movie = movie || next.Radarr == nil
	}
	if !tv && !movie {
		return
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	l.published = l.started // discard loads still running against the old clients
	if l.etag == "" {
		l.withdrawPreviewLocked()
		return
	}
	errs := maps.Clone(l.errors)
	if tv {
		l.coldTV = l.coldTV && old.Sonarr == nil
		delete(errs, "sonarr")
	}
	if movie {
		l.coldMovies = l.coldMovies && old.Radarr == nil
		delete(errs, "radarr")
	}
	var kept []LibraryItem
	for _, it := range l.items {
		if it.Kind == media.TV && !tv || it.Kind == media.Movie && !movie {
			kept = append(kept, it)
		}
	}
	l.installLocked(kept, errs)
}

func (l *Library) withdrawPreviewLocked() {
	if l.preview != nil {
		l.preview = nil
		l.sendLocked(LibraryUpdate{Preview: []LibraryItem{}})
	}
}

// Refresh asks the loop to reload soon (coalesced).
func (l *Library) Refresh(ctx context.Context) {
	select {
	case l.kick <- struct{}{}:
	default:
	}
}

// The early load can reach an app still starting up. When discovery finishes,
// give that load one more chance, even if its response is still in flight.
func (l *Library) retryFailedLoad() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.started > l.published {
		l.retryOnError = l.started
	} else {
		l.retryAfterDiscoveryLocked()
	}
}

func (l *Library) coldFailuresLocked() (bool, bool) {
	return l.coldTV && l.errors["sonarr"] != "", l.coldMovies && l.errors["radarr"] != ""
}

func (l *Library) retryAfterDiscoveryLocked() {
	// Startup retries already cover cold failures without querying healthy sources.
	if tv, movies := l.coldFailuresLocked(); !tv && !movies && len(l.errors) > 0 {
		l.Refresh(context.Background())
	}
}

// Only an explicit [] means the library is empty. On a decode error
// even a nonempty slice may contain incomplete rows.
func requireList[T any](items []T, err error) ([]T, error) {
	if err != nil {
		return nil, err
	}
	if items == nil {
		return nil, errors.New("expected a list from the server")
	}
	return items, nil
}

// Load reloads synchronously.
func (l *Library) Load(ctx context.Context) {
	l.load(ctx, false)
}

// load reports whether any source still hasn't answered since startup.
func (l *Library) load(ctx context.Context, retry bool) bool {
	l.mu.Lock()
	loadTV, loadMovies := true, true
	if retry {
		loadTV, loadMovies = l.coldFailuresLocked()
		// A partial retry must never supersede a full refresh in flight.
		if l.started != l.published || !loadTV && !loadMovies {
			l.mu.Unlock()
			return loadTV || loadMovies
		}
	}
	l.started++
	load := l.started
	previewSize := 0
	if l.etag == "" && l.preview == nil {
		previewSize = LibraryFirstBatch
	}
	l.mu.Unlock()

	c := l.app.C()
	var (
		wg                  sync.WaitGroup
		previewKind         media.Kind
		otherPreview        []LibraryItem
		series              []arr.Series
		movies              []arr.Movie
		seriesErr, movieErr error
	)
	bothPending := c.Sonarr != nil && c.Radarr != nil
	offerPreview := func(rows []LibraryItem) {
		if l.preview != nil {
			// The first stream can still fail.
			otherPreview = rows
			return
		}
		previewKind = rows[0].Kind
		l.preview = rows
		l.sendLocked(LibraryUpdate{Preview: rows})
	}
	preview := func(kind media.Kind, shows []arr.Series, films []arr.Movie, done bool) {
		if previewSize == 0 {
			return
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		if load <= l.published || l.etag != "" {
			return
		}
		if done {
			if previewKind == kind && shows == nil && films == nil {
				l.withdrawPreviewLocked()
				if otherPreview != nil {
					offerPreview(otherPreview)
				}
			}
			otherPreview = nil
			// A complete short list only helps while the other side is pending.
			if !bothPending {
				return
			}
			bothPending = false
		}
		if n := len(shows) + len(films); n > 0 && n <= previewSize && (l.preview == nil || bothPending) {
			offerPreview(c.libraryItems(shows, films))
		}
	}
	if loadTV && c.Sonarr != nil {
		wg.Go(func() {
			series, seriesErr = requireList(c.Sonarr.AllSeriesWithPreview(ctx, previewSize, func(rows []arr.Series) {
				preview(media.TV, rows, nil, false)
			}))
			preview(media.TV, series, nil, true)
		})
	}
	if loadMovies && c.Radarr != nil {
		wg.Go(func() {
			movies, movieErr = requireList(c.Radarr.MoviesWithPreview(ctx, previewSize, func(rows []arr.Movie) {
				preview(media.Movie, nil, rows, false)
			}))
			preview(media.Movie, nil, movies, true)
		})
	}
	if previewSize > 0 && ctx.Err() == nil {
		if rows := l.app.nativePreview(ctx, c); len(rows) > 0 {
			l.mu.Lock()
			if load > l.published && l.etag == "" && ctx.Err() == nil {
				offerPreview(rows)
			}
			l.mu.Unlock()
		}
	}
	wg.Wait()

	errs := map[string]string{}
	if seriesErr != nil {
		errs["sonarr"] = seriesErr.Error()
	}
	if movieErr != nil {
		errs["radarr"] = movieErr.Error()
	}

	items := c.libraryItems(series, movies)
	if !retry {
		items = l.app.appendNativeItems(items)
	}
	l.mu.Lock()
	if load > l.published {
		l.published = load
		l.coldTV = l.coldTV && series == nil
		l.coldMovies = l.coldMovies && movies == nil
		if retry {
			// A cold source has never supplied rows. All existing rows stay.
			next := maps.Clone(l.errors)
			if loadTV {
				delete(next, "sonarr")
			}
			if loadMovies {
				delete(next, "radarr")
			}
			maps.Copy(next, errs)
			if !maps.Equal(next, l.errors) {
				l.installLocked(append(items, l.items...), next)
			}
		} else {
			l.applyLocked(items, errs)
		}
		if load == l.retryOnError {
			l.retryAfterDiscoveryLocked()
		}
	}
	coldTV, coldMovies := l.coldFailuresLocked()
	l.mu.Unlock()
	for k, v := range errs {
		slog.Warn("library refresh failed", "service", k, "err", v)
	}
	return coldTV || coldMovies
}

// Preview the recorded files. The one disk scan stays after the Arr request
// so the final list includes edits and files that changed during the wait.
func (a *App) nativePreview(ctx context.Context, c *Clients) []LibraryItem {
	var kind media.Kind
	switch {
	case c.Sonarr != nil && a.nativeLib(media.Movie):
		kind = media.Movie
	case c.Radarr != nil && a.nativeLib(media.TV):
		kind = media.TV
	default:
		return nil
	}
	n := a.Native
	titles := n.store.Titles()
	rows := make([]LibraryItem, 0, min(len(titles), LibraryFirstBatch))
	for _, t := range titles {
		if ctx.Err() != nil || len(rows) == LibraryFirstBatch {
			break
		}
		if t.Kind != kind || NativeID(t) == 0 {
			continue
		}
		records := n.store.Files(t.Key())
		files := make([]importer.LibraryFile, len(records))
		for i, r := range records {
			files[i] = importer.LibraryFile{Size: r.Size, Season: r.Season, Episodes: r.Episodes}
		}
		rows = append(rows, n.libraryItem(t, files))
	}
	return rows
}

func (c *Clients) libraryItems(series []arr.Series, movies []arr.Movie) []LibraryItem {
	items := make([]LibraryItem, 0, len(series)+len(movies))
	tv, movie := c.librarySource(media.TV), c.librarySource(media.Movie)
	for _, s := range series {
		it := seriesItem(s)
		it.Source = tv
		items = append(items, it)
	}
	for _, m := range movies {
		it := movieItem(m)
		it.Source = movie
		items = append(items, it)
	}
	return items
}

// applyLocked installs a freshly loaded library and delivers the change to
// subscribers. The etag covers items and errors, so an error-only change is
// a patch too.
func (l *Library) applyLocked(items []LibraryItem, errs map[string]string) {
	if errs == nil {
		errs = map[string]string{}
	}
	// Keep the previous side of the library when one service failed.
	if errs["sonarr"] != "" || errs["radarr"] != "" {
		for _, old := range l.items {
			if (old.Kind == media.TV && errs["sonarr"] != "") || (old.Kind == media.Movie && errs["radarr"] != "") {
				items = append(items, old)
			}
		}
	}
	l.installLocked(items, errs)
}

func (l *Library) installLocked(items []LibraryItem, errs map[string]string) {
	if items == nil {
		items = []LibraryItem{}
	}
	sort.Slice(items, func(i, j int) bool { return sortKey(items[i]) < sortKey(items[j]) })
	etag := etagOf(items, errs)
	if etag == l.etag {
		return
	}
	byKey := make(map[string]int, len(items))
	shows := 0
	for i := range items {
		byKey[items[i].Key] = i
		if items[i].Kind == media.TV {
			shows++
		}
	}
	p := l.diffLocked(items, byKey, errs, etag)
	l.byTvdb = make(map[int]int, shows)
	l.byTmdbShow = make(map[int]int, shows)
	l.byTmdbMovie = make(map[int]int, len(items)-shows)
	// Index backwards so duplicate IDs (including zero) keep the first sorted match.
	for i := len(items) - 1; i >= 0; i-- {
		it := &items[i]
		switch it.Kind {
		case media.TV:
			l.byTvdb[it.TvdbID] = i
			l.byTmdbShow[it.TmdbID] = i
		case media.Movie:
			l.byTmdbMovie[it.TmdbID] = i
		}
	}
	l.items, l.byKey, l.etag, l.errors = items, byKey, etag, errs
	l.preview = nil
	l.publishLocked(p)
}

func etagOf(items []LibraryItem, errs map[string]string) string {
	h := sha1.New()
	b, _ := json.Marshal(items)
	h.Write(b)
	b, _ = json.Marshal(errs)
	h.Write(b)
	return `"` + hex.EncodeToString(h.Sum(nil)[:8]) + `"`
}

func (l *Library) diffLocked(items []LibraryItem, byKey map[string]int, errs map[string]string, etag string) Patch {
	p := Patch{From: l.etag, Etag: etag, Upsert: []LibraryItem{}, Remove: []string{}, Errors: maps.Clone(errs)}
	for _, it := range items {
		if i, ok := l.byKey[it.Key]; !ok || !reflect.DeepEqual(l.items[i], it) {
			p.Upsert = append(p.Upsert, it)
		}
	}
	for _, it := range l.items {
		if _, ok := byKey[it.Key]; !ok {
			p.Remove = append(p.Remove, it.Key)
		}
	}
	return p
}

func (l *Library) publishLocked(p Patch) {
	l.sendLocked(LibraryUpdate{Patch: p})
	const limit = 32
	n := len(p.Upsert) + len(p.Remove)
	if p.From == "" || n > limit {
		l.last, l.history = Patch{}, nil
		return
	}
	l.last = p
	keys := make([]string, 0, n)
	for _, item := range p.Upsert {
		keys = append(keys, item.Key)
	}
	keys = append(keys, p.Remove...)
	l.history = append(l.history, libraryChange{from: p.From, keys: keys, removed: len(p.Remove) > 0})
	budget := limit
	for i, change := range slices.Backward(l.history) {
		budget -= max(1, len(change.keys)) // Error-only changes also occupy a slot.
		if budget < 0 {
			l.history = slices.Delete(l.history, 0, i+1)
			break
		}
	}
}

func (l *Library) replayLocked(since string, snap LibrarySnapshot) Patch {
	// An etag can recur after a removal. Keep that removal in the replay
	// decision even if a later change starts from the same shelf.
	i := slices.IndexFunc(l.history, func(c libraryChange) bool { return c.from == since })
	if i < 0 || since == snap.Etag {
		return Patch{}
	}
	if i == len(l.history)-1 {
		return l.last
	}
	p := Patch{From: since, Etag: snap.Etag, Upsert: []LibraryItem{}, Remove: []string{}, Errors: snap.Errors}
	seen := map[string]bool{}
	removed := false
	for _, change := range l.history[i:] {
		removed = removed || change.removed
		for _, key := range change.keys {
			if seen[key] {
				continue
			}
			seen[key] = true
			if index, ok := l.byKey[key]; ok {
				p.Upsert = append(p.Upsert, l.items[index])
			} else {
				p.Remove = append(p.Remove, key)
			}
		}
	}
	// Only a removal or snapshot tells the browser to discard cached
	// title details when a different title reuses the same local ID.
	if removed && len(p.Remove) == 0 {
		return Patch{}
	}
	sort.Slice(p.Upsert, func(i, j int) bool {
		return l.byKey[p.Upsert[i].Key] < l.byKey[p.Upsert[j].Key]
	})
	return p
}

// A full subscriber buffer drops the connection so it can resync.
func (l *Library) sendLocked(update LibraryUpdate) {
	for s := range l.subs {
		select {
		case s <- update:
		default:
			delete(l.subs, s)
			close(s)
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
	if ctx.Err() != nil {
		return
	}
	// Publishing an empty snapshot before discovery would clear a cached shelf.
	if l.app.C().waitingForLibrary(l.app.Settings.Get()) {
		select {
		case <-ctx.Done():
			return
		case <-l.kick:
		}
	}
	cold := l.load(ctx, false)
	t := time.NewTicker(90 * time.Second)
	defer t.Stop()
	backoff := time.Second
	for {
		var retry <-chan time.Time
		if cold && backoff > 0 && backoff <= 32*time.Second {
			retry = time.After(backoff)
		}
		retryOnly := false
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			backoff = 0
		case <-retry:
			retryOnly = true
			backoff *= 2
		case <-l.kick:
			select {
			case <-ctx.Done():
				return
			case <-time.After(300 * time.Millisecond):
			}
			// This load covers kicks during the delay. Keep any that arrive during Load.
			select {
			case <-l.kick:
			default:
			}
		}
		lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		cold = l.load(lctx, retryOnly)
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
