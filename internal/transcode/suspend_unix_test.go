//go:build !windows

package transcode

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestExecSuspend holds a real process and lets it go again.
func TestExecSuspend(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	// The shell cannot finish before Suspend, even if it starts first.
	release := filepath.Join(t.TempDir(), "release")
	args := []string{"-c", `while [ ! -f "$1" ]; do :; done; echo done`, "sh", release}
	var lines []string
	err := ExecRunner{}.Run(ctx, 0, "sh", args, func(l string) { lines = append(lines, l) }, func(p Proc) {
		if err := p.Suspend(); err != nil {
			t.Error(err)
			cancel()
			return
		}
		var status syscall.WaitStatus
		for {
			_, err := syscall.Wait4(p.(execProc).p.Pid, &status, syscall.WUNTRACED, nil)
			if err == syscall.EINTR {
				continue
			}
			if err != nil || status.Exited() || status.Signaled() {
				t.Errorf("waiting for stopped child: status %v, err %v", status, err)
			}
			break
		}
		if err := os.WriteFile(release, nil, 0o600); err != nil {
			t.Error(err)
		}
		if err := p.Resume(); err != nil {
			t.Error(err)
		}
	})
	if err != nil || len(lines) != 1 || lines[0] != "done" {
		t.Fatalf("err %v, lines %q", err, lines)
	}
}

// TestExecCancelSuspended stops a held process on shutdown.
func TestExecCancelSuspended(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	err := ExecRunner{}.Run(ctx, 0, "sleep", []string{"5"}, nil, func(p Proc) {
		if err := p.Suspend(); err != nil {
			t.Error(err)
		}
		cancel()
	})
	if err != context.Canceled {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
