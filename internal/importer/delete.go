package importer

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/noxaur/roarr/internal/media"
)

// ErrOutsideLibrary means a path is not inside the library folder of its
// kind. roarr never deletes such a path.
var ErrOutsideLibrary = errors.New("path is outside the library folder")

// InsideRoot checks that p is a path below root, also after symbolic links
// in its folders are resolved. p itself may be a link: removing a link
// does not touch its target. root itself is never inside.
func InsideRoot(root, p string) error {
	if root == "" {
		return errors.New("no library folder is configured")
	}
	if !filepath.IsAbs(root) || !filepath.IsAbs(p) {
		return fmt.Errorf("%w: %s (relative path)", ErrOutsideLibrary, p)
	}
	// Cleaning a link followed by ".." can change the path the OS opens.
	if strings.Contains(filepath.ToSlash(p)+"/", "/../") {
		return fmt.Errorf("%w: %s (parent component)", ErrOutsideLibrary, p)
	}
	root, p = filepath.Clean(root), filepath.Clean(p)
	if !below(root, p) {
		return fmt.Errorf("%w: %s", ErrOutsideLibrary, p)
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("library folder: %w", err)
	}
	realDir, err := filepath.EvalSymlinks(filepath.Dir(p))
	if err != nil {
		return err
	}
	if realDir != realRoot && !below(realRoot, realDir) {
		return fmt.Errorf("%w: %s (through a link)", ErrOutsideLibrary, p)
	}
	return nil
}

// below reports whether p is strictly inside dir (both clean).
func below(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != "." && filepath.IsLocal(rel)
}

// rootOf is the library folder of a title key ("tv:..." or "movie:...").
func (im *Importer) rootOf(titleKey string) string {
	k, _, _ := strings.Cut(titleKey, ":")
	dir, _ := im.cfg.Root(media.Kind(k))
	return dir
}

// DeleteResult says what Delete removed.
type DeleteResult struct {
	// Only successful unlinks prove removal to the conversion queue.
	Removed map[string]bool `json:"-"`
	// Deleted are the videos removed from the library (or already gone).
	Deleted []FileRecord `json:"deleted"`
	// Subtitles are the subtitle files removed with them.
	Subtitles []string `json:"subtitles,omitempty"`
	// Refused are paths that were not deleted, with the reason.
	Refused map[string]string `json:"refused,omitempty"`
}

// Delete removes library videos that roarr imported, and the subtitles
// roarr placed with them. A path is deleted only when library.json has a
// record of it and it is inside the TV or movie folder of its title.
// Sidecars that roarr did not place (subtitles added by hand) stay.
// Folders that are empty afterwards are removed, up to the library folder.
func (im *Importer) Delete(paths []string) (DeleteResult, error) {
	im.mu.Lock()
	defer im.mu.Unlock()
	res := DeleteResult{Removed: map[string]bool{}, Refused: map[string]string{}}
	pending := make(map[string]FileRecord, len(paths))
	var forget []string
	for _, p := range paths {
		if _, ok := pending[p]; ok {
			continue
		}
		rec, ok := im.store.Record(p)
		if !ok || rec.Path != p {
			res.Refused[p] = "roarr did not import this file"
			continue
		}
		root := im.rootOf(rec.TitleKey)
		if err := InsideRoot(root, p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			res.Refused[p] = err.Error()
			continue
		}
		pending[p] = rec
		forget = append(forget, p)
	}
	// An old record surviving a restart could authorize deleting a
	// hand-placed replacement at the same path.
	if err := im.store.Forget(forget...); err != nil {
		return res, fmt.Errorf("nothing deleted: could not save library.json: %w", err)
	}

	dirs := map[string]string{}
	var failed []FileRecord
	for _, p := range forget {
		rec := pending[p]
		removed, err := removeFile(p)
		if err != nil {
			res.Refused[p] = err.Error()
			failed = append(failed, rec)
			continue
		}
		if removed {
			res.Removed[p] = true
		}
		root := im.rootOf(rec.TitleKey)
		for _, s := range rec.Subtitles {
			if InsideRoot(root, s) != nil {
				continue
			}
			if _, err := removeFile(s); err == nil {
				res.Subtitles = append(res.Subtitles, s)
			}
		}
		res.Deleted = append(res.Deleted, rec)
		dirs[filepath.Dir(p)] = root
	}
	if len(failed) > 0 {
		if err := im.store.Put(failed...); err != nil {
			for _, f := range failed {
				res.Refused[f.Path] += "; could not restore record in library.json: " + err.Error()
			}
		}
	}
	for dir, root := range dirs {
		pruneEmpty(dir, root)
	}
	return res, nil
}

// removeFile deletes a regular file or a link. A missing file is not an
// error: it is already gone.
func removeFile(p string) (bool, error) {
	st, err := os.Lstat(p)
	if err == nil {
		if st.IsDir() {
			return false, fmt.Errorf("%s is a folder", p)
		}
		err = os.Remove(p)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// pruneEmpty removes dir and its parents while they are empty and below
// root.
func pruneEmpty(dir, root string) {
	root = filepath.Clean(root)
	for d := filepath.Clean(dir); below(root, d); d = filepath.Dir(d) {
		if os.Remove(d) != nil { // fails unless the folder is empty
			return
		}
	}
}

// TitleFolder is the library folder of a title: root/Title (Year), or
// root/Folder for a folder roarr took over.
func (im *Importer) TitleFolder(t Title) string {
	root, _ := im.cfg.Root(t.Kind)
	if root == "" {
		return ""
	}
	if t.Folder != "" {
		return filepath.Join(root, t.Folder)
	}
	return filepath.Join(root, TitleWithYear(t.Title, t.Year))
}
