package transcode

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/noxaur/roarr/internal/media"
)

func TestPausedQueueReconcilesAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _, path, f := setupConversion(t)
		dir := filepath.Dir(path)
		m.SetPaused(true)
		m.saved = 123
		for state, n := range map[string]int{Done: 14, Skipped: 108, Failed: 51} {
			for range n {
				m.jobs = append(m.jobs, &Job{State: state, Path: path + ".past"})
			}
		}
		var missing []Item
		for i := range 60 {
			missing = append(missing, Item{Path: filepath.Join(dir, fmt.Sprintf("gone%d.mkv", i)), Kind: media.TV, TitleID: 7})
		}
		if err := m.SubmitHistory(missing); err != nil {
			t.Fatal(err)
		}
		reload := func() *Manager {
			again := New(f, testTools, filepath.Dir(m.path))
			again.SetOptions(Options{Enabled: true, Mode: "hevc", LibraryRoots: []string{dir}})
			return again
		}
		m = reload()
		ctx, cancel := context.WithCancel(t.Context())
		defer func() { cancel(); m.Wait() }()
		go m.Loop(ctx)
		synctest.Wait()
		time.Sleep(31 * time.Second)
		synctest.Wait()
		for _, manager := range []*Manager{m, reload()} {
			st := manager.Summary()
			if !st.Paused || !st.Held || st.Counts.Queued != 1 || st.Counts.Running != 0 || st.Counts.Skipped != maxFinished-51-14 ||
				st.Counts.Failed != 51 || st.Counts.Done != 14 || st.BytesSaved != 123 || len(st.Jobs) != 1 || st.Jobs[0].Path != path {
				t.Fatalf("paused queue: paused=%t, counts=%+v, saved=%d, summary rows=%d", st.Paused, st.Counts, st.BytesSaved, len(st.Jobs))
			}
			if len(manager.StatusFor(media.TV, 7).Jobs) != 0 || len(manager.Status().Jobs) != maxFinished+1 {
				t.Fatal("missing files should leave the title and remain in history")
			}
		}
		if len(f.names) != 0 || size(t, path) != 1000 {
			t.Fatal("reconciling the paused hardware queue ran a probe or changed the source")
		}
	})
}

func TestPausedSources(t *testing.T) {
	for _, scenario := range []string{"missing", "replacement", "offline", "unmounted", "permission", "swap", "seed"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, _, path, f := setupConversion(t)
				m.enc = EncSVT
				m.SetPaused(true)
				ctx, cancel := context.WithCancel(t.Context())
				defer func() { cancel(); m.Wait() }()
				go m.Loop(ctx)
				synctest.Wait()
				dir := filepath.Dir(path)
				switch scenario {
				case "offline", "unmounted":
					time.Sleep(16 * time.Second)
					synctest.Wait()
					if err := os.Rename(dir, dir+".offline"); err != nil {
						t.Fatal(err)
					}
					if scenario == "unmounted" {
						if err := os.Mkdir(dir, 0o700); err != nil {
							t.Fatal(err)
						}
					}
				case "permission":
					if err := os.Chmod(dir, 0); err != nil {
						t.Fatal(err)
					}
					defer os.Chmod(dir, 0o700)
					if _, err := os.Stat(path); !os.IsPermission(err) {
						t.Skip("cannot simulate permission failure")
					}
				case "seed":
					if err := os.Link(path, path+".seed"); err != nil {
						t.Skip(err)
					}
				case "swap":
					if err := os.Rename(path, backupPath(path)); err != nil {
						t.Fatal(err)
					}
				default:
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(16 * time.Second)
				synctest.Wait()
				if scenario == "replacement" {
					replaceFile(t, path, 1200)
					m.Submit(Item{Path: path, Title: "Upgrade", Kind: media.TV})
				}
				time.Sleep(31 * time.Second)
				synctest.Wait()
				st := m.Status()
				if !st.Paused || len(f.ran) != 0 || len(st.Jobs) != 1 {
					t.Fatalf("unexpected work: %+v", st)
				}
				if scenario == "missing" {
					if st.Counts.Skipped != 1 || st.Jobs[0].Message == "" || st.Jobs[0].FinishedAt.IsZero() {
						t.Fatalf("not retired: %+v", st)
					}
					return
				}
				if st.Counts.Queued != 1 || st.Counts.Failed != 0 {
					t.Fatalf("discarded work: %+v", st)
				}
				switch scenario {
				case "swap":
					if size(t, backupPath(path)) != 1000 {
						t.Fatal("lost backup")
					}
					return
				case "seed":
					if size(t, path+".seed") != 1000 || st.Jobs[0].Message != "" {
						t.Fatal("seed treated as missing")
					}
					return
				case "replacement":
					if st.Jobs[0].TitleID != 0 || st.Jobs[0].Title != "Upgrade" || size(t, path) != 1200 {
						t.Fatalf("lost replacement: %+v", st)
					}
				default:
					m.SetPaused(false)
					time.Sleep(16 * time.Second)
					synctest.Wait()
					if st := m.Status(); st.Counts.Queued != 1 || st.Jobs[0].Message == "" || len(f.ran) != 0 {
						t.Fatalf("unavailable storage on resume: %+v", st)
					}
					if scenario == "unmounted" {
						if err := os.Remove(dir); err != nil {
							t.Fatal(err)
						}
					}
					if scenario == "offline" || scenario == "unmounted" {
						if err := os.Rename(dir+".offline", dir); err != nil {
							t.Fatal(err)
						}
					} else if err := os.Chmod(dir, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				m.SetPaused(false)
				time.Sleep(16 * time.Second)
				synctest.Wait()
				if st := m.Status(); st.Counts.Done != 1 || len(f.ran) != 1 || size(t, path) != 300 {
					t.Fatalf("resume: %+v", st)
				}
			})
		})
	}
}

// The first encode waits for cancellation just like a suspended process.
type suspendedRunner struct{ *fakeRunner }

func (r *suspendedRunner) Run(ctx context.Context, nice int, name string, args []string, line func(string), started func(Proc)) error {
	if r.proc == nil {
		r.proc = &fakeProc{}
		started(r.proc)
		line("out_time_us=50000000")
		line("speed=2x")
		<-ctx.Done()
		return ctx.Err()
	}
	return r.fakeRunner.Run(ctx, nice, name, args, line, started)
}

func TestPausedEncodeLosesSource(t *testing.T) {
	for _, upgrade := range []bool{false, true} {
		t.Run(fmt.Sprintf("upgrade=%v", upgrade), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, _, path, f := setupConversion(t)
				m.run, m.enc = &suspendedRunner{f}, EncSVT
				ctx, cancel := context.WithCancel(t.Context())
				defer func() { cancel(); m.Wait() }()
				go m.Loop(ctx)
				synctest.Wait()
				m.SetPaused(true)
				if st := m.Status(); st.Counts.Running != 1 || !st.Jobs[0].Paused || st.Jobs[0].Percent != 50 {
					t.Fatalf("not suspended: %+v", st)
				}
				if upgrade {
					replaceFile(t, path, 1200)
					m.Submit(Item{Path: path, Title: "New import", Kind: media.TV, TitleID: 8})
				} else if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				time.Sleep(46 * time.Second)
				synctest.Wait()
				st := m.Status()
				if !st.Paused || st.Counts.Running != 0 || st.Counts.Failed != 0 || f.proc.resumes != 0 || len(m.StatusFor(media.TV, 1).Jobs) > 0 {
					t.Fatalf("stale suspended process: %+v", st)
				}
				assertAbsent(t, tempPath(path), backupPath(path))
				if !upgrade {
					if st.Counts.Skipped != 1 {
						t.Fatalf("removed source: %+v", st)
					}
					return
				}
				st = New(f, testTools, filepath.Dir(m.path)).Status()
				if !st.Paused || st.Counts.Queued != 1 || st.Jobs[0].TitleID != 8 || st.Jobs[0].Percent != 0 || st.Jobs[0].Speed != "" || size(t, path) != 1200 {
					t.Fatalf("replacement on disk: %+v", st)
				}
				m.SetPaused(false)
				synctest.Wait()
				if st := m.Status(); st.Counts.Done != 1 || st.BytesSaved != 900 || len(f.ran) != 1 {
					t.Fatalf("replacement not converted exactly once: %+v", st)
				}
			})
		})
	}
}

func TestSourceChecksRotateAndRetryFailedSave(t *testing.T) {
	m, _, path, f := setupConversion(t)
	m.SetPaused(true)
	var batch []Item
	for i := range sourceBatch {
		batch = append(batch, Item{Path: fmt.Sprintf("%s.%d", path, i)})
	}
	if err := m.SubmitHistory(batch); err != nil {
		t.Fatal(err)
	}
	next := m.checkSources(t.Context(), 0)
	if m.jobs[1].waiting == "" || m.jobs[sourceBatch].waiting != "" {
		t.Fatal("expected a bounded first pass")
	}
	if err := os.Mkdir(m.path+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	next = m.checkSources(t.Context(), next)
	m.checkSources(t.Context(), next)
	if st := m.Status(); st.Counts.Queued != 1 || st.Error == "" {
		t.Fatalf("expected pending save after rotation: %+v", st.Counts)
	}
	if err := os.Remove(m.path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	m.startReady(t.Context())
	if st := New(f, testTools, filepath.Dir(m.path)).Status(); !st.Paused || st.Counts.Queued != 1 || st.Counts.Skipped != sourceBatch {
		t.Fatalf("lost paused reconciliation: %+v", st.Counts)
	}
}

func TestImmediateResumeRechecksSuspendedInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _, path, f := setupConversion(t)
		m.run, m.enc = &suspendedRunner{f}, EncSVT
		ctx, cancel := context.WithCancel(t.Context())
		defer func() { cancel(); m.Wait() }()
		go m.Loop(ctx)
		synctest.Wait()
		m.SetPaused(true)
		replaceFile(t, path, 1300)
		m.SetPaused(false)
		synctest.Wait()
		if st := m.Status(); f.proc.resumes != 0 || st.Counts.Done != 1 || st.BytesSaved != 1000 || len(f.ran) != 1 {
			t.Fatalf("resumed a stale encoder: %+v, proc=%+v", st, f.proc)
		}
	})
}

func TestEmptyMountPointOnRestart(t *testing.T) {
	m, _, path, f := setupConversion(t)
	m.SetPaused(true)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	again := New(f, testTools, filepath.Dir(m.path))
	again.SetOptions(Options{Enabled: true, LibraryRoots: []string{filepath.Dir(path)}})
	for range 3 {
		again.checkSources(t.Context(), 0)
	}
	if st := again.Status(); !st.Paused || st.Counts.Queued != 1 || st.Jobs[0].Message != storageWait {
		t.Fatalf("treated an empty mount point as a deletion: %+v", st)
	}
}

func TestUnreadableVideoWaitsForAccess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _, path, f := setupConversion(t)
		m.enc = EncSVT
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		if file, err := os.Open(path); err == nil {
			file.Close()
			t.Skip("cannot simulate permission failure")
		}
		probe := f.probes[path]
		delete(f.probes, path)
		ctx, cancel := context.WithCancel(t.Context())
		defer func() { cancel(); m.Wait() }()
		go m.Loop(ctx)
		time.Sleep(31 * time.Second)
		synctest.Wait()
		if st := m.Summary(); st.Counts.Queued != 1 || st.Jobs[0].Message != storageWait || len(f.names) != 1 {
			t.Fatalf("expected a single failed probe, still waiting: %+v, calls=%v", st, f.names)
		}
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
		f.probes[path] = probe
		time.Sleep(16 * time.Second)
		synctest.Wait()
		if st := m.Status(); st.Counts.Done != 1 {
			t.Fatalf("did not retry after access restored: %+v", st)
		}
	})
}

func TestMountMarkerIsNotEvidenceOfMedia(t *testing.T) {
	m, _, path, f := setupConversion(t)
	m.SetPaused(true)
	dir := filepath.Dir(path)
	if err := os.Rename(dir, dir+".offline"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".keep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	again := New(f, testTools, filepath.Dir(m.path))
	again.SetOptions(Options{Enabled: true, LibraryRoots: []string{dir}})
	for range 3 {
		again.checkSources(t.Context(), 0)
	}
	if st := again.Status(); st.Counts.Queued != 1 || st.Jobs[0].Message != storageWait {
		t.Fatalf("mount marker treated as a library: %+v", st.Counts)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir+".offline", dir); err != nil {
		t.Fatal(err)
	}
	again.checkSources(t.Context(), 0)
	if st := again.Summary(); !st.Paused || st.Counts.Queued != 1 || st.Jobs[0].Message != "" {
		t.Fatalf("did not recover after remount: %+v", st)
	}
}

func TestNativeRemovalAfterReplacementImport(t *testing.T) {
	m, _, path, _ := setupConversion(t)
	m.SetPaused(true)
	replaceFile(t, path, 1200)
	if err := m.SubmitHistory([]Item{{Path: path, Kind: media.TV, Title: "Replacement", TitleID: 8}}); err != nil {
		t.Fatal(err)
	}
	m.SourcesRemoved(map[string]bool{path: true})
	if st := m.StatusFor(media.TV, 8); len(st.Jobs) != 1 || size(t, path) != 1200 {
		t.Fatalf("earlier removal retired a new import: %+v", st.Counts)
	}
}

func TestNativeRemovalSurvivesInterruptedWorker(t *testing.T) {
	m, j, path, f := setupConversion(t)
	j.State = Running
	m.SetPaused(true)
	if err := os.RemoveAll(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	m.SourcesRemoved(map[string]bool{path: true})
	again := New(f, testTools, filepath.Dir(m.path))
	again.recoverSwaps()
	if st := again.Status(); !st.Paused || st.Counts.Skipped != 1 || st.Counts.Queued != 0 {
		t.Fatalf("lost a confirmed deletion before worker shutdown: %+v", st.Counts)
	}
}

func TestPausedRemovalRetriesPartialCleanup(t *testing.T) {
	m, _, path, _ := setupConversion(t)
	m.SetPaused(true)
	tmp := tempPath(path)
	if err := os.WriteFile(tmp, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if err := discardTemp(path, tmp); !os.IsPermission(err) {
		t.Skip("cannot simulate read-only media")
	}
	for range 3 {
		m.checkSources(t.Context(), 0)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		m.checkSources(t.Context(), 0)
	}
	if st := m.Status(); !st.Paused || st.Counts.Skipped != 1 {
		t.Fatalf("did not finish retirement: %+v", st.Counts)
	}
	assertAbsent(t, tmp)
}
