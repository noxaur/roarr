// Package extract unpacks the videos and subtitles of release archives.
package extract

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/bodgit/sevenzip"
	"github.com/mholt/archives"
	"github.com/noxaur/roarr/internal/importer"
)

// The info-hash in the name keeps the torrent itself from placing files (or
// links) there.
func UnpackDir(hash string) string {
	if len(hash) > 12 {
		hash = hash[:12]
	}
	return ".roarr-unpacked-" + strings.ToLower(hash)
}

var ErrArchiveTooLarge = errors.New("the archive unpacks to more than the size limit")

const maxArchiveEntries = 5000

// Video does not compress, so a real release stays far below this; an
// archive bomb does not.
func UnpackLimit(archiveSize int64) int64 { return 2*archiveSize + 64<<20 }

var (
	rarPart  = regexp.MustCompile(`(?i)\.part(\d+)\.rar$`)
	rarOld   = regexp.MustCompile(`(?i)\.[r-z]\d{2}$`)
	sevenVol = regexp.MustCompile(`(?i)\.7z\.(\d{3})$`)
)

// IsArchive is true for the first volume only, so a set is unpacked once.
func IsArchive(name string) bool {
	name = strings.ToLower(trimPending(name))
	if _, _, n, ok := numberedVolume(name); ok {
		return n == 1
	}
	switch path.Ext(name) {
	case ".zip", ".rar", ".7z", ".tar", ".gz", ".bz2", ".xz", ".zst", ".tgz", ".tbz2", ".txz":
		return true
	}
	return false
}

func IsVolume(name string) bool {
	name = strings.ToLower(trimPending(name))
	if _, _, n, ok := numberedVolume(name); ok {
		return n > 1
	}
	return rarOld.MatchString(name)
}

func trimPending(name string) string { return strings.TrimSuffix(name, ".!qB") }

// Keep the digit offsets so WalkVolumes preserves padding and case.
func numberedVolume(name string) (start, end, n int, ok bool) {
	m := rarPart.FindStringSubmatchIndex(name)
	if m == nil {
		m = sevenVol.FindStringSubmatchIndex(name)
	}
	if m == nil {
		return 0, 0, 0, false
	}
	n, err := strconv.Atoi(name[m[2]:m[3]])
	return m[2], m[3], n, err == nil
}

// SetSize sums the archive and every volume after it.
func SetSize(archive string) (int64, error) {
	var total int64
	var statErr error
	WalkVolumes(archive, func(p string) bool {
		st, err := os.Stat(p)
		if err != nil {
			if p == archive || !errors.Is(err, fs.ErrNotExist) {
				statErr = err
			}
			return false
		}
		total += st.Size()
		return true
	})
	return total, statErr
}

// WalkVolumes follows a set in decoder order. The caller reports which
// names exist in the torrent or on disk.
func WalkVolumes(first string, present func(string) bool) {
	if !present(first) {
		return
	}
	if start, end, n, ok := numberedVolume(first); ok {
		for i := n + 1; ; i++ {
			next := first[:start] + fmt.Sprintf("%0*d", end-start, i) + first[end:]
			if !present(next) {
				// rardecode also tries .part01.r00 if .part02.rar is absent.
				if i != n+1 || n != 1 {
					return
				}
				break
			}
		}
	}
	if strings.EqualFold(filepath.Ext(first), ".rar") {
		first = first[:len(first)-2] + "00"
		if !present(first) {
			return
		}
	} else if !rarOld.MatchString(first) {
		return
	}
	for next, ok := nextOldRar(first); ok; next, ok = nextOldRar(next) {
		if !present(next) {
			return
		}
	}
}

// .r99 is followed by .s00.
func nextOldRar(p string) (string, bool) {
	ext := []byte(p[len(p)-3:])
	for i := 2; i >= 1; i-- {
		if ext[i] < '9' {
			ext[i]++
			return p[:len(p)-3] + string(ext), true
		}
		ext[i] = '0'
	}
	if ext[0] == 'z' || ext[0] == 'Z' {
		return "", false
	}
	ext[0]++
	return p[:len(p)-3] + string(ext), true
}

// Unpack returns the unpacked paths relative to dir, with forward slashes. On
// error it removes what it wrote. Files left by an earlier pass are kept.
func Unpack(ctx context.Context, archive, dir string, maxBytes int64) ([]string, error) {
	if st, err := os.Lstat(dir); err == nil && !st.IsDir() {
		return nil, &os.PathError{Op: "unpack", Path: dir, Err: syscall.ENOTDIR}
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	u := &unpacker{dir: dir, left: maxBytes}
	err := u.extract(ctx, archive)
	if err != nil {
		u.cleanup()
		return nil, err
	}
	return u.out, nil
}

type unpacker struct {
	dir     string
	left    int64
	seen    int
	out     []string
	written []string
}

func (u *unpacker) extract(ctx context.Context, archive string) error {
	name := strings.ToLower(path.Base(trimPending(archive)))
	switch {
	case sevenVol.MatchString(name):
		return u.split7z(ctx, archive)
	case strings.HasSuffix(name, ".rar"):
		// Name lets the RAR reader follow the other volumes.
		return archives.Rar{Name: archive}.Extract(ctx, nil, u.handle)
	}
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	switch {
	case strings.HasSuffix(name, ".zip"):
		return archives.Zip{}.Extract(ctx, f, u.handle)
	case strings.HasSuffix(name, ".7z"):
		return archives.SevenZip{}.Extract(ctx, f, u.handle)
	}
	format, stream, err := archives.Identify(ctx, filepath.Base(archive), f)
	if err != nil {
		return err
	}
	switch format := format.(type) {
	case archives.Extractor:
		return format.Extract(ctx, stream, u.handle)
	case archives.Compression:
		return u.single(ctx, archive, format, stream)
	default:
		return fmt.Errorf("%s is not an archive roarr can unpack", filepath.Base(archive))
	}
}

// archives reads one stream and cannot follow 7-Zip volumes.
func (u *unpacker) split7z(ctx context.Context, archive string) error {
	r, err := sevenzip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range r.File {
		if err := u.entry(ctx, f.Name, f.FileInfo(), f.Open); err != nil {
			return err
		}
	}
	return nil
}

func (u *unpacker) handle(ctx context.Context, f archives.FileInfo) error {
	return u.entry(ctx, f.NameInArchive, f.FileInfo, func() (io.ReadCloser, error) {
		return f.Open()
	})
}

func (u *unpacker) entry(ctx context.Context, raw string, info fs.FileInfo, open func() (io.ReadCloser, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	u.seen++
	if u.seen > maxArchiveEntries {
		return fmt.Errorf("the archive has more than %d files; roarr unpacks at most %d", maxArchiveEntries, maxArchiveEntries)
	}
	name, ok := entryName(raw, info)
	if !ok {
		return nil
	}
	dst := filepath.Join(u.dir, filepath.FromSlash(name))
	if st, err := os.Lstat(dst); err == nil && st.Mode().IsRegular() && st.Size() == info.Size() {
		return u.cached(name, st.Size())
	}
	rc, err := open()
	if err != nil {
		return fmt.Errorf("unpacking %s: %w", raw, err)
	}
	defer rc.Close()
	return u.write(dst, name, rc)
}

// The header has no size, so an existing file is kept: it exists only after
// a complete write and rename.
func (u *unpacker) single(ctx context.Context, archive string, comp archives.Compression, stream io.Reader) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	base := path.Base(strings.ReplaceAll(trimPending(archive), `\`, "/"))
	name := strings.TrimSuffix(base, path.Ext(base))
	if !filepath.IsLocal(filepath.FromSlash(name)) || strings.Contains(name, ":") {
		return nil
	}
	if !importer.IsVideo(name) && !importer.IsSubtitle(name) {
		return nil
	}
	dst := filepath.Join(u.dir, filepath.FromSlash(name))
	if st, err := os.Lstat(dst); err == nil && st.Mode().IsRegular() {
		return u.cached(name, st.Size())
	}
	rc, err := comp.OpenReader(stream)
	if err != nil {
		return err
	}
	defer rc.Close()
	return u.write(dst, name, rc)
}

func (u *unpacker) cached(name string, size int64) error {
	if size > u.left {
		return ErrArchiveTooLarge
	}
	u.left -= size
	u.out = append(u.out, name)
	return nil
}

func entryName(raw string, info fs.FileInfo) (string, bool) {
	if info == nil || !info.Mode().IsRegular() {
		return "", false
	}
	name := path.Clean(strings.ReplaceAll(raw, `\`, "/"))
	if !filepath.IsLocal(filepath.FromSlash(name)) || strings.Contains(name, ":") || strings.HasPrefix(name, "/") {
		return "", false
	}
	if !importer.IsVideo(name) && !importer.IsSubtitle(name) {
		return "", false
	}
	return name, true
}

func (u *unpacker) write(dst, name string, rc io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := importer.InsideRoot(u.dir, dst); err != nil { // no link out of dir
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".roarr-unpack-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	n, err := io.Copy(tmp, io.LimitReader(rc, u.left+1)) // the header size can lie
	if err == nil && n <= u.left {
		// A hardlink or move into the library keeps the unpacked file's mode.
		err = tmp.Chmod(0o644)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		return fmt.Errorf("unpacking %s: %w", name, err)
	case n > u.left:
		return ErrArchiveTooLarge
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return err
	}
	u.left -= n
	u.written = append(u.written, dst)
	u.out = append(u.out, name)
	return nil
}

func (u *unpacker) cleanup() {
	for _, p := range u.written {
		_ = os.Remove(p)
	}
}
