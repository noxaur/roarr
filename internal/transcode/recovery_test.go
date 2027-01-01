package transcode

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSkipCleanFilesRequiresVisibleRegularFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Episode.mkv")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "Link.mkv")
	if err := os.Symlink(path, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	prefix, _ := filepath.Split(path)
	skip := map[string]bool{}
	skipCleanFiles(prefix, 12, skip)
	if !skip[path] || len(skip) != 1 {
		t.Fatalf("only the regular file should be skipped, got %v", skip)
	}

	for _, artifact := range []string{backupPath(path), tempPath(path)} {
		mixedCase := filepath.Join(dir, strings.ToUpper(filepath.Base(artifact)))
		if err := os.WriteFile(mixedCase, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		clear(skip)
		skipCleanFiles(prefix, 12, skip)
		if len(skip) != 0 {
			t.Errorf("skipped %v despite %s", skip, mixedCase)
		}
		if err := os.Remove(mixedCase); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRecoveryInQueuedSeason(t *testing.T) {
	for _, listing := range []string{"complete", "too large", "unreadable"} {
		t.Run(listing, func(t *testing.T) {
			m, _, path, f := setupConversion(t)
			dir := filepath.Dir(path)
			var episodes []Item
			for i := 2; i <= 12; i++ {
				p := filepath.Join(dir, fmt.Sprintf("Show S01E%02d.mkv", i))
				if err := os.WriteFile(p, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				episodes = append(episodes, Item{Path: p})
			}
			if err := m.SubmitHistory(episodes); err != nil {
				t.Fatal(err)
			}
			switch listing {
			case "too large":
				for i := range 300 {
					if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.txt", i)), nil, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				prefix, _ := filepath.Split(path)
				skip := map[string]bool{}
				skipCleanFiles(prefix, 12, skip)
				if len(skip) != 0 {
					t.Fatal("trusted a partial listing")
				}
			case "unreadable":
				if err := os.Chmod(dir, 0o300); err != nil {
					t.Fatal(err)
				}
				defer os.Chmod(dir, 0o700)
				if _, err := os.ReadDir(dir); !os.IsPermission(err) {
					t.Skip("cannot simulate a directory searchable only by name")
				}
			}

			if err := os.Rename(path, backupPath(path)); err != nil {
				t.Fatal(err)
			}
			tmp := tempPath(episodes[0].Path)
			if err := os.WriteFile(tmp, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			replacement := episodes[1].Path
			if err := os.WriteFile(backupPath(replacement), []byte("prior"), 0o600); err != nil {
				t.Fatal(err)
			}
			again := restart(m, f)
			if size(t, path) != 1000 || again.Summary().Counts.Queued != 11 {
				t.Fatal("recovery lost the original or the waiting job")
			}
			assertAbsent(t, backupPath(path), tmp)
			if size(t, replacement) != 0 || size(t, backupPath(replacement)) != 5 || again.jobs[2].State != Failed {
				t.Fatal("recovery should keep both files and flag an ambiguous swap")
			}
		})
	}
}

func TestRecoveryRechecksFilesAfterCallback(t *testing.T) {
	m, _, other, _ := setupConversion(t)
	if err := os.Rename(other, backupPath(other)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tempPath(other), []byte("encoded"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(tempPath(other), other); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	// Recovery runs newest first. Finish the interrupted swap between
	// checking the first seven episodes and checking the oldest one.
	for i := range 8 {
		path := filepath.Join(dir, fmt.Sprintf("E%02d.mkv", i+1))
		if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
		m.jobs = append(m.jobs, &Job{Path: path, State: Queued})
	}
	m.jobs[0], m.jobs[1] = m.jobs[1], m.jobs[0]
	first := m.jobs[0].Path
	m.OnDone(func(_ Job, _, _ os.FileInfo) {
		if err := os.Rename(first, backupPath(first)); err != nil {
			t.Fatal(err)
		}
	})
	m.recoverSwaps()
	if data, err := os.ReadFile(first); err != nil || string(data) != "original" {
		t.Fatalf("original missing after recovery: %q, %v", data, err)
	}
	assertAbsent(t, backupPath(first), backupPath(other), tempPath(other))
}
