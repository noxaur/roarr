package extract

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dsnet/compress/bzip2"
	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
)

type entry struct {
	name string
	body string
	mode fs.FileMode
	size uint64 // a ZIP header size that lies, when set
}

func makeZip(t *testing.T, p string, entries []entry) {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.mode != 0 {
			h.SetMode(e.mode)
		}
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte(e.body))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	for _, e := range entries {
		if e.size != 0 {
			b = lieAboutSize(t, b, e.name, e.size)
		}
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func lieAboutSize(t *testing.T, b []byte, name string, size uint64) []byte {
	t.Helper()
	sig := []byte{'P', 'K', 1, 2}
	for i := bytes.Index(b, sig); i >= 0; {
		nameLen := int(b[i+28]) | int(b[i+29])<<8
		if string(b[i+46:i+46+nameLen]) == name {
			s := uint32(size)
			b[i+24], b[i+25], b[i+26], b[i+27] = byte(s), byte(s>>8), byte(s>>16), byte(s>>24)
			return b
		}
		j := bytes.Index(b[i+4:], sig)
		if j < 0 {
			break
		}
		i += 4 + j
	}
	t.Fatalf("entry %s not found", name)
	return nil
}

func compressionWriter(t *testing.T, f *os.File, compress string) (io.Writer, func() error) {
	t.Helper()
	var w io.Writer = f
	var close func() error
	switch compress {
	case "":
	case "gz":
		z := gzip.NewWriter(f)
		w, close = z, z.Close
	case "bz2":
		z, err := bzip2.NewWriter(f, &bzip2.WriterConfig{Level: bzip2.DefaultCompression})
		if err != nil {
			t.Fatal(err)
		}
		w, close = z, z.Close
	case "xz":
		z, err := xz.NewWriter(f)
		if err != nil {
			t.Fatal(err)
		}
		w, close = z, z.Close
	case "zst":
		z, err := zstd.NewWriter(f)
		if err != nil {
			t.Fatal(err)
		}
		w, close = z, z.Close
	default:
		t.Fatalf("unknown compression %q", compress)
	}
	return w, close
}

func makeTar(t *testing.T, p string, entries []entry, compress string) {
	t.Helper()
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w, close := compressionWriter(t, f, compress)
	tw := tar.NewWriter(w)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: int64(e.mode.Perm()), Size: int64(len(e.body)), Typeflag: tar.TypeReg}
		if e.mode&fs.ModeSymlink != 0 {
			h.Typeflag, h.Linkname, h.Size = tar.TypeSymlink, e.body, 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if close != nil {
		if err := close(); err != nil {
			t.Fatal(err)
		}
	}
}

func makeCompressed(t *testing.T, p, body, compress string) {
	t.Helper()
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w, close := compressionWriter(t, f, compress)
	if _, err := w.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := close(); err != nil {
		t.Fatal(err)
	}
}

func copyFixture(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", src))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func unpackNames(t *testing.T, archive, dir string) ([]string, error) {
	t.Helper()
	st, err := os.Stat(archive)
	if err != nil {
		t.Fatal(err)
	}
	return Unpack(context.Background(), archive, dir, UnpackLimit(st.Size()))
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func sorted(s []string) []string {
	s = slices.Clone(s)
	slices.Sort(s)
	return s
}

func TestUnpackArchiveFormats(t *testing.T) {
	files := []entry{
		{name: "Film/film.mkv", body: "video"},
		{name: "Film/film.en.srt", body: "sub"},
		{name: "Film/readme.nfo", body: "nfo"},
	}
	cases := []struct {
		name  string
		write func(t *testing.T, p string)
	}{
		{"film.zip", func(t *testing.T, p string) { makeZip(t, p, files) }},
		{"film.tar", func(t *testing.T, p string) { makeTar(t, p, files, "") }},
		{"film.tar.gz", func(t *testing.T, p string) { makeTar(t, p, files, "gz") }},
		{"film.tgz", func(t *testing.T, p string) { makeTar(t, p, files, "gz") }},
		{"film.tar.bz2", func(t *testing.T, p string) { makeTar(t, p, files, "bz2") }},
		{"film.tbz2", func(t *testing.T, p string) { makeTar(t, p, files, "bz2") }},
		{"film.tar.xz", func(t *testing.T, p string) { makeTar(t, p, files, "xz") }},
		{"film.txz", func(t *testing.T, p string) { makeTar(t, p, files, "xz") }},
		{"film.tar.zst", func(t *testing.T, p string) { makeTar(t, p, files, "zst") }},
		{"film.7z", func(t *testing.T, p string) { copyFixture(t, "film.7z", p) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			arc := filepath.Join(dir, c.name)
			c.write(t, arc)
			out := filepath.Join(dir, "out")
			names, err := unpackNames(t, arc, out)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"Film/film.en.srt", "Film/film.mkv"}
			if !slices.Equal(sorted(names), want) {
				t.Fatalf("unpacked %v, want %v", sorted(names), want)
			}
			if got := readFile(t, filepath.Join(out, "Film", "film.mkv")); got != "video" {
				t.Errorf("video = %q", got)
			}
			if got := readFile(t, filepath.Join(out, "Film", "film.en.srt")); got != "sub" {
				t.Errorf("subtitle = %q", got)
			}
			if _, err := os.Stat(filepath.Join(out, "Film", "readme.nfo")); err == nil {
				t.Error("a non-video file was unpacked")
			}
		})
	}
}

// The RAR fixtures are the two volumes of the RAR5 archive in
// github.com/mholt/archives testdata, with its entry renamed to film.mkv
// (video) or film.srt (subtitle) and the header CRC fixed after the rename.
func TestUnpackRar(t *testing.T) {
	for _, style := range []struct{ name, first, second string }{
		{"new", "Film.part01.rar", "Film.part02.rar"},
		{"old", "Film.rar", "Film.r00"},
		{"old with part number", "Film.part01.rar", "Film.part01.r00"},
		{"uppercase", "Film.RAR", "Film.R00"},
	} {
		t.Run(style.name, func(t *testing.T) {
			dir := t.TempDir()
			arc := filepath.Join(dir, style.first)
			copyFixture(t, "rar-video.part01.rar", arc)
			copyFixture(t, "rar-video.part02.rar", filepath.Join(dir, style.second))
			if got, err := SetSize(arc); err != nil || got != 1024+278 {
				t.Fatalf("SetSize = %d, %v", got, err)
			}
			names, err := unpackNames(t, arc, filepath.Join(dir, "out"))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(names, []string{"film.mkv"}) {
				t.Fatalf("unpacked %v", names)
			}
			if got := readFile(t, filepath.Join(dir, "out", "film.mkv")); len(got) != 8895 {
				t.Errorf("video has %d bytes, want 8895", len(got))
			}
		})
	}
}

func TestOldRarVolumeRollover(t *testing.T) {
	dir := t.TempDir()
	for _, ext := range []string{"R98", "R99", "S00", "S01"} {
		if err := os.WriteFile(filepath.Join(dir, "Film."+ext), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := SetSize(filepath.Join(dir, "Film.R98")); err != nil || got != 4 {
		t.Fatalf("SetSize across R99 = %d, %v, want 4", got, err)
	}
}

func TestUnpackRarSubtitle(t *testing.T) {
	dir := t.TempDir()
	arc := filepath.Join(dir, "Film.part01.rar")
	copyFixture(t, "rar-sub.part01.rar", arc)
	copyFixture(t, "rar-sub.part02.rar", filepath.Join(dir, "Film.part02.rar"))
	names, err := unpackNames(t, arc, filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names, []string{"film.srt"}) {
		t.Fatalf("unpacked %v", names)
	}
}

// The 7z fixtures were written with py7zr 1.1.4. The multi-volume one was
// written through multivolumefile with volume=64 and its .0001 ... names
// renamed to .001 ... for the split naming roarr reads.
func TestUnpackSplit7z(t *testing.T) {
	dir := t.TempDir()
	arc := filepath.Join(dir, "Film.7z.001")
	for i, name := range []string{"Film.7z.001", "Film.7z.002", "Film.7z.003", "Film.7z.004"} {
		copyFixture(t, []string{"film-multi.7z.001", "film-multi.7z.002", "film-multi.7z.003", "film-multi.7z.004"}[i], filepath.Join(dir, name))
	}
	if got, err := SetSize(arc); err != nil || got != 222 {
		t.Fatalf("SetSize = %d, %v", got, err)
	}
	names, err := unpackNames(t, arc, filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Film/film.en.srt", "Film/film.mkv"}
	if !slices.Equal(sorted(names), want) {
		t.Fatalf("unpacked %v, want %v", sorted(names), want)
	}
	if got := readFile(t, filepath.Join(dir, "out", "Film", "film.mkv")); got != "video" {
		t.Errorf("video = %q", got)
	}
}

func TestUnpackSingleFileCompression(t *testing.T) {
	for _, compress := range []string{"gz", "bz2", "xz", "zst"} {
		t.Run(compress, func(t *testing.T) {
			dir := t.TempDir()
			arc := filepath.Join(dir, "Movie.mkv."+compress)
			makeCompressed(t, arc, "video", compress)
			out := filepath.Join(dir, "out")
			names, err := unpackNames(t, arc, out)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(names, []string{"Movie.mkv"}) {
				t.Fatalf("unpacked %v", names)
			}
			if got := readFile(t, filepath.Join(out, "Movie.mkv")); got != "video" {
				t.Errorf("video = %q", got)
			}
			other := filepath.Join(dir, "readme.txt."+compress)
			makeCompressed(t, other, "text", compress)
			names, err = unpackNames(t, other, filepath.Join(dir, "other"))
			if err != nil || len(names) != 0 {
				t.Fatalf("readme: %v, %v", names, err)
			}
		})
	}
}

func TestUnpackSafeEntriesOnly(t *testing.T) {
	dir := t.TempDir()
	arc := filepath.Join(dir, "Movie.2010.1080p.zip")
	makeZip(t, arc, []entry{
		{name: "Movie.2010.1080p/Movie.2010.1080p.mkv", body: "video"},
		{name: "Movie.2010.1080p/Subs/English.srt", body: "sub"},
		{name: `Movie.2010.1080p\Win.Path.mkv`, body: "win"},
		{name: "../escape.mkv", body: "x"},
		{name: "a/../../escape2.mkv", body: "x"},
		{name: "/abs.mkv", body: "x"},
		{name: "C:/drive.mkv", body: "x"},
		{name: "run.exe", body: "x"},
		{name: "readme.nfo", body: "x"},
		{name: "link.mkv", body: "/etc/passwd", mode: fs.ModeSymlink | 0o777},
	})
	out := filepath.Join(dir, "dl", UnpackDir("ABCDEF0123456789"))
	names, err := unpackNames(t, arc, out)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Movie.2010.1080p/Movie.2010.1080p.mkv", "Movie.2010.1080p/Subs/English.srt", "Movie.2010.1080p/Win.Path.mkv"}
	if !slices.Equal(sorted(names), want) {
		t.Fatalf("unpacked %v, want %v", sorted(names), want)
	}
	for _, p := range []string{filepath.Join(dir, "escape.mkv"), filepath.Join(dir, "dl", "escape.mkv"), filepath.Join(dir, "dl", "escape2.mkv"), "/abs.mkv", filepath.Join(out, "link.mkv")} {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("%s was written", p)
		}
	}
	if !strings.HasPrefix(filepath.Base(out), ".roarr-unpacked-abcdef012345") {
		t.Fatalf("unpack folder %s", out)
	}
	if err := os.WriteFile(filepath.Join(out, "Movie.2010.1080p", "Movie.2010.1080p.mkv"), []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if again, err := unpackNames(t, arc, out); err != nil || len(again) != 3 {
		t.Fatalf("second pass: %v %v", again, err)
	}
	if got := readFile(t, filepath.Join(out, "Movie.2010.1080p", "Movie.2010.1080p.mkv")); got != "stale" {
		t.Error("the second pass overwrote an unpacked file")
	}
}

func TestUnpackSizeLimit(t *testing.T) {
	if got := UnpackLimit(1 << 20); got != 66<<20 {
		t.Fatalf("1 MiB archive has a %d byte allowance, want 66 MiB", got)
	}
	dir := t.TempDir()
	arc := filepath.Join(dir, "bomb.zip")
	big := strings.Repeat("0", 1<<20) // compresses to almost nothing
	makeZip(t, arc, []entry{{name: "a.mkv", body: "small"}, {name: "b.mkv", body: big}})
	out := filepath.Join(dir, "out")
	if _, err := Unpack(context.Background(), arc, out, 1000); !errors.Is(err, ErrArchiveTooLarge) {
		t.Fatalf("got %v, want ErrArchiveTooLarge", err)
	}
	if _, err := os.Stat(filepath.Join(out, "a.mkv")); err == nil {
		t.Fatal("files of a refused archive stay")
	}
	// The header claims 10 bytes; the data is 1 MiB.
	liar := filepath.Join(dir, "liar.zip")
	makeZip(t, liar, []entry{{name: "c.mkv", body: big, size: 10}})
	if _, err := Unpack(context.Background(), liar, filepath.Join(dir, "out2"), 1000); err == nil {
		t.Fatal("an entry larger than its header was unpacked")
	}
	if _, err := os.Stat(filepath.Join(dir, "out2", "c.mkv")); err == nil {
		t.Fatal("the lying entry was written")
	}
	gz := filepath.Join(dir, "big.mkv.gz")
	makeCompressed(t, gz, big, "gz")
	if _, err := Unpack(context.Background(), gz, filepath.Join(dir, "out3"), 1000); !errors.Is(err, ErrArchiveTooLarge) {
		t.Fatalf("got %v, want ErrArchiveTooLarge", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out3", "big.mkv")); err == nil {
		t.Fatal("the oversized single file was written")
	}
}

func TestUnpackEntryLimit(t *testing.T) {
	dir := t.TempDir()
	arc := filepath.Join(dir, "many.zip")
	entries := []entry{{name: "a.mkv", body: "x"}}
	for i := 0; i < maxArchiveEntries; i++ {
		entries = append(entries, entry{name: fmt.Sprintf("f%04d.nfo", i)})
	}
	makeZip(t, arc, entries)
	out := filepath.Join(dir, "out")
	if _, err := Unpack(context.Background(), arc, out, UnpackLimit(1<<20)); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("got %v, want the entry limit error", err)
	}
	if _, err := os.Stat(filepath.Join(out, "a.mkv")); err == nil {
		t.Fatal("a file of a refused archive stays")
	}
}

func TestUnpackRefusesLinkedFolder(t *testing.T) {
	dir := t.TempDir()
	arc := filepath.Join(dir, "a.zip")
	makeZip(t, arc, []entry{{name: "a.mkv", body: "x"}})
	outside := filepath.Join(dir, "outside")
	_ = os.Mkdir(outside, 0o755)
	link := filepath.Join(dir, UnpackDir("h"))
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Unpack(context.Background(), arc, link, 1<<20); err == nil {
		t.Fatal("unpacked through a link")
	}
	if _, err := os.Stat(filepath.Join(outside, "a.mkv")); err == nil {
		t.Fatal("file written through a link")
	}
}

func TestArchiveKinds(t *testing.T) {
	for name, want := range map[string][2]bool{
		"x.zip":            {true, false},
		"x.ZIP.!qB":        {true, false},
		"x.rar":            {true, false},
		"x.part01.rar":     {true, false},
		"x.part02.rar":     {false, true},
		"x.r00":            {false, true},
		"x.r01":            {false, true},
		"x.s00":            {false, true},
		"x.S01.!qB":        {false, true},
		"x.Z99":            {false, true},
		"x.7z":             {true, false},
		"x.7z.001":         {true, false},
		"x.7z.002":         {false, true},
		"x.tar":            {true, false},
		"x.tar.gz":         {true, false},
		"x.tgz":            {true, false},
		"x.tar.bz2":        {true, false},
		"x.tbz2":           {true, false},
		"x.tar.xz":         {true, false},
		"x.txz":            {true, false},
		"x.tar.zst":        {true, false},
		"x.gz":             {true, false},
		"x.bz2":            {true, false},
		"x.xz":             {true, false},
		"x.zst":            {true, false},
		"x.mkv":            {false, false},
		"x.r":              {false, false},
		"x.part01.rar.!qB": {true, false},
		"x.part02.rar.!qB": {false, true},
		"x.7z.001.!qB":     {true, false},
		"x.7z.002.!qB":     {false, true},
		"x.r00.!qB":        {false, true},
	} {
		if got := [2]bool{IsArchive(name), IsVolume(name)}; got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}
