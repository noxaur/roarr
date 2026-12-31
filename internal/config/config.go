// Package config loads roarr's settings. Environment variables (set in
// docker-compose) always win; anything not set there can be edited in the UI
// and is persisted to $ROARR_DATA/settings.json.
package config

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/noxaur/roarr/internal/release"
)

// Service is a URL + credential pair.
type Service struct {
	URL      string `json:"url"`
	APIKey   string `json:"apiKey,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

// Behaviour holds workflow switches.
type Behaviour struct {
	// WatchFirst downloads packs episode-by-episode in order and imports
	// each episode the moment it completes (qBittorrent only).
	WatchFirst bool `json:"watchFirst"`
	// Prefetch starts searching as soon as a title page opens.
	Prefetch bool `json:"prefetch"`
	// IndexerTimeout is the hard per-query budget, in seconds.
	IndexerTimeout int `json:"indexerTimeout"`
	// CacheMinutes is how long indexer answers are reused.
	CacheMinutes int `json:"cacheMinutes"`
	// SeerrAutoFetch grabs approved Seerr requests automatically.
	SeerrAutoFetch bool `json:"seerrAutoFetch"`
}

// Transcode controls the automatic conversion of imported files.
type Transcode struct {
	// Enabled turns the converter on. Off by default.
	Enabled bool `json:"enabled"`
	// Mode selects software AV1 or limits automatic hardware selection to
	// formats the household can play.
	Mode string `json:"mode"`
	// Concurrency is how many files are converted at once.
	Concurrency int `json:"concurrency"`
	// Nice is the CPU niceness (0-19) of ffmpeg.
	Nice int `json:"nice"`
	// CRF overrides the per-resolution default (0 = automatic).
	CRF int `json:"crf"`
	// Preset is the encoder speed preset (1-13, with 0 selecting the default).
	Preset int `json:"preset"`
	// FilmGrain is the SVT-AV1 film-grain synthesis level (0 = off, 1-50).
	FilmGrain int `json:"filmGrain"`
	// MinSavings is the least size reduction, in percent, worth keeping.
	MinSavings int `json:"minSavings"`
	// PathMap rewrites *arr file paths to paths roarr can read:
	// "/tv=/media/tv,/movies=/media/movies".
	PathMap string `json:"pathMap,omitempty"`
	// Schedule limits conversion to these weekly windows. Empty means any
	// time.
	Schedule []Window `json:"schedule,omitempty"`
}

// Window is a weekly span of local time.
type Window struct {
	// Days the window starts on, 0 = Sunday to 6 = Saturday. Empty means
	// every day.
	Days []int `json:"days,omitempty"`
	// From and To are "HH:MM". A To at or before From ends the next day;
	// "24:00" is the end of the day.
	From string `json:"from"`
	To   string `json:"to"`
}

// ParseClock reads "HH:MM" as minutes after midnight. "24:00" is allowed.
func ParseClock(s string) (int, bool) {
	h, m, ok := strings.Cut(strings.TrimSpace(s), ":")
	if !ok || len(m) != 2 || len(h) > 2 {
		return 0, false
	}
	hh, err1 := strconv.ParseUint(h, 10, 8)
	mm, err2 := strconv.ParseUint(m, 10, 8)
	if err1 != nil || err2 != nil || mm > 59 || hh > 24 || (hh == 24 && mm != 0) {
		return 0, false
	}
	return int(hh*60 + mm), true
}

// Import decides who downloads and imports grabs.
type Import struct {
	// Mode is "arr" (Sonarr/Radarr import, the default) or "native" (roarr
	// sends torrents to qBittorrent and imports finished files itself).
	Mode string `json:"mode,omitempty"`
	// TVRoot and MovieRoot are the library folders, as roarr sees them.
	TVRoot    string `json:"tvRoot,omitempty"`
	MovieRoot string `json:"movieRoot,omitempty"`
	// Transfer is hardlink (default; copies when linking is impossible),
	// copy or move.
	Transfer string `json:"transfer,omitempty"`
	// PathMap rewrites qBittorrent's paths to roarr's:
	// "/downloads=/data/downloads,..." (longest prefix wins).
	PathMap string `json:"pathMap,omitempty"`
	// Category and SavePath are used for torrents roarr adds in native mode.
	Category string `json:"category,omitempty"`
	SavePath string `json:"savePath,omitempty"`
	// MissingSearchHours is how often roarr searches for monitored episodes
	// and movies that aired but are not on disk (native library only).
	// 0 turns the search off; the default is 24. New episodes are searched
	// on their own schedule as they air (see app.Native.airLoop).
	MissingSearchHours int `json:"missingSearchHours"`
	// RSSMinutes is how often roarr reads every indexer's feed of new
	// releases and gets those that a monitored title misses (native
	// library only). 0 turns RSS sync off; the default is 15.
	RSSMinutes int `json:"rssMinutes"`
	// Standalone means roarr runs the library on its own: in native mode,
	// Sonarr and Radarr are not used at all, even when configured or
	// known to Prowlarr. Taking over their library sets it.
	Standalone bool `json:"standalone,omitempty"`
}

// Services lists every upstream connection, so code that handles their
// URLs and secrets cannot miss one.
func (s *Settings) Services() []*Service {
	return []*Service{&s.Sonarr, &s.Radarr, &s.Prowlarr, &s.Seerr, &s.Jellyfin, &s.QBit}
}

// Native reports whether roarr imports by itself.
func (i Import) Native() bool { return i.Mode == "native" }

// OwnsLibrary reports whether roarr runs the library without Sonarr and
// Radarr.
func (i Import) OwnsLibrary() bool { return i.Native() && i.Standalone }

// Settings is the full configuration.
type Settings struct {
	Sonarr   Service `json:"sonarr"`
	Radarr   Service `json:"radarr"`
	Prowlarr Service `json:"prowlarr"`
	Seerr    Service `json:"seerr"`
	Jellyfin Service `json:"jellyfin"`
	QBit     Service `json:"qbittorrent"`

	// Auth: "none", "password", or "jellyfin".
	AuthMode          string `json:"authMode"`
	AuthPassword      string `json:"authPassword,omitempty"`
	JellyfinAdminOnly bool   `json:"jellyfinAdminOnly"`
	// TrustedProxies lists the reverse proxies (IPs or CIDRs, comma
	// separated) whose X-Forwarded-For roarr believes for login throttling.
	TrustedProxies string `json:"trustedProxies,omitempty"`

	Prefs     release.Prefs `json:"prefs"`
	Behaviour Behaviour     `json:"behaviour"`
	Transcode Transcode     `json:"transcode"`
	Verify    Verify        `json:"verify"`
	Import    Import        `json:"import"`
}

// Verify controls the checks roarr runs on finished downloads.
type Verify struct {
	// Enabled turns the checks on or off; unset means on when ffprobe is
	// installed.
	Enabled *bool `json:"enabled,omitempty"`
	// PathMap rewrites download-client paths to paths roarr can read,
	// "client=roarr" pairs separated by commas:
	// "/downloads=/data/downloads,D:\\Torrents=/torrents".
	PathMap string `json:"pathMap,omitempty"`
}

// Defaults returns the out-of-the-box settings.
func Defaults() Settings {
	return Settings{
		JellyfinAdminOnly: true,
		Prefs:             release.DefaultPrefs(),
		Behaviour: Behaviour{
			WatchFirst:     true,
			Prefetch:       true,
			IndexerTimeout: 30,
			CacheMinutes:   20,
		},
		Transcode: Transcode{Mode: "software", Concurrency: 1, Nice: 10, Preset: 8, MinSavings: 15},
		Import:    Import{MissingSearchHours: 24, RSSMinutes: 15},
	}
}

type envSetting struct {
	key     string
	set     func(*Settings, string)
	restore func(dst, src *Settings)
}

func bind[T any](key string, field func(*Settings) *T, parse func(string) T) envSetting {
	return envSetting{
		key:     key,
		set:     func(s *Settings, v string) { *field(s) = parse(v) },
		restore: func(dst, src *Settings) { *field(dst) = *field(src) },
	}
}

func text(v string) string { return v }

var envSpec = []envSetting{
	bind("SONARR_URL", func(s *Settings) *string { return &s.Sonarr.URL }, text),
	bind("SONARR_API_KEY", func(s *Settings) *string { return &s.Sonarr.APIKey }, text),
	bind("RADARR_URL", func(s *Settings) *string { return &s.Radarr.URL }, text),
	bind("RADARR_API_KEY", func(s *Settings) *string { return &s.Radarr.APIKey }, text),
	bind("PROWLARR_URL", func(s *Settings) *string { return &s.Prowlarr.URL }, text),
	bind("PROWLARR_API_KEY", func(s *Settings) *string { return &s.Prowlarr.APIKey }, text),
	bind("SEERR_URL", func(s *Settings) *string { return &s.Seerr.URL }, text),
	bind("SEERR_API_KEY", func(s *Settings) *string { return &s.Seerr.APIKey }, text),
	bind("JELLYFIN_URL", func(s *Settings) *string { return &s.Jellyfin.URL }, text),
	bind("JELLYFIN_API_KEY", func(s *Settings) *string { return &s.Jellyfin.APIKey }, text),
	bind("QBIT_URL", func(s *Settings) *string { return &s.QBit.URL }, text),
	bind("QBIT_USERNAME", func(s *Settings) *string { return &s.QBit.Username }, text),
	bind("QBIT_PASSWORD", func(s *Settings) *string { return &s.QBit.Password }, text),
	bind("AUTH_MODE", func(s *Settings) *string { return &s.AuthMode }, strings.ToLower),
	bind("AUTH_PASSWORD", func(s *Settings) *string { return &s.AuthPassword }, text),
	bind("TRUSTED_PROXIES", func(s *Settings) *string { return &s.TrustedProxies }, text),
	bind("JELLYFIN_ADMIN_ONLY", func(s *Settings) *bool { return &s.JellyfinAdminOnly }, truthy),
	bind("WATCH_FIRST", func(s *Settings) *bool { return &s.Behaviour.WatchFirst }, truthy),
	bind("PREFETCH", func(s *Settings) *bool { return &s.Behaviour.Prefetch }, truthy),
	bind("INDEXER_TIMEOUT", func(s *Settings) *int { return &s.Behaviour.IndexerTimeout }, nonNegative(30)),
	bind("CACHE_MINUTES", func(s *Settings) *int { return &s.Behaviour.CacheMinutes }, nonNegative(20)),
	bind("SEERR_AUTO_FETCH", func(s *Settings) *bool { return &s.Behaviour.SeerrAutoFetch }, truthy),
	bind("TRANSCODE", func(s *Settings) *bool { return &s.Transcode.Enabled }, truthy),
	bind("TRANSCODE_MODE", func(s *Settings) *string { return &s.Transcode.Mode }, strings.ToLower),
	bind("TRANSCODE_CONCURRENCY", func(s *Settings) *int { return &s.Transcode.Concurrency }, nonNegative(1)),
	bind("TRANSCODE_NICE", func(s *Settings) *int { return &s.Transcode.Nice }, nonNegative(10)),
	bind("TRANSCODE_CRF", func(s *Settings) *int { return &s.Transcode.CRF }, nonNegative(0)),
	bind("TRANSCODE_PRESET", func(s *Settings) *int { return &s.Transcode.Preset }, nonNegative(8)),
	bind("TRANSCODE_FILM_GRAIN", func(s *Settings) *int { return &s.Transcode.FilmGrain }, nonNegative(0)),
	bind("TRANSCODE_MIN_SAVINGS", func(s *Settings) *int { return &s.Transcode.MinSavings }, nonNegative(15)),
	bind("TRANSCODE_PATH_MAP", func(s *Settings) *string { return &s.Transcode.PathMap }, text),
	bind("VERIFY_MEDIA", func(s *Settings) **bool { return &s.Verify.Enabled }, func(v string) *bool {
		if strings.EqualFold(v, "auto") {
			return nil
		}
		on := truthy(v)
		return &on
	}),
	bind("VERIFY_PATH_MAP", func(s *Settings) *string { return &s.Verify.PathMap }, text),
	bind("IMPORT_MODE", func(s *Settings) *string { return &s.Import.Mode }, strings.ToLower),
	bind("TV_ROOT", func(s *Settings) *string { return &s.Import.TVRoot }, text),
	bind("MOVIES_ROOT", func(s *Settings) *string { return &s.Import.MovieRoot }, text),
	bind("IMPORT_TRANSFER", func(s *Settings) *string { return &s.Import.Transfer }, strings.ToLower),
	bind("QBIT_PATH_MAP", func(s *Settings) *string { return &s.Import.PathMap }, text),
	bind("QBIT_CATEGORY", func(s *Settings) *string { return &s.Import.Category }, text),
	bind("QBIT_SAVE_PATH", func(s *Settings) *string { return &s.Import.SavePath }, text),
	bind("MISSING_SEARCH_HOURS", func(s *Settings) *int { return &s.Import.MissingSearchHours }, nonNegative(0)),
	bind("RSS_SYNC_MINUTES", func(s *Settings) *int { return &s.Import.RSSMinutes }, nonNegative(0)),
	bind("IMPORT_STANDALONE", func(s *Settings) *bool { return &s.Import.Standalone }, truthy),
}

func truthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func nonNegative(def int) func(string) int {
	return func(v string) int {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 0 {
			return def
		}
		return n
	}
}

// Store holds settings and persists UI edits.
type Store struct {
	path    string
	writeMu sync.Mutex
	mu      sync.RWMutex
	file    Settings // what the UI saved
	cur     Settings // file overlaid with env
	locked  map[string]bool
	subs    []func(Settings)
}

// Open loads settings from dir/settings.json and the environment.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dir, "settings.json"), file: Defaults()}
	b, err := os.ReadFile(s.path)
	switch {
	case err == nil:
		if err := json.Unmarshal(b, &s.file); err != nil {
			return nil, errors.New("settings.json is not valid JSON: " + err.Error())
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	s.cur, s.locked = effective(s.file)
	return s, nil
}

func effective(cur Settings) (Settings, map[string]bool) {
	locked := map[string]bool{}
	for _, e := range envSpec {
		if v := strings.TrimSpace(os.Getenv(e.key)); v != "" {
			e.set(&cur, v)
			locked[e.key] = true
		}
	}
	for _, svc := range cur.Services() {
		svc.URL = NormalizeURL(svc.URL)
	}
	if cur.AuthMode == "" {
		switch {
		case cur.AuthPassword != "":
			cur.AuthMode = "password"
		case cur.Jellyfin.URL != "":
			cur.AuthMode = "jellyfin"
		default:
			cur.AuthMode = "none"
		}
	}
	if cur.Behaviour.IndexerTimeout <= 0 {
		cur.Behaviour.IndexerTimeout = 30
	}
	if cur.Behaviour.CacheMinutes <= 0 {
		cur.Behaviour.CacheMinutes = 20
	}
	tc := &cur.Transcode
	if tc.Mode == "" {
		tc.Mode = "software"
	}
	tc.Concurrency = min(max(tc.Concurrency, 1), 8)
	tc.Nice = min(max(tc.Nice, 0), 19)
	tc.CRF = min(max(tc.CRF, 0), 63)
	if tc.Preset <= 0 { // 0 would mean "slowest"; treat it as unset
		tc.Preset = 8
	}
	tc.Preset = min(tc.Preset, 13)
	tc.FilmGrain = min(max(tc.FilmGrain, 0), 50)
	tc.MinSavings = min(max(tc.MinSavings, 0), 90)
	tc.Schedule = cleanSchedule(tc.Schedule)
	if cur.Import.Mode != "native" {
		cur.Import.Mode = "arr"
	}
	switch cur.Import.Transfer {
	case "hardlink", "copy", "move":
	default:
		cur.Import.Transfer = "hardlink"
	}
	if cur.Import.Category == "" {
		cur.Import.Category = "roarr"
	}
	if l := cur.Prefs.Language; l != nil {
		cur.Prefs.Languages = []string{}
		if *l != "" {
			cur.Prefs.Languages = []string{*l}
		}
		cur.Prefs.Language = nil
	}
	if len(cur.Prefs.Resolutions) == 0 {
		cur.Prefs.Resolutions = release.DefaultPrefs().Resolutions
	}
	return cur, locked
}

// cleanSchedule drops windows with bad times and days out of range. A
// window whose days are all out of range is dropped, not widened to every
// day.
func cleanSchedule(ws []Window) []Window {
	var out []Window
	for _, w := range ws {
		from, ok1 := ParseClock(w.From)
		_, ok2 := ParseClock(w.To)
		if !ok1 || !ok2 || from == 24*60 {
			continue
		}
		var days []int
		seen := map[int]bool{}
		for _, d := range w.Days {
			if d >= 0 && d <= 6 && !seen[d] {
				seen[d] = true
				days = append(days, d)
			}
		}
		if len(w.Days) > 0 && len(days) == 0 {
			continue
		}
		sort.Ints(days)
		out = append(out, Window{Days: days, From: strings.TrimSpace(w.From), To: strings.TrimSpace(w.To)})
	}
	return out
}

// NormalizeURL cleans a service URL as typed by a person: surrounding
// space, a trailing slash, and a missing scheme ("sonarr:8989" or
// "192.168.1.5:7878" become http://...).
func NormalizeURL(u string) string {
	u = strings.TrimRight(strings.TrimSpace(u), "/")
	if u == "" {
		return ""
	}
	if !strings.Contains(u, "://") {
		u = "http://" + u
	}
	return u
}

// Get returns the effective settings.
func (s *Store) Get() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cur
}

// Locked reports which env keys are set (and therefore not editable).
func (s *Store) Locked() map[string]bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return maps.Clone(s.locked)
}

var (
	ErrPasswordRequired = errors.New("set a password before switching to password sign-in")
	ErrJellyfinRequired = errors.New("set a Jellyfin address before switching to Jellyfin sign-in")
	ErrAuthMode         = errors.New("choose password, Jellyfin or no sign-in")
	ErrTranscodeMode    = errors.New("choose a conversion mode of software, auto, hevc or h264")
)

// Admin sends the live settings back, including environment overrides.
// Keep the file values under those overrides. Takeover explicitly changes
// the saved import mode through Update even when the environment sets it.
func (s *Store) UpdateAdmin(edit func(*Settings)) (Settings, error) {
	return s.Update(func(next *Settings) {
		edit(next)
		for _, e := range envSpec {
			if s.locked[e.key] {
				e.restore(next, &s.file)
			}
		}
		// Keep inferring the mode only while the same credentials select it.
		if s.file.AuthMode != "" || next.AuthMode != s.cur.AuthMode || next.AuthPassword != s.file.AuthPassword {
			return
		}
		if next.AuthMode == "password" && s.locked["AUTH_PASSWORD"] || next.AuthMode == "jellyfin" && s.locked["JELLYFIN_URL"] {
			next.AuthMode = ""
		}
	})
}

// Update applies a mutation to the persisted settings and notifies subscribers.
func (s *Store) Update(fn func(*Settings)) (Settings, error) {
	// Subscribers rebuild clients from each committed snapshot. Allow Get
	// during delivery, but finish it before the next save can publish.
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	next := s.file
	fn(&next)
	switch next.Transcode.Mode {
	case "", "software", "auto", "hevc", "h264":
	default:
		return Settings{}, ErrTranscodeMode
	}
	cur, locked := effective(next)
	switch cur.AuthMode {
	case "password":
		if cur.AuthPassword == "" {
			return Settings{}, ErrPasswordRequired
		}
	case "jellyfin":
		if cur.Jellyfin.URL == "" {
			return Settings{}, ErrJellyfinRequired
		}
	case "none":
	default:
		return Settings{}, ErrAuthMode
	}
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return Settings{}, err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return Settings{}, err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return Settings{}, err
	}
	s.mu.Lock()
	s.file = next
	s.cur, s.locked = cur, locked
	subs := append([]func(Settings){}, s.subs...)
	s.mu.Unlock()
	for _, f := range subs {
		f(cur)
	}
	return cur, nil
}

// Subscribe registers a callback in save order. Callbacks may read the store but must not call Update.
func (s *Store) Subscribe(fn func(Settings)) {
	s.mu.Lock()
	s.subs = append(s.subs, fn)
	s.mu.Unlock()
}
