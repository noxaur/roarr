//go:build !linux

package transcode

func renameNoReplace(oldpath, newpath string) error { return errNoReplaceUnsupported }
