//go:build qbitlive

package app

import (
	"bytes"
	"crypto/sha1"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
)

// Run only inside the disposable downloader created by lab/scripts/qbit-storage.sh.
func TestQBitStorage(t *testing.T) {
	ip := os.Getenv("ROARR_STORAGE_SEED")
	if ip == "" {
		t.Skip("requires the private lab swarm")
	}
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	wait := func(limit time.Duration, what string, ready func() bool) {
		t.Helper()
		until := time.Now().Add(limit)
		for !ready() {
			if time.Now().After(until) {
				t.Fatal("timeout waiting for " + what)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	used := func() uint64 {
		var st syscall.Statfs_t
		check(syscall.Statfs("/data", &st))
		return (st.Blocks - st.Bfree) * uint64(st.Bsize)
	}
	const size = 16 << 20
	const piece = 256 << 10
	sum := sha1.Sum(make([]byte, piece))
	pieces := bytes.Repeat(sum[:], size/piece)
	body := []byte(fmt.Sprintf("d4:infod6:lengthi%de4:name16:Fixture.2026.mkv12:piece lengthi%de6:pieces%d:%s7:privatei1eee", size, piece, len(pieces), pieces))
	seed := qbit.New("http://"+ip+":8080", "admin", "adminadmin")
	dl := qbit.New("http://127.0.0.1:8080", "admin", "adminadmin")
	for _, cl := range []*qbit.Client{seed, dl} {
		wait(20*time.Second, "WebUI", func() bool {
			v, err := cl.Version(ctx)
			if err == nil {
				t.Log(v)
			}
			return err == nil
		})
	}
	check(seed.AddTorrent(ctx, qbit.Add{Torrent: body, SavePath: "/data"}))
	var hash string
	wait(15*time.Second, "seeder", func() bool {
		ts, err := seed.Torrents(ctx)
		check(err)
		if len(ts) != 1 || ts[0].Progress != 1 {
			return false
		}
		hash = ts[0].Hash
		return true
	})
	check(os.MkdirAll("/data/downloads", 0755))
	check(os.MkdirAll("/data/library", 0755))
	base := used()
	check(os.WriteFile("/data/filler", make([]byte, 44<<20), 0600))
	check(dl.AddTorrent(ctx, qbit.Add{Torrent: body, SavePath: "/data/downloads", Category: "roarr", Paused: true}))
	a, _, _ := nativeLibraryApp(t)
	a.clients.QBit = dl
	a.Watch = newWatchFirst(a, t.TempDir())
	_, err := a.Settings.Update(func(s *config.Settings) { s.Import.MovieRoot = "/data/library"; s.Import.Transfer = "hardlink" })
	check(err)
	title := importer.Title{Kind: media.Movie, Title: "Fixture", Year: 2026, TmdbID: 7}
	n := a.Native
	check(n.Store().PutTitle(title))
	n.Track(NativeJob{Hash: hash, Release: "Fixture.2026", TitleKey: title.Key(), Kind: media.Movie, AddedPaused: true})
	wait(10*time.Second, "initial start", func() bool { n.tick(ctx); return n.Jobs()[0].Resumed })
	for _, args := range [][]string{
		{"-c", "/tmp/cookies", "-d", "username=admin&password=adminadmin", "http://127.0.0.1:8080/api/v2/auth/login"},
		{"-b", "/tmp/cookies", "-d", "hashes=" + hash + "&peers=" + ip + ":6881", "http://127.0.0.1:8080/api/v2/torrents/addPeers"},
	} {
		out, err := exec.CommandContext(ctx, "curl", append([]string{"-fsS", "-e", "http://127.0.0.1:8080"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("connecting peer: %v %s", err, out)
		}
	}
	wait(20*time.Second, "full disk", func() bool { n.tick(ctx); return n.Jobs()[0].QState == "error" })
	j := n.Jobs()[0]
	t.Logf("disk full at %.1f%%, allocated %d bytes, %s", 100*j.Progress, used(), j.Message)
	if used() != 48<<20 || j.final() || j.Bad {
		t.Fatalf("unexpected failure %+v", j)
	}
	check(os.Remove("/data/filler"))
	go a.recoveryLoop(ctx)
	wait(90*time.Second, "automatic recovery and import", func() bool { n.tick(ctx); return n.Jobs()[0].final() })
	j = n.Jobs()[0]
	if j.State != "done" || j.Message != "" {
		t.Fatalf("unexpected result %+v", j)
	}
	rec := n.Store().Files(title.Key())[0]
	src, err := os.Stat(rec.Source)
	check(err)
	dst, err := os.Stat(rec.Path)
	check(err)
	stat := src.Sys().(*syscall.Stat_t)
	t.Logf("method=%s inode=%d links=%d allocated=%d", rec.Method, stat.Ino, stat.Nlink, used()-base)
	if !os.SameFile(src, dst) || stat.Nlink != 2 || src.Size() != size || used() != base+size {
		t.Fatal("duplicate or incomplete payload")
	}
	_, err = a.DeleteMovieFile(ctx, 7, DeleteOptions{})
	check(err)
	if _, err := os.Stat(rec.Path); !os.IsNotExist(err) {
		t.Fatal("library entry remained")
	}
	seedFile, err := os.Stat(rec.Source)
	check(err)
	ts, err := dl.Torrents(ctx, hash)
	check(err)
	if len(ts) != 1 || ts[0].Progress != 1 || seedFile.Sys().(*syscall.Stat_t).Nlink != 1 || used() != base+size {
		t.Fatal("library-only deletion disturbed seeding")
	}
	t.Logf("library-only delete: links=1 allocated=%d", used()-base)
	n.Track(NativeJob{Hash: hash, Release: "Fixture.2026", TitleKey: title.Key(), Kind: media.Movie})
	n.tick(ctx)
	again, err := os.Stat(rec.Path)
	check(err)
	if !os.SameFile(src, again) || used() != base+size {
		t.Fatal("reimport duplicated data")
	}
	t.Logf("reimport: inode=%d allocated=%d", again.Sys().(*syscall.Stat_t).Ino, used()-base)
	_, err = a.DeleteMovieFile(ctx, 7, DeleteOptions{RemoveTorrent: true})
	check(err)
	wait(10*time.Second, "removing torrent and data", func() bool {
		ts, err := dl.Torrents(ctx, hash)
		check(err)
		return len(ts) == 0 && used() == base
	})
	check(filepath.WalkDir("/data", func(p string, d os.DirEntry, err error) error {
		if err == nil && p != "/data" && p != "/data/library" && p != "/data/downloads" {
			t.Errorf("leftover %s", p)
		}
		return err
	}))
	if len(n.Store().Files("")) != 0 || len(n.Jobs()) != 0 {
		t.Error("stale library record or job")
	}
	t.Logf("after deletion allocated=%d", used()-base)
}
