package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
)

// errSearchBusy: another search holds the title; the tick offers the job
// again.
var errSearchBusy = errors.New("another search for this title is running; roarr tries again shortly")

// replaceLoop replaces jobs that failed because of their release, one at
// a time, so a burst of dead torrents does not start a burst of searches.
func (n *Native) replaceLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-n.bad:
			rctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			switch _, err := n.replaceClaimed(rctx, j, "", false); {
			case errors.Is(err, errSearchBusy):
				slog.Debug("native: replacement waits for a running search", "hash", j.Hash)
			case err != nil:
				slog.Warn("native: could not replace a failed download", "hash", j.Hash, "err", err)
			}
			cancel()
		}
	}
}

// Replace throws a download away and grabs the next best release for what
// it was meant to fill. The release goes on the blocklist, the torrent and
// its data leave qBittorrent, and the planner picks again for the episodes
// (or the movie) that are still missing. Library files the download
// already placed stay unless discard is set: a fake never gets that far,
// but a person who throws a download away wants its files gone too.
// reason is the blocklist reason; empty uses the job's message.
func (n *Native) Replace(ctx context.Context, hash, reason string, discard bool) (AutoResult, error) {
	hash = strings.ToLower(hash)
	n.mu.Lock()
	j := n.jobs[hash]
	if j == nil {
		n.mu.Unlock()
		return AutoResult{}, fmt.Errorf("download %s not found", hash)
	}
	if j.replacing {
		n.mu.Unlock()
		return AutoResult{}, errSearchBusy
	}
	j.replacing = true
	n.mu.Unlock()
	return n.replaceClaimed(ctx, j, reason, discard)
}

// A failed job can be removed and the same hash added again before the
// replacement worker gets to it. Only the original job owns the claim.
func (n *Native) replaceClaimed(ctx context.Context, j *NativeJob, reason string, discard bool) (AutoResult, error) {
	n.mu.Lock()
	hash := j.Hash
	if n.jobs[hash] != j {
		n.mu.Unlock()
		return AutoResult{}, fmt.Errorf("download %s is no longer tracked", hash)
	}
	job := *j
	job.Files = append([]NativeFile(nil), j.Files...)
	n.mu.Unlock()
	defer func() {
		n.mu.Lock()
		j.replacing = false
		n.mu.Unlock()
		// A lookup during replacement omits this job from the queue,
		// even if we end up keeping it.
		if job.Kind == media.TV {
			n.forgetShows()
		}
	}()
	stall := reason == "" && !discard && job.unresolvedStall()
	if reason == "" {
		reason = job.Message
	}
	// Claim the title before anything changes: a search that runs now has
	// skipped these episodes as queued, so the job must stay replaceable
	// (Replacement empty) until a search of its own can run.
	if !n.claimSearch(job.TitleKey) {
		return AutoResult{}, errSearchBusy
	}
	defer n.releaseSearch(job.TitleKey)
	c := n.app.C()
	if c.QBit == nil {
		return AutoResult{}, fmt.Errorf("qbittorrent %w", ErrNotConfigured)
	}
	title, found := n.store.Title(job.TitleKey)
	manual := !discard && !job.Bad && job.Replacement == ""
	var search func() (AutoResult, error)
	var err error
	if manual {
		if !found {
			return AutoResult{}, errors.New("the download's title is no longer tracked")
		}
		search, err = n.app.prepareReplacement(ctx, job, title, manual)
		if err != nil {
			return AutoResult{}, err
		}
		if search == nil {
			return AutoResult{}, errors.New("nothing is missing, so the download was kept")
		}
	}
	if stall {
		// The worker can run long after the poll, even after a restart.
		// A peer may have finished another episode in the meantime.
		ts, err := c.QBit.Torrents(ctx, hash)
		if err != nil {
			return AutoResult{}, err
		}
		resume := false
		if len(ts) > 0 {
			files, err := c.QBit.Files(ctx, hash)
			if err != nil {
				return AutoResult{}, err
			}
			if len(files) == 0 {
				return AutoResult{}, errors.New("cannot check the stalled torrent's files")
			}
			n.syncProgress(&job, files)
			resume = job.hasPendingImport() || ts[0].Progress > job.Progress || !strings.HasPrefix(ts[0].State, "stalledDL")
		}
		n.mu.Lock()
		if n.jobs[hash] != j {
			n.mu.Unlock()
			return AutoResult{}, fmt.Errorf("download %s is no longer tracked", hash)
		}
		if resume {
			j.State, j.Message, j.Bad, j.Files = "downloading", "", false, job.Files
			n.mu.Unlock()
			return AutoResult{}, n.save()
		}
		n.mu.Unlock()
	}
	// Retrying a partial replacement only needs another search. The
	// original torrent was already removed before recording that outcome.
	if job.Replacement == "" {
		if err := c.QBit.Delete(ctx, hash, true); err != nil {
			return AutoResult{}, fmt.Errorf("could not remove the failed torrent: %w", err)
		}
		n.blocklist.Add(Blocked{Release: job.Release, Hash: hash, Indexer: job.Indexer, Kind: job.Kind, TitleKey: job.TitleKey, Title: job.TitleName, Reason: reason})
	}
	if discard {
		var paths []string
		for _, f := range n.store.Files(job.TitleKey) {
			if strings.EqualFold(f.Hash, hash) {
				paths = append(paths, f.Path)
			}
		}
		if len(paths) > 0 {
			if _, err := n.deleteFiles(ctx, title, paths, false, false); err != nil {
				return AutoResult{}, fmt.Errorf("the download is removed, but its library files could not be deleted: %w", err)
			}
		}
	}
	if !manual {
		// A failed release must leave the queue even if lookup fails.
		// Discarded files also have to be gone before checking for gaps.
		search, err = n.app.prepareReplacement(ctx, job, title, manual)
	}
	var res AutoResult
	switch {
	case err != nil:
	case search == nil:
		res.Message = "Nothing is missing."
	default:
		res, err = search()
	}
	var got []string
	unconfirmed := false
	for _, g := range res.Grabs {
		if g.Result.Unconfirmed {
			unconfirmed = true
		} else if g.Result.OK {
			got = append(got, g.Release)
		}
	}
	state, outcome := "failed", ""
	switch {
	case err != nil:
		outcome = "Blocklisted. No replacement: " + err.Error()
	case len(got) > 0 && len(res.Missing) == 0 && !unconfirmed:
		state, outcome = "replaced", "Blocklisted and replaced by "+strings.Join(got, ", ")
	case len(got) > 0:
		outcome = "Blocklisted. Partial replacement by " + strings.Join(got, ", ") + ". " + res.Message
	case search == nil:
		state, outcome = "replaced", "Blocklisted. Nothing is missing any more."
	default:
		outcome = "Blocklisted. " + res.Message
	}
	if r, ok := n.app.Verify.Record(hash); ok && r.Failed() && !discard {
		var failure string
		if state == "failed" && !unconfirmed {
			failure = outcome
		}
		n.app.Verify.update(hash, func(rec *VerifyRecord) {
			rec.Rejected = true
			rec.Regrab = &VerifyRegrab{At: time.Now(), Auto: true, Message: res.Message, Error: failure, Result: &res}
		})
		n.app.Verify.save()
	}
	n.mu.Lock() // not set: this job is retired, and that is what set skips
	j.State, j.Replacement = state, outcome
	n.mu.Unlock()
	n.save()
	slog.Info("native: replacement result", "release", job.Release, "reason", reason, "result", outcome)
	return res, err
}

// Resolve the original selection once, but search only after blocklisting
// the old release. A nil search means every target is on disk or queued.
func (a *App) prepareReplacement(ctx context.Context, j NativeJob, t importer.Title, manual bool) (func() (AutoResult, error), error) {
	if j.Kind == media.Movie {
		if t.TmdbID == 0 {
			return nil, errors.New("the movie has no TMDB id")
		}
		req := AutoRequest{Kind: media.Movie, MovieTmdb: []int{t.TmdbID}}
		movies, err := a.autoMovieTargets(ctx, req)
		if err != nil || len(movies) == 0 {
			return nil, err
		}
		if movies[0].TmdbID != t.TmdbID {
			return nil, errors.New("the download belongs to a different movie")
		}
		return func() (AutoResult, error) { return a.autoMovies(ctx, req, movies) }, nil
	}
	wanted := j.Wanted
	if len(wanted) == 0 {
		for _, f := range j.Files {
			for _, e := range f.Placement.Episodes {
				wanted = append(wanted, [2]int{f.Placement.Season, e})
			}
		}
	}
	id := j.ArrID
	native := a.nativeLib(media.TV)
	if native {
		id = NativeID(t)
	} else if len(wanted) > 0 {
		// Sonarr may not have rescanned the episodes already imported here.
		wanted = a.Native.missingEpisodes(t, wanted)
		if len(wanted) == 0 {
			return nil, nil
		}
	}
	want := map[[2]int]bool{}
	for _, w := range wanted {
		want[w] = true
	}
	if len(want) == 0 || id == 0 && t.TvdbID == 0 && t.TMDB() == 0 {
		return nil, errors.New("roarr does not know which episodes the download was for")
	}
	var d *SeriesDetail
	var err error
	if id != 0 {
		d, err = a.Series(ctx, id, true)
	} else {
		// The preview cache can still show this download as queued.
		a.Native.forgetShows()
		d, err = a.SeriesByTvdb(ctx, t.TvdbID, t.TMDB())
	}
	if err != nil {
		return nil, err
	}
	if d.queueErr != nil {
		return nil, errQueueUnknown
	}
	if t.TvdbID != 0 && d.TvdbID != 0 && t.TvdbID != d.TvdbID || t.TMDB() != 0 && d.TmdbID != 0 && t.TMDB() != d.TmdbID {
		return nil, errors.New("the download belongs to a different show")
	}
	var ids []int
	byID := map[int][2]int{}
	requested := len(want)
	for _, s := range d.Seasons {
		for _, e := range s.Episodes {
			pair := [2]int{e.Season, e.Number}
			if !want[pair] {
				continue
			}
			delete(want, pair)
			if !e.HasFile && !e.Queued {
				ids = append(ids, e.ID)
				byID[e.ID] = pair
			}
		}
	}
	if len(want) == requested || manual && len(want) != 0 {
		return nil, errors.New("the requested episodes could not be found")
	}
	if len(ids) == 0 && len(want) == 0 {
		return nil, nil
	}
	return func() (AutoResult, error) {
		var res AutoResult
		if len(ids) > 0 {
			var err error
			res, err = a.autoEpisodes(ctx, AutoRequest{Kind: media.TV}, d, ids)
			if err != nil {
				return res, err
			}
		}
		var missing [][2]int
		for _, id := range res.Missing {
			missing = append(missing, byID[id])
		}
		// An automatic replacement can still grab the known episodes
		// when the new metadata no longer lists the entire assignment.
		for pair := range want {
			id := SyntheticID(pair[0], pair[1])
			if native {
				id = importer.EpisodeID(pair[0], pair[1])
			}
			res.Missing = append(res.Missing, id)
			missing = append(missing, pair)
		}
		if len(missing) > 0 {
			res.Message = strings.TrimSpace(res.Message + " Still missing " + episodeList(missing) + ".")
		}
		return res, nil
	}, nil
}
