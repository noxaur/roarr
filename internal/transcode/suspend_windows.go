//go:build windows

package transcode

import "errors"

// Windows has no SIGSTOP: a held job is stopped and queued again instead.
func (e execProc) Suspend() error { return errors.ErrUnsupported }
func (e execProc) Resume() error  { return errors.ErrUnsupported }
