package app

import (
	"context"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/httpx"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/release"
	"github.com/noxaur/roarr/internal/torrent"
)

// GrabRequest asks roarr to download one release.
type GrabRequest struct {
	Kind       media.Kind `json:"kind"`
	SeriesID   int        `json:"seriesId"` // Sonarr id, 0 when not in the library yet
	TvdbID     int        `json:"tvdbId"`
	MovieID    int        `json:"movieId"` // Radarr id, 0 when not in the library yet
	TmdbID     int        `json:"tmdbId"`
	EpisodeIDs []int      `json:"episodeIds"`
	Release    Release    `json:"release"`
	// Force skips the *arr decision engine and hands the release straight to
	// qBittorrent (the *arr still imports it). For "I know what I want".
	Force bool `json:"force"`
	// WatchFirst overrides the setting for this grab.
	WatchFirst *bool `json:"watchFirst,omitempty"`
}

// OK records an acknowledgement. Only OK && !Unconfirmed counts as
// success: either the handoff or the persistence of the job can be in doubt.
type GrabResult struct {
	OK          bool     `json:"ok"`
	Via         string   `json:"via,omitempty"` // sonarr | radarr | qbittorrent
	Message     string   `json:"message"`
	Warning     string   `json:"warning,omitempty"`
	Rejections  []string `json:"rejections,omitempty"`
	Retryable   bool     `json:"retryable,omitempty"`
	Unconfirmed bool     `json:"unconfirmed,omitempty"`
	CanForce    bool     `json:"canForce,omitempty"`
	SeriesID    int      `json:"seriesId,omitempty"`
	MovieID     int      `json:"movieId,omitempty"`
	Hash        string   `json:"hash,omitempty"`
	WatchFirst  bool     `json:"watchFirst,omitempty"`
}

func (r *GrabResult) warn(msg string) {
	r.Warning = strings.TrimSpace(r.Warning + " " + msg)
	r.Message += " " + msg
}

// A failed fetch is safe to replace. A lost response to an add may mean
// the client is already downloading it.
type releaseError struct{ error }
type uncertainGrab struct{ error }

func rejectedRelease(err error) bool {
	var he *httpx.Error
	return errors.As(err, &he) && (he.Status == http.StatusBadRequest || he.Status == http.StatusUnprocessableEntity)
}

func submissionError(err error) error {
	if rejectedRelease(err) {
		return releaseError{err}
	}
	var he *httpx.Error
	if err == nil || errors.As(err, &he) && he.Status >= 400 && he.Status < 500 && he.Status != http.StatusRequestTimeout {
		return err
	}
	return uncertainGrab{err}
}

// Grab downloads a release through the configured Backend. With the arr
// backend a release the *arr declines is always pushed past its decision
// engine; roarr never gives up on a grab the user asked for. With the
// native backend it goes straight to qBittorrent and roarr imports it.
func (a *App) Grab(ctx context.Context, g GrabRequest) (GrabResult, error) {
	var res GrabResult
	var err error
	b := a.Backend()
	switch g.Kind {
	case media.Movie:
		if !g.Force && !release.Parse(g.Release.Title).SingleMovie() {
			err = releaseError{errors.New("release does not describe one movie")}
			break
		}
		res, err = b.GrabMovie(ctx, g)
	case media.TV:
		res, err = b.GrabEpisodes(ctx, g)
	default:
		err = fmt.Errorf("%w %q", ErrUnknownKind, g.Kind)
	}
	var bad releaseError
	var uncertain uncertainGrab
	switch {
	case errors.As(err, &bad), errors.Is(err, qbit.ErrRejected):
		res.Message, res.Retryable = strings.TrimSpace(err.Error()+" "+res.Warning), true
		err = nil
	case errors.As(err, &uncertain), errors.Is(err, qbit.ErrAddUnconfirmed):
		res.Message, res.Unconfirmed = strings.TrimSpace(err.Error()+" "+res.Warning), true
		err = nil
	case err == nil && !res.OK && !res.Unconfirmed:
		res.Retryable = !episodeLevel(res.Rejections)
	}
	switch {
	case err != nil:
		slog.Warn("grab failed", "kind", g.Kind, "title", g.Release.Title, "backend", b.Name(), "force", g.Force, "err", err)
	case res.Unconfirmed:
		slog.Warn("grab unconfirmed", "kind", g.Kind, "title", g.Release.Title, "via", res.Via, "hash", res.Hash, "message", res.Message)
	case !res.OK:
		slog.Warn("grab declined", "kind", g.Kind, "title", g.Release.Title, "message", res.Message, "rejections", res.Rejections)
	default:
		slog.Info("grab ok", "kind", g.Kind, "title", g.Release.Title, "via", res.Via, "hash", res.Hash, "message", res.Message)
	}
	if err == nil && (res.OK || res.Unconfirmed && res.Hash != "") {
		a.Library.Refresh(ctx)
		// A grab that added the title knows its id only from the result.
		if res.SeriesID != 0 {
			g.SeriesID = res.SeriesID
		}
		if res.MovieID != 0 {
			g.MovieID = res.MovieID
		}
		a.forget(g)
	}
	return res, err
}

func (a *App) forget(g GrabRequest) {
	a.detailMu.Lock()
	defer a.detailMu.Unlock()
	if g.SeriesID != 0 {
		delete(a.details, fmt.Sprintf("tv:%d", g.SeriesID))
	}
	if g.MovieID != 0 {
		delete(a.details, fmt.Sprintf("movie:%d", g.MovieID))
	}
}

// ensureSeries returns the Sonarr series id, adding the show if needed.
func (a *App) ensureSeries(ctx context.Context, g *GrabRequest) (*SeriesDetail, error) {
	c := a.C()
	if c.Sonarr == nil {
		return nil, fmt.Errorf("sonarr %w", ErrNotConfigured)
	}
	if g.SeriesID == 0 && g.TvdbID != 0 {
		if it, ok := a.Library.FindTvdb(g.TvdbID); ok {
			g.SeriesID = it.ID
		}
	}
	if g.SeriesID == 0 {
		if g.TvdbID == 0 {
			return nil, errors.New("need a TVDB id to add this show to Sonarr")
		}
		profile, root, err := defaults(ctx, c.Sonarr.Client, "1080")
		if err != nil {
			return nil, err
		}
		s, err := c.Sonarr.Add(ctx, arr.AddSeries{TvdbID: g.TvdbID, QualityProfileID: profile, RootFolder: root})
		if err != nil {
			return nil, fmt.Errorf("adding show to Sonarr: %w", err)
		}
		g.SeriesID = s.ID
		slog.Info("added series to sonarr", "title", s.Title, "id", s.ID)
		a.Library.Refresh(ctx)
		// Sonarr fills in a new show's episodes in a background refresh.
		// Matching the release before that sees no episodes, so a pack
		// would get no watch-first job and nothing would track it.
		id := g.SeriesID
		return awaitEpisodes(ctx, func(ctx context.Context) (*SeriesDetail, error) { return a.sonarrSeries(ctx, id, seriesGrab) })
	}
	return a.sonarrSeries(ctx, g.SeriesID, seriesGrab)
}

// How long a grab waits for an *arr app to fill in a title it just added.
var (
	refreshWait = 30 * time.Second
	refreshPoll = time.Second
)

// Sonarr can return the new series before its first episode list is ready.
func awaitEpisodes(ctx context.Context, fetch func(context.Context) (*SeriesDetail, error)) (*SeriesDetail, error) {
	deadline := time.Now().Add(refreshWait)
	for {
		v, err := fetch(ctx)
		if err != nil || hasEpisodes(v) || !time.Now().Before(deadline) {
			return v, err
		}
		select {
		case <-ctx.Done():
			return v, nil
		case <-time.After(refreshPoll):
		}
	}
}

func hasEpisodes(d *SeriesDetail) bool {
	for _, s := range d.Seasons {
		if len(s.Episodes) > 0 {
			return true
		}
	}
	return false
}

// defaults picks a quality profile (preferring one matching hint) and the
// first root folder.
func defaults(ctx context.Context, c *arr.Client, hint string) (int, string, error) {
	profiles, err := c.QualityProfiles(ctx)
	if err != nil {
		return 0, "", err
	}
	roots, err := c.RootFolders(ctx)
	if err != nil {
		return 0, "", err
	}
	if len(profiles) == 0 || len(roots) == 0 {
		return 0, "", fmt.Errorf("%s needs at least one quality profile and root folder", c.Service)
	}
	pid := profiles[0].ID
	for _, p := range profiles {
		if strings.Contains(p.Name, hint) {
			pid = p.ID
			break
		}
	}
	return pid, roots[0].Path, nil
}

// realEpisodes maps synthetic IDs (show was not in Sonarr) to real ones and
// recomputes which episodes the release covers.
func realEpisodes(d *SeriesDetail, g GrabRequest) (wanted, covers []int) {
	byNum := map[[2]int]int{}
	for _, s := range d.Seasons {
		for _, e := range s.Episodes {
			byNum[[2]int{e.Season, e.Number}] = e.ID
		}
	}
	for _, id := range g.EpisodeIDs {
		if id < 0 {
			n := -id
			if real, ok := byNum[[2]int{n / 10000, n % 10000}]; ok {
				wanted = append(wanted, real)
			}
		} else {
			wanted = append(wanted, id)
		}
	}
	covers = release.Selectable(release.Parse(g.Release.Title), showForMatching(d))
	return wanted, covers
}

// Resolve synthetic IDs again at submission. A cached preview, changed
// metadata or a direct API caller cannot add an unrequested season.
func (g GrabRequest) checkSelection(d *SeriesDetail, wanted, covers []int) error {
	if g.Force {
		return nil
	}
	if len(g.EpisodeIDs) == 0 {
		// A manual whole-release grab has no episode assignment.
		i := release.Parse(g.Release.Title)
		if i.ScopeIssue == "" && !i.Sample {
			return nil
		}
	}
	covered := set(covers)
	if len(wanted) == 0 || len(wanted) != len(g.EpisodeIDs) ||
		slices.ContainsFunc(wanted, func(id int) bool { return !covered[id] }) ||
		!showForMatching(d).SeasonSelection(wanted)(covers) {
		return releaseError{errors.New("release does not match the selected episodes and seasons")}
	}
	return nil
}

func (d *SeriesDetail) episodesOnDisk() map[int]bool {
	hasFile := map[int]bool{}
	for _, s := range d.Seasons {
		for _, e := range s.Episodes {
			hasFile[e.ID] = e.HasFile
		}
	}
	return hasFile
}

func (b arrBackend) GrabEpisodes(ctx context.Context, g GrabRequest) (res GrabResult, err error) {
	a := b.a
	d, err := a.ensureSeries(ctx, &g)
	if err != nil {
		return GrabResult{}, err
	}
	c := a.C()
	wanted, covers := realEpisodes(d, g)
	if err := g.checkSelection(d, wanted, covers); err != nil {
		return GrabResult{}, err
	}
	// Monitor everything the release brings that is not on disk yet, so the
	// decision engine does not refuse it as "not monitored".
	pick := set(covers)
	for _, id := range wanted {
		pick[id] = true
	}
	var toMonitor []int
	var episodes []arr.Episode
	for _, season := range d.Seasons {
		for _, ep := range season.Episodes {
			if !ep.HasFile && pick[ep.ID] {
				toMonitor = append(toMonitor, ep.ID)
			}
			episodes = append(episodes, arr.Episode{ID: ep.ID, SeasonNumber: ep.Season, Monitored: ep.Monitored})
		}
	}
	monitorErr := c.Sonarr.MonitorSelection(ctx, d.ID, toMonitor, episodes)
	if monitorErr != nil {
		slog.Warn("could not monitor selection", "err", monitorErr)
	}

	res = GrabResult{SeriesID: d.ID}
	watch := a.Settings.Get().Behaviour.WatchFirst
	if g.WatchFirst != nil {
		watch = *g.WatchFirst
	}
	isPack := len(covers) > 1
	// Sonarr's decision engine refuses multi-season / complete-series packs
	// outright. With qBittorrent available roarr takes them directly and
	// imports every episode itself.
	info := release.Parse(g.Release.Title)
	multiSeason := len(info.Seasons) > 1 || info.Complete
	if multiSeason && !g.Force && a.canUseQBit(c.Sonarr.Client, g.Release.Protocol) {
		g.Force = true
		watch = true
		// Sonarr never queues these, so the watch-first job is the only
		// thing that tracks and imports it, even when no episode matched.
		isPack = true
	}

	var warning, alternate string
	var pendingCategory *string
	var track bool
	if g.Force {
		track = watch && isPack && g.Release.Protocol != "usenet"
		hash, hasClient, err := a.directAdd(ctx, c.Sonarr.Client, "tvCategory", g.Release, track)
		if err != nil && hash == "" {
			return GrabResult{}, err
		}
		res.OK, res.Via, res.Hash = true, "qbittorrent", hash
		res.Message = "Sent straight to qBittorrent."
		if err != nil {
			warning = err.Error()
			alternate, pendingCategory = pendingDetails(err)
			res.Message = warning + "."
			res.Unconfirmed, res.OK = true, !errors.Is(err, qbit.ErrAddUnconfirmed)
		}
		if !track && !hasClient {
			res.warn("Sonarr has no enabled qBittorrent client. The download may need a manual import.")
		}
	} else {
		push := pushFor(g.Release)
		push.SeriesID = d.ID
		push.TvdbID = d.TvdbID
		res, err = a.pushGrab(ctx, arrPush{
			cl: c.Sonarr.Client, app: "Sonarr", push: push,
			profile: func(ctx context.Context) (int, error) {
				s, err := c.Sonarr.Series(ctx, d.ID)
				return s.QualityProfile, err
			},
			setProfile: func(ctx context.Context, id int) error { return c.Sonarr.SetQualityProfile(ctx, d.ID, id) },
			anyway:     func() (url.Values, map[string]any) { return sonarrSearchFor(d, covers, wanted) },
		}, &g.Release, res)
		if err != nil || !res.OK {
			return res, err
		}
		track = watch && isPack && a.canUseQBit(c.Sonarr.Client, g.Release.Protocol)
	}
	if track {
		saveErr := a.Watch.Track(WatchJob{Hash: res.Hash, AlternateID: alternate, PendingCategory: pendingCategory, Message: warning, Title: g.Release.Title, Kind: media.TV, SeriesID: d.ID, TvdbID: d.TvdbID, SeriesTitle: d.Title, Wanted: wanted, Covers: covers, AddedPaused: g.Force})
		res.WatchFirst = true
		if saveErr != nil {
			res.Unconfirmed = true
			res.warn("roarr could not save watch.json and will retry. Restarting now could lose this job.")
		}
		if !res.Unconfirmed {
			res.Message += " Episodes will be imported one by one as they finish."
		}
	}
	if monitorErr != nil {
		res.warn("Check monitoring in Sonarr. " + monitorErr.Error())
	}
	return res, nil
}

func (b arrBackend) GrabMovie(ctx context.Context, g GrabRequest) (res GrabResult, err error) {
	a := b.a
	c := a.C()
	if c.Radarr == nil {
		return GrabResult{}, fmt.Errorf("radarr %w", ErrNotConfigured)
	}
	if g.MovieID == 0 && g.TmdbID != 0 {
		if it, ok := a.Library.FindTmdbMovie(g.TmdbID); ok {
			g.MovieID = it.ID
		}
	}
	if g.MovieID == 0 {
		if g.TmdbID == 0 {
			return GrabResult{}, errors.New("need a TMDB id to add this movie to Radarr")
		}
		profile, root, err := defaults(ctx, c.Radarr.Client, "1080")
		if err != nil {
			return GrabResult{}, err
		}
		m, err := c.Radarr.AddMovie(ctx, g.TmdbID, profile, root)
		if err != nil {
			return GrabResult{}, fmt.Errorf("adding movie to Radarr: %w", err)
		}
		g.MovieID = m.ID
		a.Library.Refresh(ctx)
	} else if err := c.Radarr.SetMonitored(ctx, g.MovieID, true); err != nil {
		slog.Warn("could not monitor movie", "err", err)
	}
	res = GrabResult{MovieID: g.MovieID}
	if g.Force {
		hash, hasClient, err := a.directAdd(ctx, c.Radarr.Client, "movieCategory", g.Release, false)
		if err != nil && hash == "" {
			return GrabResult{}, err
		}
		res.OK, res.Via, res.Hash, res.Message = true, "qbittorrent", hash, "Sent straight to qBittorrent."
		if err != nil {
			res.Message = err.Error()
			res.Unconfirmed, res.OK = true, !errors.Is(err, qbit.ErrAddUnconfirmed)
		}
		if !hasClient {
			res.warn("Radarr has no enabled qBittorrent client. The download may need a manual import.")
		}
		return res, nil
	}
	push := pushFor(g.Release)
	push.MovieID = g.MovieID
	push.TmdbID = g.TmdbID
	return a.pushGrab(ctx, arrPush{
		cl: c.Radarr.Client, app: "Radarr", push: push,
		profile: func(ctx context.Context) (int, error) {
			m, err := c.Radarr.Movie(ctx, g.MovieID)
			return m.QualityProfileID, err
		},
		setProfile: func(ctx context.Context, id int) error { return c.Radarr.SetQualityProfile(ctx, g.MovieID, id) },
		anyway: func() (url.Values, map[string]any) {
			return url.Values{"movieId": {strconv.Itoa(g.MovieID)}}, map[string]any{"movieId": g.MovieID}
		},
	}, &g.Release, res)
}

// arrPush is a release for an *arr app to download, with how to get past
// its decision engine.
type arrPush struct {
	cl   *arr.Client
	app  string // as users know it: "Sonarr"
	push arr.PushRelease
	// The title's quality profile, which withAnyQuality swaps for a while.
	profile    func(context.Context) (int, error)
	setProfile func(context.Context, int) error
	// anyway is the app's interactive search that returns the release, and
	// the hints its grab takes; nil when there is none.
	anyway func() (url.Values, map[string]any)
}

// After a decline, retry under the permissive profile. If that still
// fails, try the same release from the app's own search cache.
func (a *App) pushGrab(ctx context.Context, p arrPush, r *Release, res GrabResult) (out GrabResult, err error) {
	a.pushTarget(ctx, p.cl, p.app, *r, &p.push)
	grabbed := confirmGrab(ctx, p.cl, r)
	decisions, err := p.cl.Push(ctx, p.push)
	if err != nil {
		return GrabResult{}, submissionError(err)
	}
	bypassed, stuck := false, ""
	defer func() {
		if stuck != "" {
			out.warn(stuck)
		}
	}()
	if ok, _ := approved(decisions); !ok {
		decisions, stuck, err = a.withAnyQuality(ctx, p.cl, p.profile, p.setProfile,
			func(ctx context.Context) ([]arr.PushDecision, error) {
				d, err := p.cl.Push(ctx, p.push)
				return d, submissionError(err)
			})
		if err != nil {
			return GrabResult{}, err
		}
		bypassed = true
	}
	forced := false
	if ok, rej := approved(decisions); !ok {
		q, extra := p.anyway()
		if q == nil {
			return a.declined(res, p.app+" declined this release", rej, r, p.cl), nil
		}
		if err := a.grabAnyway(ctx, p.cl, q, extra, r); err != nil {
			var uncertain uncertainGrab
			if errors.As(err, &uncertain) {
				return GrabResult{}, err
			}
			return a.declined(res, p.app+" declined this release and could not be made to take it ("+err.Error()+")", rej, r, p.cl), nil
		}
		forced = true
	}
	var unknown error
	if !forced {
		unknown = grabbed()
	}
	res.OK, res.Via, res.Hash = true, strings.ToLower(p.app), strings.ToLower(r.InfoHash)
	switch {
	case unknown != nil:
		res.Unconfirmed = true
		res.Message = fmt.Sprintf("%s approved the release, but roarr could not check that its download client took it (%v). Look in %s → Activity.", p.app, unknown, p.app)
	case forced:
		res.Message = p.app + " is downloading it (all " + p.app + " checks skipped)."
	case bypassed:
		res.Message = p.app + " is downloading it (quality profile bypassed)."
	default:
		res.Message = p.app + " is downloading it."
	}
	return res, nil
}

// Discovery can finish during a grab. Only use the client for the same source.
func (a *App) canUseQBit(src *arr.Client, protocol string) bool {
	c := a.C()
	return protocol != "usenet" && c.QBit != nil && c.App(src.Service) == src
}

func (a *App) declined(res GrabResult, msg string, rej []string, r *Release, src *arr.Client) GrabResult {
	res.Message = msg
	res.Rejections = rej
	res.CanForce = a.canUseQBit(src, r.Protocol)
	return res
}

// sonarrSearchFor picks the narrowest Sonarr interactive search that will
// return the release: the episode for a single episode, the (first) season
// for packs.
func sonarrSearchFor(d *SeriesDetail, covers, wanted []int) (url.Values, map[string]any) {
	ids := covers
	if len(ids) == 0 {
		ids = wanted
	}
	if len(ids) == 0 {
		return nil, nil
	}
	extra := map[string]any{"seriesId": d.ID, "episodeIds": ids}
	if len(ids) == 1 {
		return url.Values{"episodeId": {strconv.Itoa(ids[0])}}, extra
	}
	season := -1
	for _, s := range d.Seasons {
		for _, e := range s.Episodes {
			for _, id := range ids {
				if id == e.ID && (season < 0 || e.Season < season) {
					season = e.Season
				}
			}
		}
	}
	if season < 0 {
		return nil, nil
	}
	return url.Values{"seriesId": {strconv.Itoa(d.ID)}, "seasonNumber": {strconv.Itoa(season)}}, extra
}

// grabAnyway is the last bypass step. A pushed release always goes through
// the decision engine, but a release from the *arr's own interactive search
// can be grabbed from its cache regardless of rejections — what the "grab
// anyway" button in Sonarr/Radarr does. So roarr runs that search, finds the
// same release among the results and grabs it from the cache.
//
// That search is as slow as the *arr's slowest indexer, so it gets its own
// deadline: an auto run grabs its other picks on the caller's budget.
func (a *App) grabAnyway(ctx context.Context, c *arr.Client, q url.Values, extra map[string]any, r *Release) error {
	ctx, cancel := context.WithTimeout(ctx, grabAnywayWait)
	defer cancel()
	results, err := c.InteractiveSearch(ctx, q)
	if err != nil {
		return err
	}
	hit, ok := arr.MatchCached(results, r.GUID, r.InfoHash, r.Title, r.Size)
	if !ok {
		return fmt.Errorf("%s's own indexers did not return this release", c.Service)
	}
	slog.Info("grabbing release past the decision engine", "service", c.Service, "title", hit.Title, "rejections", hit.Rejections)
	if err := c.GrabCached(ctx, hit, extra); err != nil {
		if !rejectedRelease(err) {
			return uncertainGrab{err}
		}
		return err
	}
	// A title and size match can be another tracker's copy. If the
	// cache lacks a hash, watch-first needs this title for queue lookup.
	r.InfoHash = hit.InfoHash
	if hit.Title != "" {
		r.Title = hit.Title
	}
	if hit.Protocol != "" {
		r.Protocol = hit.Protocol
	}
	return nil
}

// withAnyQuality runs push with the title moved to the permissive bypass
// profile and moves it back afterwards. The *arr hands an approved push to
// its download client inside the push request, and imports do not check the
// profile's allowed qualities, so the bypass only has to last for the push.
// When the title cannot be moved back it stays on the bypass profile, which
// changes what the *arr grabs for it from then on: stuck says so, for the
// grab result.
func (a *App) withAnyQuality(ctx context.Context, c *arr.Client, current func(context.Context) (int, error), set func(context.Context, int) error, push func(context.Context) ([]arr.PushDecision, error)) (decisions []arr.PushDecision, stuck string, err error) {
	a.bypassMu.Lock()
	defer a.bypassMu.Unlock()
	orig, err := current(ctx)
	if err != nil {
		return nil, "", err
	}
	anyID, err := c.EnsureBypassProfile(ctx)
	if err != nil {
		return nil, "", err
	}
	if orig != anyID {
		// The restore is in place before the switch: a switch cut short (the
		// grab was cancelled, the answer was lost) may still have landed.
		defer func() {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			rerr := set(rctx, orig)
			if rerr != nil {
				rerr = set(rctx, orig)
			}
			if rerr == nil {
				return
			}
			slog.Error("could not restore quality profile", "service", c.Service, "profile", orig, "err", rerr)
			stuck = fmt.Sprintf("Its quality profile could not be put back (%v): the title is still on %q, so set its profile again in %s.", rerr, arr.BypassProfileName, strings.ToUpper(c.Service[:1])+c.Service[1:])
			if err != nil {
				err = fmt.Errorf("%w. %s", err, stuck)
			}
		}()
		if err := set(ctx, anyID); err != nil {
			return nil, "", fmt.Errorf("switching to the %q profile: %w", arr.BypassProfileName, err)
		}
	}
	decisions, err = push(ctx)
	return decisions, "", err
}

// How long a grab waits for the *arr to record its "grabbed" history event,
// and how long its "grab anyway" search may take.
var (
	grabConfirmWait = 8 * time.Second
	grabAnywayWait  = 40 * time.Second
	grabConfirmPoll = 400 * time.Millisecond
)

// confirmGrab is called before a push and notes the newest "grabbed" history
// event (ids grow with time). The func it returns then waits briefly for a
// newer one for title. An approved push only means the decision engine liked
// it; the event appears once the download client actually accepted it. An
// absent or unreadable event cannot prove refusal.
func confirmGrab(ctx context.Context, c *arr.Client, release *Release) func() error {
	ids := magnetIDs(release.MagnetURL)
	if len(ids) == 0 {
		ids = magnetIDs(release.DownloadURL)
	}
	if release.InfoHash != "" {
		ids = append(ids, strings.ToLower(release.InfoHash))
	}
	last := 0
	rows, err := c.Grabs(ctx, 1)
	if len(rows) > 0 {
		last = rows[0].ID
	}
	return func() error {
		if err != nil {
			return err
		}
		deadline := time.Now().Add(grabConfirmWait)
		for {
			rows, err = c.Grabs(ctx, 25)
			for _, r := range rows {
				if err != nil || r.ID <= last || !strings.EqualFold(r.SourceTitle, release.Title) {
					continue
				}
				// For hybrids follow the ID the client actually chose.
				if len(ids) > 0 && r.DownloadID != "" {
					id := strings.ToLower(r.DownloadID)
					if !slices.Contains(ids, id) {
						continue
					}
					release.InfoHash = id
				}
				return nil
			}
			if !time.Now().Before(deadline) {
				if err == nil {
					return errors.New("no new grab in history yet")
				}
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(grabConfirmPoll):
			}
		}
	}
}

func pushFor(r Release) arr.PushRelease {
	p := arr.PushRelease{
		Title: r.Title, DownloadURL: r.DownloadURL, MagnetURL: r.MagnetURL, InfoURL: r.InfoURL, GUID: r.GUID,
		Protocol: r.Protocol, PublishDate: r.PublishDate, Size: r.Size, Indexer: r.Indexer, InfoHash: r.InfoHash,
	}
	if p.Protocol == "" {
		p.Protocol = "torrent"
	}
	if p.PublishDate.IsZero() {
		p.PublishDate = time.Now().UTC()
	}
	s, l := r.Seeders, r.Leechers
	p.Seeders, p.Leechers = &s, &l
	if p.DownloadURL == "" && p.MagnetURL != "" {
		p.DownloadURL = p.MagnetURL
	}
	return p
}

func approved(ds []arr.PushDecision) (bool, []string) {
	var rej []string
	for _, d := range ds {
		// A release held by a delay profile is not downloading: the user
		// asked for it now.
		if d.Approved || (!d.Rejected && !d.TemporarilyRejected && d.DownloadAllowed) {
			return true, nil
		}
		rej = append(rej, d.Rejections...)
	}
	if len(rej) == 0 {
		rej = []string{"no reason given"}
	}
	return false, rej
}

var prowlarrIDRe = regexp.MustCompile(`/(\d+)/?(?:api)?/?$`)

// pushTarget fills the indexer id and download link of a push for one *arr.
//
// The indexer id maps the Prowlarr indexer to the matching indexer inside
// Sonarr/Radarr (synced indexers point at {prowlarr}/{id}/), so seed ratio
// and priority settings apply to pushed releases.
//
// The download link is Prowlarr's proxy link, built from the address roarr
// used to reach Prowlarr. The *arr may know Prowlarr under another name
// (roarr on a different Docker network, or via localhost), so the link's
// origin is swapped for the one the *arr itself uses for Prowlarr.
func (a *App) pushTarget(ctx context.Context, c *arr.Client, appName string, r Release, p *arr.PushRelease) {
	var arrProwlarr string
	if ixs, err := c.Indexers(ctx); err == nil {
		for _, ix := range ixs {
			base := ix.FieldString("baseUrl")
			m := prowlarrIDRe.FindStringSubmatch(base)
			if m == nil {
				continue
			}
			if r.IndexerID != 0 && m[1] == strconv.Itoa(r.IndexerID) {
				p.IndexerID = ix.ID
				arrProwlarr = base
				break
			}
			if arrProwlarr == "" {
				arrProwlarr = base
			}
		}
	}
	pc := a.C().Prowlarr
	if pc == nil {
		return
	}
	if arrProwlarr == "" {
		if apps, err := pc.Applications(ctx); err == nil {
			for _, ap := range apps {
				if ap.Implementation == appName {
					arrProwlarr = ap.FieldString("prowlarrUrl")
					break
				}
			}
		}
	}
	p.DownloadURL = swapOrigin(p.DownloadURL, pc.Base, arrProwlarr)
}

// swapOrigin replaces link's scheme and host with to's when link points at
// the Prowlarr roarr talks to (from).
func swapOrigin(link, from, to string) string {
	if link == "" || to == "" {
		return link
	}
	lu, err1 := url.Parse(link)
	fu, err2 := url.Parse(from)
	tu, err3 := url.Parse(config.NormalizeURL(to))
	if err1 != nil || err2 != nil || err3 != nil || tu.Host == "" {
		return link
	}
	if !strings.EqualFold(lu.Host, fu.Host) {
		return link
	}
	lu.Scheme, lu.Host = tu.Scheme, tu.Host
	return lu.String()
}

// directAdd fetches the release and adds it to qBittorrent in the *arr's
// category, so the *arr picks it up for import. For packs it starts paused
// so watch-first priorities are in place before the first byte arrives.
func (a *App) directAdd(ctx context.Context, src *arr.Client, catField string, r Release, paused bool) (hash string, hasClient bool, err error) {
	c := a.C()
	if c.QBit == nil {
		return "", false, fmt.Errorf("qbittorrent %w (set QBIT_URL / QBIT_PASSWORD)", ErrNotConfigured)
	}
	category := ""
	dcs, err := src.DownloadClients(ctx)
	if err != nil {
		return "", false, fmt.Errorf("reading the qBittorrent category from %s: %w", src.Service, err)
	}
	for _, d := range dcs {
		if d.Implementation == "QBittorrent" && d.Enable {
			hasClient = true
			category = d.FieldString(catField)
			break
		}
	}
	hash, err = a.addToQBit(ctx, qbit.Add{Category: category, Paused: paused}, r, nil)
	return hash, hasClient, err
}

// Older clients can accept a hybrid without telling us which ID they use.
// A failed preflight also leaves the job needing a category check.
type pendingTorrent struct {
	error
	alternate string
	category  *string
}

func (e pendingTorrent) Unwrap() error { return e.error }
func pendingDetails(err error) (string, *string) {
	var pending pendingTorrent
	errors.As(err, &pending)
	return pending.alternate, pending.category
}

// Only resolution is safe to retry across sources. Once submitted, an
// uncertain response must never cause a second add.
func (r *Release) resolveTorrent(ctx context.Context, add *qbit.Add) ([]string, error) {
	links := []string{r.downloadLink()}
	if r.DownloadURL != "" && r.MagnetURL != "" {
		links = append(links, r.MagnetURL)
	}
	if r.InfoHash != "" {
		links = append(links, r.AlternateLinks...)
	}
	var last error
	for _, link := range links {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if link == "" {
			last = errors.New("this release has no download link")
			continue
		}
		magnet := link
		var body []byte
		if scheme, _, _ := strings.Cut(link, ":"); !strings.EqualFold(scheme, "magnet") {
			var err error
			body, magnet, err = fetchTorrent(ctx, link)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				last = err
				continue
			}
		}
		var ids []string
		if magnet != "" {
			ids = magnetIDs(magnet)
			if len(ids) == 0 {
				last = errors.New("cannot track a magnet without a valid BitTorrent info hash")
				continue
			}
		} else {
			var err error
			ids, err = torrent.IDs(body)
			if err != nil {
				last = fmt.Errorf("the download link did not return a torrent file (%v)", err)
				continue
			}
		}
		if len(r.InfoHash) == 40 && !slices.Contains(ids, strings.ToLower(r.InfoHash)) {
			last = errors.New("download and indexer hashes disagree")
			continue
		}
		add.URL, add.Torrent = magnet, body
		return ids, nil
	}
	return nil, releaseError{last}
}

// addToQBit fetches the release (or uses its magnet) and adds it to
// qBittorrent with add's category, save path and paused state. It returns
// a hash alongside an error when native import or watch-first should keep
// looking for an acknowledged or possibly accepted add.
func (a *App) addToQBit(ctx context.Context, add qbit.Add, r Release, native *NativeJob) (string, error) {
	c := a.C()
	if c.QBit == nil {
		return "", fmt.Errorf("qbittorrent %w (set QBIT_URL / QBIT_PASSWORD)", ErrNotConfigured)
	}
	category, paused := add.Category, add.Paused
	ids, err := r.resolveTorrent(ctx, &add)
	if err != nil {
		return "", err
	}
	slog.Info("adding torrent to qbittorrent", "category", category, "hashes", ids, "paused", paused, "file", len(add.Torrent) > 0)
	// A duplicate can be accepted or recategorized. qBittorrent's
	// second-resolution timestamps cannot establish ownership.
	existing, preflightErr := c.QBit.Torrents(ctx, ids...)
	pending := func(err error) (string, error) {
		p := pendingTorrent{error: err}
		if len(ids) > 1 {
			p.alternate = ids[1]
		}
		if preflightErr != nil && errors.Is(err, qbit.ErrAddUnconfirmed) {
			p.category = &category
		}
		return ids[0], p
	}
	id, err := c.QBit.AddWithID(ctx, add)
	if errors.Is(err, qbit.ErrAddUnconfirmed) {
		// The original deadline may have expired while the client added
		// the torrent. Check the submitted IDs without repeating the POST.
		if len(existing) > 0 {
			return "", err
		}
		check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Second)
		defer cancel()
		ts, _ := c.QBit.Torrents(check, ids...)
		if len(ts) == 0 {
			return pending(err)
		}
		if preflightErr != nil && ts[0].Category != category {
			return "", err
		}
		return strings.ToLower(ts[0].Hash), nil
	}
	if err != nil {
		if rejectedRelease(err) {
			return "", releaseError{err}
		}
		if !errors.Is(err, qbit.ErrRejected) {
			return "", err
		}
		// Already in qBittorrent (an earlier grab): reuse it.
		ts, terr := c.QBit.Torrents(ctx, ids...)
		if terr != nil {
			return "", fmt.Errorf("could not check whether qBittorrent already has this torrent: %w", terr)
		}
		if len(ts) == 0 {
			return "", err
		}
		hash := strings.ToLower(ts[0].Hash)
		if category != "" && ts[0].Category != category {
			if err := c.QBit.SetCategory(ctx, hash, category); err != nil {
				return "", err
			}
		}
		if !paused {
			if err := c.QBit.Start(ctx, hash); err != nil {
				return "", err
			}
		}
		return hash, nil
	}
	if native != nil && preflightErr == nil && len(existing) == 0 {
		native.SeedCategory = category
	}
	// Adding is asynchronous for magnets and links; make sure it landed.
	if id != "" {
		ids = []string{id}
	}
	deadline := time.Now().Add(qbitListWait)
	for {
		ts, err := c.QBit.Torrents(ctx, ids...)
		if err == nil && len(ts) > 0 {
			return strings.ToLower(ts[0].Hash), nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return pending(fmt.Errorf("qBittorrent accepted the torrent but could not list it: %w", err))
			}
			return pending(errors.New("qBittorrent accepted the torrent but it has not appeared in its list yet"))
		}
		select {
		case <-ctx.Done():
			return pending(ctx.Err())
		case <-time.After(qbitListPoll):
		}
	}
}

// How long an add waits for qBittorrent to list the new torrent.
var (
	qbitListWait = 6 * time.Second
	qbitListPoll = 300 * time.Millisecond
)

// magnetIDs reads exact topics only. qBittorrent uses the first 20 bytes
// of a BEP 52 hash for a v2 torrent ID.
func magnetIDs(m string) []string {
	u, err := url.Parse(m)
	if err != nil || u.Scheme != "magnet" {
		return nil
	}
	var v1, v2 string
	for _, xt := range u.Query()["xt"] {
		xt = strings.ToLower(xt)
		if h, ok := strings.CutPrefix(xt, "urn:btih:"); ok {
			switch len(h) {
			case 40:
				if _, err := hex.DecodeString(h); err == nil {
					v1 = h
				}
			case 32:
				if b, err := base32.StdEncoding.DecodeString(strings.ToUpper(h)); err == nil {
					v1 = hex.EncodeToString(b)
				}
			}
		}
		if h, ok := strings.CutPrefix(xt, "urn:btmh:1220"); ok && len(h) == 64 {
			if _, err := hex.DecodeString(h); err == nil {
				v2 = h[:40]
			}
		}
	}
	var ids []string
	if v1 != "" {
		ids = append(ids, v1)
	}
	if v2 != "" {
		ids = append(ids, v2)
	}
	return ids
}

// fetchTorrent downloads a .torrent (through Prowlarr's proxy link). Some
// indexers answer with a redirect to a magnet link instead.
func fetchTorrent(ctx context.Context, link string) ([]byte, string, error) {
	var magnet string
	cl := &http.Client{
		Transport: httpx.Transport,
		Timeout:   30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("too many torrent redirects")
			}
			if req.URL.Scheme == "magnet" {
				magnet = req.URL.String()
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, "", errors.New("invalid torrent download URL")
	}
	req.Header.Set("User-Agent", httpx.UserAgent)
	res, err := cl.Do(req)
	if err != nil {
		return nil, "", httpx.TransportError("fetching torrent", err)
	}
	defer res.Body.Close()
	if loc := res.Header.Get("Location"); strings.HasPrefix(loc, "magnet:") {
		return nil, loc, nil
	}
	if magnet != "" {
		return nil, magnet, nil
	}
	if res.StatusCode >= 300 {
		return nil, "", fmt.Errorf("fetching torrent: HTTP %d", res.StatusCode)
	}
	const maxTorrent = 20 << 20
	b, err := io.ReadAll(io.LimitReader(res.Body, maxTorrent+1))
	if len(b) > maxTorrent {
		return nil, "", errors.New("torrent file exceeds 20 MiB")
	}
	return b, "", err
}
