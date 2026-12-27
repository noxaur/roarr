//go:build !windows

package transcode

import "syscall"

// Suspend stops the process where it is; Resume lets it carry on.
func (e execProc) Suspend() error { return e.p.Signal(syscall.SIGSTOP) }
func (e execProc) Resume() error  { return e.p.Signal(syscall.SIGCONT) }
