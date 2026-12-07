package app

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/release"
	"github.com/noxaur/roarr/internal/search"
	"github.com/noxaur/roarr/internal/slskd"
)

// Soulseek is where music the torrent sites lack is: small and foreign
// artists, rare releases. roarr asks slskd beside Prowlarr, for the kinds
// it keeps itself, and treats each peer's album folder as a release.

// soulseekIndexer is the indexer id search events give Soulseek.
const soulseekIndexer = -1

// soulseekWait is how long a Soulseek search collects answers. Most come
// in the first second; the rest are slow peers.
var soulseekWait = 8 * time.Second

// SoulseekSource is what a Soulseek release downloads: a peer's folder.
type SoulseekSource struct {
	User  string       `json:"user"`
	Dir   string       `json:"dir"` // the peer's path, with backslashes
	Files []slskd.File `json:"files"`
}

// key names the job that downloads it. It is not a 40-character
// info-hash, so nothing asks qBittorrent about it.
func (s SoulseekSource) key() string {
	h := sha1.Sum([]byte(s.User + "\x00" + s.Dir))
	return "slsk-" + hex.EncodeToString(h[:8])
}

// rel is a file's path in the release, below the folder above the
// album's ("Album/CD1/01.flac"), as planning and the library want it.
func (s SoulseekSource) rel(f slskd.File) string {
	below := strings.TrimPrefix(f.Filename, s.Dir+`\`)
	return winBase(s.Dir) + "/" + strings.ReplaceAll(below, `\`, "/")
}

// saved is where slskd puts a file, below its download folder: in a
// folder named after the peer's folder that held it ("CD1/01.flac").
func (s SoulseekSource) saved(f slskd.File) string {
	return winBase(winDir(f.Filename)) + "/" + winBase(f.Filename)
}

// clashes reports whether s and o would save a file at the same place.
func (s SoulseekSource) clashes(o SoulseekSource) bool {
	for _, f := range s.Files {
		for _, g := range o.Files {
			if s.saved(f) == o.saved(g) {
				return true
			}
		}
	}
	return false
}

var (
	audioExts   = []string{".flac", ".mp3", ".m4a", ".m4b", ".aac", ".ogg", ".opus", ".wav", ".alac", ".ape", ".wv", ".aiff"}
	discDirRe   = regexp.MustCompile(`(?i)^(cd|dis[ck])\s*\d+$`)
	leadDateRe  = regexp.MustCompile(`^\s*[\[(]?(19|20)\d\d([.\-/]\d\d){0,2}[\])]?\s*(-\s*)?`)
	soulseekSep = regexp.MustCompile(`^\s*[-–—:]\s*`)
)

// soulseekHit is one release found on Soulseek.
type soulseekHit struct {
	result arr.SearchResult
	src    SoulseekSource
}

// soulseekReleases turns peers' answers into releases: one per folder that
// holds audio, with its disc folders. creator names the artist or author
// searched for, which the name of a release starts with when the folder
// path has it, so the usual "Artist - Album" matching applies.
func soulseekReleases(rs []slskd.Response, creator string) []soulseekHit {
	var out []soulseekHit
	for _, r := range rs {
		byDir := map[string][]slskd.File{}
		var dirs []string
		for _, f := range r.Files {
			if f.IsLocked || !safeName(winBase(f.Filename)) || !safeName(winBase(winDir(f.Filename))) {
				continue // slskd saves by these names: nothing may leave its folder
			}
			dir := winDir(f.Filename)
			if discDirRe.MatchString(winBase(dir)) {
				dir = winDir(dir)
			}
			if _, ok := byDir[dir]; !ok {
				dirs = append(dirs, dir)
			}
			byDir[dir] = append(byDir[dir], f)
		}
		for _, dir := range dirs {
			files := byDir[dir]
			if !safeName(winBase(dir)) {
				continue
			}
			title, ok := soulseekTitle(dir, files, creator)
			if !ok {
				continue
			}
			var size int64
			for _, f := range files {
				size += f.Size
			}
			seeders := 1 // a peer that answers can upload, after its queue
			if r.HasFreeUploadSlot {
				seeders = 2 + int(min(r.UploadSpeed/(256<<10), 100))
			}
			src := SoulseekSource{User: r.Username, Dir: dir, Files: files}
			out = append(out, soulseekHit{src: src, result: arr.SearchResult{
				GUID: "slsk:" + r.Username + ":" + dir, Title: title, Size: size, Indexer: "Soulseek", IndexerID: soulseekIndexer,
				Protocol: "soulseek", Seeders: &seeders,
			}})
		}
	}
	return out
}

// soulseekTitle names a folder of files as a release: "Creator - Album
// [FORMAT]" followed by the folder's own tags. Folders hold their album in
// many ways ("2021 - ingredients", "[2022.03.30] chilldspot - around dusk
// [CD]"), so the creator and dates are taken off the folder's name first.
// A folder with no audio is no release.
func soulseekTitle(dir string, files []slskd.File, creator string) (string, bool) {
	count := map[string]int{}
	bitrate, depth := 0, 0
	for _, f := range files {
		ext := strings.ToLower(path.Ext(winBase(f.Filename)))
		if !slices.Contains(audioExts, ext) {
			continue
		}
		count[ext]++
		if bitrate == 0 || f.BitRate > 0 && f.BitRate < bitrate {
			bitrate = f.BitRate
		}
		depth = max(depth, f.BitDepth)
	}
	if len(count) == 0 {
		return "", false
	}
	ext := ""
	for e, n := range count {
		if ext == "" || n > count[ext] || n == count[ext] && e < ext {
			ext = e
		}
	}
	tag := strings.ToUpper(strings.TrimPrefix(ext, "."))
	switch {
	case ext == ".m4a":
		tag = "AAC"
	case depth > 16:
		tag += " 24bit"
	case ext == ".mp3" && bitrate >= 315:
		tag += " 320"
	case ext == ".mp3" && bitrate >= 220:
		tag += " V0"
	}
	album := winBase(dir)
	full := release.Normalize(strings.ReplaceAll(dir, `\`, " "))
	if c := release.Normalize(creator); c != "" && !strings.Contains(" "+full+" ", " "+c+" ") {
		// The folder does not name the creator: name the release after the
		// folder above, which then fails the creator check honestly.
		creator = winBase(winDir(dir))
	}
	for range 2 {
		album = leadDateRe.ReplaceAllString(album, "")
		if strings.HasPrefix(release.Normalize(album), release.Normalize(creator)+" ") {
			album = soulseekSep.ReplaceAllString(album[min(len(creator), len(album)):], "")
		}
	}
	if i := strings.IndexAny(album, "([{"); i > 0 {
		album = strings.TrimSpace(album[:i]) + " [" + tag + "] " + album[i:]
	} else {
		album = strings.TrimSpace(album) + " [" + tag + "]"
	}
	return creator + " - " + album, true
}

// winDir and winBase split a peer's path, which uses backslashes.
func winDir(p string) string {
	if i := strings.LastIndex(p, `\`); i >= 0 {
		return p[:i]
	}
	return ""
}

func winBase(p string) string { return p[strings.LastIndex(p, `\`)+1:] }

// safeName reports whether a peer's file or folder name is a plain name.
func safeName(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\\x00")
}

// soulseekCache keeps the answers to a search for as long as indexer
// results are kept, so opening a page again shows them at once.
type soulseekCache struct {
	mu sync.Mutex
	m  map[string]soulseekAnswers
}

type soulseekAnswers struct {
	rs []slskd.Response
	at time.Time
}

// searchSoulseek runs the queries on Soulseek and emits each one's
// releases in one batch when it ends.
func (a *App) searchSoulseek(ctx context.Context, c *slskd.Client, queries []string, creator string, ttl time.Duration,
	annotate func(arr.SearchResult, *SoulseekSource) (Release, bool), send func(SearchEvent)) {
	var wg sync.WaitGroup
	for _, q := range queries {
		wg.Add(1)
		go func(q string) {
			defer wg.Done()
			start := time.Now()
			rs, cached, err := a.soulseekQuery(ctx, c, q, ttl)
			var out []Release
			for _, h := range soulseekReleases(rs, creator) {
				if rel, changed := annotate(h.result, &h.src); changed {
					out = append(out, rel)
				}
			}
			b := search.Batch{IndexerID: soulseekIndexer, Indexer: "Soulseek", Label: q, MS: int(time.Since(start).Milliseconds()), Cached: cached}
			if err != nil {
				b.Error = err.Error()
			}
			send(SearchEvent{Type: "batch", Batch: &b, Releases: out})
		}(q)
	}
	wg.Wait()
}

// soulseekSettle is how long no new peer may answer before a search is
// stopped: almost every answer comes in the first two seconds, while a
// search runs for soulseekWait, and slskd lists answers only once a search
// ends.
const soulseekSettle = 1500 * time.Millisecond

// soulseekQuery returns the answers to q, from the cache when fresh, else
// from a new search, stopped once answers stop coming.
func (a *App) soulseekQuery(ctx context.Context, c *slskd.Client, q string, ttl time.Duration) ([]slskd.Response, bool, error) {
	key := strings.ToLower(q)
	a.slsk.mu.Lock()
	if hit, ok := a.slsk.m[key]; ok && time.Since(hit.at) < ttl {
		a.slsk.mu.Unlock()
		return hit.rs, true, nil
	}
	a.slsk.mu.Unlock()
	id := newUUID()
	if err := c.Search(ctx, id, q, soulseekWait); err != nil {
		return nil, false, err
	}
	// The search goes on in slskd if roarr stops listening; drop it after.
	defer func() {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = c.DeleteSearch(dctx, id)
	}()
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	deadline := time.Now().Add(soulseekWait + 5*time.Second)
	last, lastAt, stopped := 0, time.Now(), false
	for {
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-tick.C:
		}
		st, err := c.State(ctx, id)
		if err != nil {
			return nil, false, err
		}
		if st.ResponseCount != last {
			last, lastAt = st.ResponseCount, time.Now()
		}
		if st.IsComplete {
			rs, err := c.Responses(ctx, id)
			if err != nil {
				return nil, false, err
			}
			// slskd may say complete before it has written the answers.
			if len(rs) >= st.ResponseCount || time.Now().After(deadline) {
				a.cacheSoulseek(key, rs, ttl)
				return rs, false, nil
			}
			continue
		}
		if time.Now().After(deadline) {
			return nil, false, fmt.Errorf("slskd did not finish the search for %q", q)
		}
		if !stopped && (last > 0 && time.Since(lastAt) > soulseekSettle || last >= 200) {
			stopped = c.Stop(ctx, id) == nil
		}
	}
}

func (a *App) cacheSoulseek(key string, rs []slskd.Response, ttl time.Duration) {
	a.slsk.mu.Lock()
	defer a.slsk.mu.Unlock()
	if a.slsk.m == nil {
		a.slsk.m = map[string]soulseekAnswers{}
	}
	for k, v := range a.slsk.m {
		if time.Since(v.at) >= ttl {
			delete(a.slsk.m, k)
		}
	}
	a.slsk.m[key] = soulseekAnswers{rs: rs, at: time.Now()}
}

// soulseekQueries are the Soulseek searches for a target: the creator, and
// each album asked for with it (Soulseek finds files whose path has every
// word). None when roarr does not keep the kind itself.
func (a *App) soulseekQueries(t Target, req search.Request, own bool) []string {
	if !own || !t.Kind.ByCreator() || a.C().Slskd == nil || t.Artist == nil {
		return nil
	}
	qs := []string{req.Title}
	for _, al := range req.Albums {
		qs = append(qs, req.Title+" "+al)
	}
	return qs
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// soulseekState reads a Soulseek job's transfers from slskd as a torrent
// and its files, so planning and import treat it as any download. A file
// lands in slskd's download folder, in a folder named after the peer's
// folder that held it. A track that fails (the peer went away or refused)
// fails the release, so roarr gets another; so does a peer that sends
// nothing for stallAfter, queued or not.
func (n *Native) soulseekState(ctx context.Context, c *Clients, j *NativeJob) (t qbit.Torrent, files []qbit.File, ok, changed bool) {
	if c.Slskd == nil {
		n.set(j, func() { j.Message = "slskd is not connected" })
		return t, nil, false, false
	}
	src := j.Soulseek
	dir, err := c.Slskd.DownloadDir(ctx)
	if err != nil {
		n.set(j, func() {
			j.Message = "reading slskd's download folder (its API key needs the administrator role): " + err.Error()
		})
		return t, nil, false, false
	}
	ts, err := c.Slskd.Downloads(ctx, src.User)
	if err != nil {
		n.set(j, func() { j.Message = err.Error() })
		return t, nil, false, false
	}
	byName := map[string]slskd.Transfer{}
	for _, tr := range ts {
		byName[tr.Filename] = tr
	}
	var got, size int64
	var speed float64
	failed, missing, queued := "", 0, 0
	var owned []string
	pm := pathMap("QBIT_PATH_MAP", n.app.Settings.Get().Import.PathMap)
	for i, f := range src.Files {
		qf := qbit.File{Index: i, Name: src.rel(f), Size: f.Size, Priority: qbit.PrioNormal}
		size += f.Size
		tr, ok := byName[f.Filename]
		ended, good := tr.Done()
		audio := slices.Contains(audioExts, strings.ToLower(path.Ext(f.Filename)))
		switch {
		case !ok:
			missing++
		case good:
			qf.Progress = 1
			got += f.Size
			// slskd renames a file whose name is taken; the one at the
			// name would then be another download's.
			if st, err := os.Stat(pm.Map(dir + "/" + src.saved(f))); err == nil && st.Size() != f.Size {
				failed = winBase(f.Filename) + ": another file of that name is in slskd's download folder"
			} else if err == nil {
				owned = append(owned, src.saved(f)) // the file at the name is this download's
			}
		case ended && !audio:
			qf.Progress, qf.Priority = 1, qbit.PrioSkip // a cover or a log: the album does without it (skipRefused)
		case ended:
			failed = winBase(f.Filename) + ": " + tr.State
		default:
			got += tr.BytesTransferred
			if f.Size > 0 {
				qf.Progress = float64(tr.BytesTransferred) / float64(f.Size)
			}
			speed += tr.AverageSpeed
			if strings.HasPrefix(tr.State, "Queued") {
				queued++
			}
		}
		files = append(files, qf)
	}
	progress := 1.0
	if size > 0 {
		progress = float64(got) / float64(size)
	}
	state := "downloading"
	switch {
	case progress >= 1:
		state = "done"
	case queued == len(src.Files)-missing && got == 0:
		state = "queued by " + src.User
	}
	t = qbit.Torrent{Hash: j.Hash, Name: j.Release, SavePath: dir, State: state, Progress: progress, Size: size, DLSpeed: int64(speed)}
	n.set(j, func() {
		if progress > j.Progress || j.ProgressAt.IsZero() {
			j.ProgressAt = time.Now()
		}
		j.Seen, j.QState, j.Progress, j.Speed, j.Size = true, state, progress, t.DLSpeed, size
		for _, o := range owned {
			if !slices.Contains(j.Owned, o) {
				j.Owned = append(j.Owned, o)
			}
		}
	})
	switch {
	case failed != "":
		return t, nil, false, n.failRelease(j, "Soulseek: "+failed)
	case missing > 0:
		return t, nil, false, n.fail(j, fmt.Sprintf("%d file(s) were removed from slskd before they were imported", missing))
	case progress < 1 && n.since(j.ProgressAt) > stallAfter:
		return t, nil, false, n.failRelease(j, fmt.Sprintf("%s sent nothing for %s", src.User, stallAfter))
	}
	return t, files, true, false
}

// dropDownload stops a job's download: its torrent, with the data, or its
// Soulseek transfers.
func (n *Native) dropDownload(ctx context.Context, hash string) error {
	c := n.app.C()
	n.mu.Lock()
	var src *SoulseekSource
	var owned []string
	if j, ok := n.jobs[strings.ToLower(hash)]; ok {
		src, owned = j.Soulseek, append([]string(nil), j.Owned...)
	}
	n.mu.Unlock()
	if src == nil {
		if c.QBit == nil || strings.HasPrefix(hash, "slsk-") {
			return nil
		}
		return c.QBit.Delete(ctx, hash, true)
	}
	if c.Slskd == nil {
		return nil
	}
	ts, err := c.Slskd.Downloads(ctx, src.User)
	if err != nil {
		return err
	}
	for _, t := range ts {
		if ended, _ := t.Done(); !ended && slices.ContainsFunc(src.Files, func(f slskd.File) bool { return f.Filename == t.Filename }) {
			if err := c.Slskd.Cancel(ctx, src.User, t.ID); err != nil {
				return err
			}
		}
	}
	n.removeSoulseekFiles(owned)
	return nil
}

// resolveFor finds a file of a job on roarr's side. A Soulseek file's place
// in the release and its place on disk differ (see SoulseekSource.saved).
func (n *Native) resolveFor(j *NativeJob, t qbit.Torrent, rel string) string {
	if src := j.Soulseek; src != nil {
		for _, f := range src.Files {
			if src.rel(f) == rel {
				return n.resolve(t, src.saved(f))
			}
		}
	}
	return n.resolve(t, rel)
}

// soulseekClash names the active Soulseek job that saves a file where src
// would: slskd would rename one, and either job could import the other's.
func (n *Native) soulseekClash(src SoulseekSource) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, j := range n.jobs {
		if j.Soulseek != nil && !j.final() && j.Soulseek.key() != src.key() && j.Soulseek.clashes(src) {
			return j.Release
		}
	}
	return ""
}

// removeSoulseekFiles deletes the files a Soulseek job downloaded (owned:
// the ones seen to be its own at their names): the library has its own
// links or copies, and a file left at its name would make slskd rename
// the next download of a folder with the same name.
func (n *Native) removeSoulseekFiles(owned []string) {
	c := n.app.C()
	if c.Slskd == nil || len(owned) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dir, err := c.Slskd.DownloadDir(ctx)
	if err != nil {
		return
	}
	pm := pathMap("QBIT_PATH_MAP", n.app.Settings.Get().Import.PathMap)
	root := filepath.Clean(pm.Map(dir))
	folders := map[string]bool{}
	for _, rel := range owned {
		p := filepath.Clean(pm.Map(dir + "/" + rel))
		if !strings.HasPrefix(p, root+string(filepath.Separator)) {
			continue
		}
		if err := os.Remove(p); err == nil {
			folders[filepath.Dir(p)] = true
		}
	}
	for d := range folders {
		if d != root {
			_ = os.Remove(d) // only when empty
		}
	}
}

// skipRefused leaves out the planned files a peer refused that the album
// does without (covers, logs), so none is imported from a stale file.
func (n *Native) skipRefused(j *NativeJob, files []qbit.File) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for k := range j.Files {
		f := &j.Files[k]
		if f.Index >= 0 && f.Index < len(files) && files[f.Index].Priority == qbit.PrioSkip && !f.Imported && !f.Skipped {
			f.Skipped, f.Note = true, "the peer did not send it"
		}
	}
}
