package importer

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// A torrent path survives a change from download_path to save_path. A
// library name alone says nothing about which file occupies it now.
type fileIdentity struct {
	Device, Inode  uint64
	Size, Modified int64
}

func identify(path string) (fileIdentity, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return fileIdentity{}, err
	}
	if !st.Mode().IsRegular() {
		return fileIdentity{}, fmt.Errorf("%s is not a regular file", path)
	}
	stat := st.Sys().(*syscall.Stat_t)
	return fileIdentity{uint64(stat.Dev), uint64(stat.Ino), st.Size(), st.ModTime().UnixNano()}, nil
}

type placedFile struct {
	Path string
	ID   fileIdentity
}

func (f placedFile) check() error {
	id, err := identify(f.Path)
	if err != nil {
		return err
	}
	if id != f.ID {
		return fmt.Errorf("file changed during import: %s", f.Path)
	}
	return nil
}

type importOrigin struct {
	Rel   string
	Video fileIdentity
	Subs  map[string]placedFile `json:",omitempty"` // torrent path -> library file
}

func (r FileRecord) matches(req Request, dest string) bool {
	p := req.Placement
	return r.Origin != nil && r.Path == dest && r.TitleKey == req.Title.Key() &&
		req.Hash != "" && strings.EqualFold(r.Hash, req.Hash) && r.Release == req.Release &&
		r.Origin.Rel == p.Video.Rel && sameEpisodes(r, p)
}

// Replaying keeps a file in the plan when its first import happened
// before native.json even recorded the plan. Import checks the identity.
func (im *Importer) Replaying(req Request) bool {
	dest, err := im.Destination(req.Title, req.Placement)
	if err != nil {
		return false
	}
	if rec, ok := im.store.Record(dest); ok && rec.matches(req, dest) {
		return true
	}
	tx, err := im.pending(dest)
	return err != nil || tx != nil && tx.Record.matches(req, dest)
}

// All changes to visible names are renames on the library filesystem.
// The journal describes both ends before the first rename, so the same
// operation can finish after a crash or run backwards on a returned error.
type fileRename struct {
	From, To string
	ID       fileIdentity
}

func (m fileRename) apply() error {
	if err := (placedFile{m.To, m.ID}).check(); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrExists, m.To)
	}
	if err := (placedFile{m.From, m.ID}).check(); err != nil {
		return err
	}
	return os.Rename(m.From, m.To)
}

type pendingImport struct {
	Record                 FileRecord
	Replaced               []string
	Backup, Carry, Install []fileRename
	Sources                []placedFile // move mode keeps the source until ownership is saved
}

func (im *Importer) journal(dest string) string {
	if !im.store.Persistent() {
		return ""
	}
	return fmt.Sprintf("%s.import-%x", im.store.path, sha256.Sum256([]byte(dest)))
}

func (im *Importer) pending(dest string) (*pendingImport, error) {
	path := im.journal(dest)
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var tx pendingImport
	if err := json.Unmarshal(data, &tx); err != nil {
		return nil, err
	}
	if tx.Record.Path != dest || tx.Record.Origin == nil || len(tx.Install) == 0 {
		return nil, fmt.Errorf("invalid pending import for %s", dest)
	}
	return &tx, nil
}

func (tx *pendingImport) backup(path string) error {
	id, err := identify(path)
	if err != nil {
		return err
	}
	to := filepath.Join(filepath.Dir(path), ".roarr-replaced-"+rand.Text())
	tx.Backup = append(tx.Backup, fileRename{path, to, id})
	return nil
}

func (tx *pendingImport) stage(src SourceFile, dest string, mode Mode) (string, fileIdentity, error) {
	id, err := identify(src.Path)
	if err != nil {
		return "", fileIdentity{}, err
	}
	if src.Size > 0 && src.Size != id.Size {
		return "", fileIdentity{}, fmt.Errorf("%s has %d bytes, expected %d", src.Path, id.Size, src.Size)
	}
	tmp := filepath.Join(filepath.Dir(dest), ".roarr-new-"+rand.Text())
	transfer := mode
	if mode == ModeMove {
		transfer = ModeHardlink
	}
	method, err := Transfer(src.Path, tmp, transfer)
	if err != nil {
		return "", fileIdentity{}, err
	}
	staged, err := identify(tmp)
	if err != nil {
		_ = os.Remove(tmp)
		return "", fileIdentity{}, err
	}
	tx.Install = append(tx.Install, fileRename{tmp, dest, staged})
	if mode == ModeMove && filepath.Clean(src.Path) != filepath.Clean(dest) {
		tx.Sources = append(tx.Sources, placedFile{src.Path, id})
		method = "move"
	}
	return method, staged, nil
}

func (tx *pendingImport) discard() {
	for _, m := range tx.Install {
		if (placedFile{m.From, m.ID}).check() == nil {
			_ = os.Remove(m.From)
		}
	}
}

func (tx *pendingImport) save(path string) error {
	if path == "" {
		return nil
	}
	data, err := json.Marshal(tx)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (im *Importer) commit(tx *pendingImport, replay bool) error {
	path := im.journal(tx.Record.Path)
	if !replay {
		if err := tx.save(path); err != nil {
			tx.discard()
			return err
		}
	}
	moves := slices.Concat(tx.Backup, tx.Carry, tx.Install)
	if replay {
		root := im.rootOf(tx.Record.TitleKey)
		for _, m := range moves {
			for _, p := range []string{m.From, m.To} {
				if err := InsideRoot(root, p); err != nil {
					return err
				}
			}
		}
		// The save can finish before any or all backups are discarded.
		// Never move the new video back into an already cleared backup.
		r, ok := im.store.Record(tx.Record.Path)
		if ok && r.Origin != nil && r.ImportedAt.Equal(tx.Record.ImportedAt) &&
			r.Origin.Video == tx.Record.Origin.Video && maps.Equal(r.Origin.Subs, tx.Record.Origin.Subs) {
			for _, m := range tx.Install {
				if err := (placedFile{m.To, m.ID}).check(); err != nil {
					return err
				}
			}
			tx.Record = r
			return im.cleanup(tx, path)
		}
	}
	for i, m := range moves {
		if err := m.apply(); err != nil {
			if replay {
				return err
			}
			return tx.rollback(path, moves[:i], err)
		}
	}
	if err := im.store.replaceVideo(tx.Record, tx.Replaced); err != nil {
		return tx.rollback(path, moves, fmt.Errorf("saving library.json: %w", err))
	}
	return im.cleanup(tx, path)
}

func (im *Importer) cleanup(tx *pendingImport, path string) error {
	for _, m := range tx.Backup {
		if (placedFile{m.To, m.ID}).check() == nil {
			if err := os.Remove(m.To); err != nil {
				return fmt.Errorf("removing replaced file: %w", err)
			}
		}
	}
	for _, src := range tx.Sources {
		if src.check() != nil {
			continue
		}
		if err := os.Remove(src.Path); err != nil {
			slog.Warn("import: could not remove the source", "path", src.Path, "err", err)
			if src.Path == tx.Record.Source {
				tx.Record.Method = "copy"
				if src.ID == tx.Record.Origin.Video {
					tx.Record.Method = "hardlink"
				}
				if err := im.store.Put(tx.Record); err != nil {
					return err
				}
			}
		}
	}
	if path != "" {
		return os.Remove(path)
	}
	return nil
}

func (tx *pendingImport) rollback(path string, moves []fileRename, cause error) error {
	for _, m := range slices.Backward(moves) {
		if err := (fileRename{m.To, m.From, m.ID}).apply(); err != nil {
			return errors.Join(cause, fmt.Errorf("undoing import: %w", err))
		}
	}
	tx.discard()
	if path != "" {
		return errors.Join(cause, os.Remove(path))
	}
	return cause
}
