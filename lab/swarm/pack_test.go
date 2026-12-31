//go:build swarm

package swarm

import (
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/release"
	"github.com/noxaur/roarr/internal/verify"
)

func TestGeneratedPack(t *testing.T) {
	name, err := os.ReadFile("pack.txt")
	if err != nil {
		t.Fatal(err)
	}
	title := strings.TrimSpace(string(name))
	script, err := filepath.Abs("generate.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "sh", script, title)
	cmd.Dir = t.TempDir()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate pack: %v\n%s", err, out)
	}

	entries, err := os.ReadDir(cmd.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 10 {
		t.Fatalf("got %d files, want ten episodes", len(entries))
	}
	candidate := release.Candidate{Title: title, Protocol: "torrent", Seeders: 3, Info: release.Parse(title)}
	show := release.Show{Titles: []string{"Severance"}}
	prefs := release.DefaultPrefs()
	target := verify.Target{Kind: media.TV, Release: title, RuntimeMin: 55, Languages: prefs.Languages}
	verifier := verify.New(verify.FindTools())
	for i, entry := range entries {
		stat, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		info := release.Parse(entry.Name())
		if !slices.Equal(info.Seasons, []int{2}) || !slices.Equal(info.Episodes, []int{i + 1}) ||
			info.Resolution != 720 || info.Codec != "x264" || info.Audio != "AAC" {
			t.Fatalf("unexpected episode %q: %+v", entry.Name(), info)
		}
		show.Episodes = append(show.Episodes, release.Episode{ID: i + 1, Season: 2, Number: i + 1})
		candidate.Size += stat.Size()
		target.Files = []verify.File{{Name: entry.Name(), Path: filepath.Join(cmd.Dir, entry.Name()), Size: stat.Size()}}
		v := verifier.Verify(t.Context(), target)
		if v.Level != verify.Pass {
			t.Fatalf("%s: %s, %+v", entry.Name(), v.Level, v.Checks)
		}
		m := v.Media
		if m.Width != 1280 || m.Height != 720 || m.VideoCodec != "h264" || !slices.Equal(m.Audio, []string{"eng aac 1ch"}) ||
			math.Abs(m.Duration-float64(target.RuntimeMin*60)) > 1 {
			t.Fatalf("%s: unexpected media: %+v", entry.Name(), m)
		}
	}
	info := candidate.Info
	if info.Title != "Severance" || info.Resolution != 720 || info.Codec != "x264" || info.Audio != "AAC" || len(release.Covers(info, show)) != 10 {
		t.Fatalf("unexpected season pack: %+v", info)
	}
	// An untracked preview can lack a runtime, so search assumes 45 minutes.
	for _, minutes := range []int{45, target.RuntimeMin} {
		if v := release.Score(candidate, prefs, float64(minutes*len(entries))); v.Rejected {
			t.Errorf("%d min/episode: %v", minutes, v.Reasons)
		}
	}
}
