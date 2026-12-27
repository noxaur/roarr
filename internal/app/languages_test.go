package app

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/media"
)

// Languages picked for one show survive a restart, steer its scoring and
// leave other titles on the default.
func TestTitleLanguages(t *testing.T) {
	dir := t.TempDir()
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := &App{Settings: store, langs: openTitleLanguages(dir)}
	d := testShow()
	seeders := 20
	french := arr.SearchResult{Title: "The.Expanse.S02E01.FRENCH.1080p.WEB.h264-X", Size: 2e9, Seeders: &seeders}
	if !newAnnotator(Target{Kind: media.TV, Series: d}, store.Get().Prefs, a.Languages).annotate(french, nil).Rejected {
		t.Fatal("French release allowed with the English default")
	}
	if err := a.SetLanguages("tv", d.TvdbID, "audio", []string{"french", "Japanese"}); err != nil {
		t.Fatal(err)
	}
	a = &App{Settings: store, langs: openTitleLanguages(dir)}
	if l := a.Languages(media.TV, d.TvdbID); !l.CustomAudio || !reflect.DeepEqual(l.AudioLanguages, []string{"French", "Japanese"}) || l.CustomSubtitles {
		t.Fatalf("languages = %+v", l)
	}
	if rel := newAnnotator(Target{Kind: media.TV, Series: d}, store.Get().Prefs, a.Languages).annotate(french, nil); rel.Rejected {
		t.Fatalf("French release rejected with French picked: %v", rel.Reasons)
	}
	if l := a.Languages(media.TV, d.TvdbID+1); l.CustomAudio || !reflect.DeepEqual(l.AudioLanguages, []string{"English"}) {
		t.Fatalf("other show: %+v", l)
	}
	if err := a.SetLanguages("tv", d.TvdbID, "audio", []string{"Klingon"}); err == nil {
		t.Fatal("unknown language accepted")
	}

	// Subtitles are picked on their own; [] (none needed) survives a restart.
	vostfr := arr.SearchResult{Title: "The.Expanse.S02E01.VOSTFR.1080p.WEB.h264-X", Size: 2e9, Seeders: &seeders}
	if err := a.SetLanguages("tv", d.TvdbID, "subtitles", []string{"English"}); err != nil {
		t.Fatal(err)
	}
	if !newAnnotator(Target{Kind: media.TV, Series: d}, store.Get().Prefs, a.Languages).annotate(vostfr, nil).Rejected {
		t.Fatal("French-subtitled release allowed with English subtitles picked")
	}
	// The verifier's parser sees English in SUBENGLISH, so search keeps it.
	both := arr.SearchResult{Title: "The.Expanse.S02E01.1080p.WEB.x264.FRENCHSUBS.SUBENGLISH-GRP", Size: 2e9, Seeders: &seeders}
	if rel := newAnnotator(Target{Kind: media.TV, Series: d}, store.Get().Prefs, a.Languages).annotate(both, nil); rel.Rejected {
		t.Fatalf("release with English subtitles rejected: %v", rel.Reasons)
	}
	if err := a.SetLanguages("tv", d.TvdbID, "subtitles", []string{}); err != nil {
		t.Fatal(err)
	}
	a = &App{Settings: store, langs: openTitleLanguages(dir)}
	if l := a.Languages(media.TV, d.TvdbID); !l.CustomSubtitles || len(l.SubtitleLanguages) != 0 || l.SubtitleLanguages == nil {
		t.Fatalf("empty subtitle pick after restart: %+v", l)
	}

	if err := a.SetLanguages("tv", d.TvdbID, "audio", nil); err != nil {
		t.Fatal(err)
	}
	if l := a.Languages(media.TV, d.TvdbID); l.CustomAudio || !l.CustomSubtitles {
		t.Fatalf("audio reset: %+v", l)
	}

	// A pick that cannot be saved does not take effect.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if err := a.SetLanguages("tv", d.TvdbID, "audio", []string{"German"}); err == nil {
		t.Fatal("save into a read-only folder succeeded")
	}
	if l := a.Languages(media.TV, d.TvdbID); l.CustomAudio {
		t.Fatalf("failed save changed the rules: %+v", l)
	}
}

// A Sonarr record saved before the TVDB id was kept still gets the show's
// own languages: the id is asked of Sonarr.
func TestVerifyLanguagesOfOldRecord(t *testing.T) {
	son := fakeArr(t, map[string]string{"/api/v3/series/3": `{"id":3,"title":"Show","tvdbId":11}`})
	a := testApp(t, &Clients{Sonarr: arr.NewSonarr(son, "k")})
	a.langs = openTitleLanguages(t.TempDir())
	if err := a.SetLanguages("tv", 11, "audio", []string{"Japanese"}); err != nil {
		t.Fatal(err)
	}
	v := &Verification{app: a}
	l := v.languages(context.Background(), VerifyRecord{Kind: media.TV, SeriesID: 3})
	if !reflect.DeepEqual(l.AudioLanguages, []string{"Japanese"}) {
		t.Fatalf("languages = %+v, want the show's Japanese", l)
	}
}

func TestTitleLanguagesPreserveCorruptInput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "languages.json")
	const corrupt = `{"movie:tmdb:1":{"audio":["French"]},"movie:tmdb:2":{"audio":1}}`
	if err := os.WriteFile(path, []byte(corrupt), 0o600); err != nil {
		t.Fatal(err)
	}
	a := &App{langs: openTitleLanguages(dir)}
	if len(a.langs.m) != 0 {
		t.Errorf("loaded partial state: %+v", a.langs.m)
	}
	if err := a.SetLanguages(media.Movie, 4, "audio", []string{}); err != nil {
		t.Fatal(err)
	}
	saved, err := filepath.Glob(path + ".corrupt-*")
	if err != nil || len(saved) != 1 {
		t.Fatalf("recovery files %v: %v", saved, err)
	}
	if b, err := os.ReadFile(saved[0]); err != nil || string(b) != corrupt {
		t.Fatalf("backup %q: %v", b, err)
	}
	if got := openTitleLanguages(dir).m; len(got) != 1 || !reflect.DeepEqual(got[languageKey(media.Movie, 4)], titlePick{Audio: []string{}}) {
		t.Fatalf("reloaded picks: %+v", got)
	}
}

func TestTitleLanguagesProtectUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "languages.json")
	const original = `{"movie:tmdb:1":{"audio":["French"]}}`
	if err := os.WriteFile(path, []byte(original), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(path); err == nil {
		t.Skip("this user can read a file with no permissions")
	}
	a := &App{langs: openTitleLanguages(dir)}
	if err := a.SetLanguages(media.Movie, 2, "audio", []string{"German"}); err == nil {
		t.Fatal("saved over unreadable preferences")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != original {
		t.Fatalf("original preferences %q: %v", b, err)
	}
}
