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
	return identityOf(st), nil
}

func identityOf(st os.FileInfo) fileIdentity {
	stat := st.Sys().(*syscall.Stat_t)
	return fileIdentity{uint64(stat.Dev), uint64(stat.Ino), st.Size(), st.ModTime().UnixNano()}
}

// Converted follows the exact input and output of a successful native
// conversion, even when a subtitle arrives after the video changed inode.
func (s *Store) Converted(path string, before, after os.FileInfo) error {
	r, ok := s.Record(path)
	if !ok || r.Path != path || r.Origin == nil || r.Origin.Video != identityOf(before) {
		return nil
	}
	id := identityOf(after)
	if err := (placedFile{path, id}).check(); err != nil {
		return err
	}
	origin := *r.Origin
	origin.Video = id
	r.Origin, r.Size = &origin, id.Size
	return s.Put(r)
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
	Sources                map[string]placedFile // move sources by torrent path

	journal  string
	scratch  placedFile
	reserved map[string]bool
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
	tx := pendingImport{journal: path}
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

// A crash during a long copy must not strand a payload. Register the
// private directory before copying and keep it registered through rollback.
func (tx *pendingImport) prepare(dest string) error {
	if tx.scratch.Path != "" {
		return nil
	}
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if tx.journal != "" {
		old := pendingImport{journal: tx.journal}
		if err := old.loadStage(); err == nil {
			if err := old.discard(dir); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	path, err := os.MkdirTemp(dir, ".roarr-stage-")
	if err != nil {
		return err
	}
	st, err := os.Lstat(path)
	if err == nil {
		tx.scratch = placedFile{path, identityOf(st)}
		if tx.journal != "" {
			err = writeJournal(tx.journal+".stage", tx.scratch)
		}
	}
	if err != nil {
		_ = os.Remove(path)
		tx.scratch = placedFile{}
	}
	return err
}

func (tx *pendingImport) stage(src SourceFile, dest string, mode Mode) (string, fileIdentity, error) {
	id, err := identify(src.Path)
	if err != nil {
		return "", fileIdentity{}, err
	}
	if src.Size > 0 && src.Size != id.Size {
		return "", fileIdentity{}, fmt.Errorf("%s has %d bytes, expected %d", src.Path, id.Size, src.Size)
	}
	if err := tx.prepare(dest); err != nil {
		return "", fileIdentity{}, err
	}
	tmp := filepath.Join(tx.scratch.Path, rand.Text())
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
		if tx.Sources == nil {
			tx.Sources = map[string]placedFile{}
		}
		tx.Sources[src.Rel] = placedFile{src.Path, id}
		method = "move"
	}
	return method, staged, nil
}

func (tx *pendingImport) loadStage() error {
	data, err := os.ReadFile(tx.journal + ".stage")
	if err != nil {
		return err
	}
	return json.Unmarshal(data, &tx.scratch)
}

func (tx *pendingImport) discard(dir string) error {
	stage := tx.scratch
	if stage.Path == "" {
		return nil
	}
	if filepath.Dir(stage.Path) != dir || !strings.HasPrefix(filepath.Base(stage.Path), ".roarr-stage-") {
		return fmt.Errorf("unexpected staging directory %s", stage.Path)
	}
	if st, err := os.Lstat(stage.Path); err == nil {
		if id := identityOf(st); !st.IsDir() || id.Device != stage.ID.Device || id.Inode != stage.ID.Inode {
			return fmt.Errorf("staging directory changed: %s", stage.Path)
		}
		if err := os.RemoveAll(stage.Path); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tx.scratch = placedFile{}
	if tx.journal != "" {
		return os.Remove(tx.journal + ".stage")
	}
	return nil
}

func writeJournal(path string, value any) error {
	if path == "" {
		return nil
	}
	data, err := json.Marshal(value)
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

func (im *Importer) commit(tx *pendingImport, replay *Placement) error {
	if replay == nil {
		if err := writeJournal(tx.journal, tx); err != nil {
			return errors.Join(err, tx.discard(filepath.Dir(tx.Record.Path)))
		}
	}
	moves := slices.Concat(tx.Backup, tx.Carry, tx.Install)
	if replay != nil {
		root := im.rootOf(tx.Record.TitleKey)
		for _, m := range moves {
			for _, p := range []string{m.From, m.To} {
				if err := InsideRoot(root, p); err != nil {
					return err
				}
			}
		}
		// Check the replacement before touching a restored original.
		for _, m := range tx.Install {
			if (placedFile{m.From, m.ID}).check() != nil {
				if err := (placedFile{m.To, m.ID}).check(); err != nil {
					return err
				}
			}
		}
		if tx.Install[0].To != tx.Record.Path {
			if err := (placedFile{tx.Record.Path, tx.Record.Origin.Video}).check(); err != nil {
				return ErrVideoReplaced
			}
		}
		if err := tx.loadStage(); err != nil {
			return err
		}
		// qBittorrent can finish the pack and rename the download while
		// roarr is stopped. A matching name isn't enough to remove it.
		relocate := func(f SourceFile) {
			src, ok := tx.Sources[f.Rel]
			if !ok || src.Path == f.Path || !errors.Is(src.check(), os.ErrNotExist) {
				return
			}
			if current := (placedFile{f.Path, src.ID}); current.check() == nil {
				tx.Sources[f.Rel] = current
			}
		}
		relocate(replay.Video)
		for _, sub := range replay.Subtitles {
			relocate(sub.File)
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
			return im.cleanup(tx)
		}
	}
	for i, m := range moves {
		if err := m.apply(); err != nil {
			if replay != nil {
				return err
			}
			return tx.rollback(moves[:i], err)
		}
	}
	if err := im.store.replaceVideo(tx.Record, tx.Replaced); err != nil {
		return tx.rollback(moves, fmt.Errorf("saving library.json: %w", err))
	}
	return im.cleanup(tx)
}

func (im *Importer) cleanup(tx *pendingImport) error {
	for _, m := range tx.Backup {
		if (placedFile{m.To, m.ID}).check() == nil {
			if err := os.Remove(m.To); err != nil {
				return fmt.Errorf("removing replaced file: %w", err)
			}
		}
	}
	for rel, src := range tx.Sources {
		if src.check() != nil {
			continue
		}
		if err := os.Remove(src.Path); err != nil {
			slog.Warn("import: could not remove the source", "path", src.Path, "err", err)
			if rel == tx.Record.Origin.Rel {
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
	return tx.retire()
}

// Unpublish the rename list before deleting staged files. Otherwise a
// restart could back up a restored original with no replacement left.
func (tx *pendingImport) retire() error {
	if tx.journal != "" {
		if err := os.Remove(tx.journal); err != nil {
			return err
		}
	}
	return tx.discard(filepath.Dir(tx.Record.Path))
}

func (tx *pendingImport) rollback(moves []fileRename, cause error) error {
	for _, m := range slices.Backward(moves) {
		if err := (fileRename{m.To, m.From, m.ID}).apply(); err != nil {
			return errors.Join(cause, fmt.Errorf("undoing import: %w", err))
		}
	}
	return errors.Join(cause, tx.retire())
}
