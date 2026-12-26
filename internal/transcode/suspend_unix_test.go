//go:build !windows

package transcode

import (
	"context"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestExecSuspend(t *testing.T) {
	// cat cannot exit before we close stdin. Observe the stop directly,
	// since a sleeping process can finish its wait while suspended.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "cat")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := execProc{cmd.Process}
	if err := p.Suspend(); err != nil {
		t.Error(err)
	} else {
		var status syscall.WaitStatus
		if _, err := syscall.Wait4(cmd.Process.Pid, &status, syscall.WUNTRACED, nil); err != nil || !status.Stopped() {
			t.Errorf("waiting for stop: status %v, err %v", status, err)
		}
		if err := p.Resume(); err != nil {
			t.Error(err)
		}
	}
	in.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

// TestExecCancelSuspended stops a held process on shutdown.
func TestExecCancelSuspended(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	err := ExecRunner{}.Run(ctx, 0, "sleep", []string{"5"}, nil, func(p Proc) {
		_ = p.Suspend()
		cancel()
	})
	if err != context.Canceled {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
