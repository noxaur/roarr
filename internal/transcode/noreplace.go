package transcode

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// errNoReplaceUnsupported means this platform or filesystem has no atomic
// rename that refuses to overwrite. Nothing was moved.
var errNoReplaceUnsupported = errors.New("atomic rename without overwrite is not supported here")

// moveOriginal must move the source in one step. Linking and then unlinking
// it could delete an upgrade imported between the two calls. Without a
// no-replace rename, reserve the private backup name exclusively first.
func moveOriginal(noReplace func(a, b string) error, path, bak string) error {
	if err := noReplace(path, bak); !errors.Is(err, errNoReplaceUnsupported) {
		return err
	}
	reservation, err := os.OpenFile(bak, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err = reservation.Close(); err == nil {
		err = os.Rename(path, bak)
	}
	if err != nil {
		_ = os.Remove(bak)
	}
	return err
}

// moveNoReplace puts src at dst without ever overwriting dst: an atomic
// no-replace rename where available, else a hard link plus removing src.
// When neither works, src is left in place and the error says so.
func moveNoReplace(noReplace, link func(a, b string) error, src, dst string) error {
	err := noReplace(src, dst)
	if !errors.Is(err, errNoReplaceUnsupported) {
		return err
	}
	if lerr := link(src, dst); lerr != nil {
		if errors.Is(lerr, fs.ErrExist) {
			return lerr
		}
		return fmt.Errorf("%w; hard links are not available either (%v)", errNoReplaceUnsupported, lerr)
	}
	_ = os.Remove(src)
	return nil
}
