package transcode

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMalformedQueueIsKeptAside(t *testing.T) {
	for name, bad := range map[string]string{
		"truncated":  `{"jobs":[{"path":"recover.mkv","state":"queued"}],`,
		"null job":   `{"jobs":[{"path":"recover.mkv","state":"queued"},null]}`,
		"null state": `null`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "transcode.json")
			if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
				t.Fatal(err)
			}
			m := New(&fakeRunner{}, testTools, dir)
			m.SetPaused(true)
			if st := New(&fakeRunner{}, testTools, dir).Status(); !st.Paused || len(st.Jobs) != 0 {
				t.Fatalf("replacement state = %+v", st)
			}
			files, err := filepath.Glob(path + ".corrupt-*")
			if err != nil || len(files) != 1 {
				t.Fatalf("expected a saved copy of the damaged queue, got %v, %v", files, err)
			}
			if b, err := os.ReadFile(files[0]); err != nil || string(b) != bad {
				t.Fatalf("saved copy = %q, %v", b, err)
			}
		})
	}
}

func TestUnreadableQueueCannotBeReplaced(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcode.json")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	m := New(&fakeRunner{}, testTools, dir)
	m.SetOptions(Options{Enabled: true})
	if err := m.SubmitHistory([]Item{{Path: "/movie.mkv"}}); err == nil {
		t.Error("accepted history despite unreadable queue")
	}
	if m.Status().Error == "" {
		t.Error("missing read error")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"jobs":null,"bytesSaved":123}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m.SetPaused(true)
	if st := New(&fakeRunner{}, testTools, dir).Status(); st.BytesSaved != 123 || st.Error != "" {
		t.Errorf("original queue was replaced or not loaded: %+v", st)
	}
}

func TestPausedJobSurvivesUnavailableLibrary(t *testing.T) {
	f := &fakeRunner{}
	m, _, path := setup(t, f, 1000, probeJSON("hevc", 100, 1, 0, 0, ""))
	m.SetPaused(true)
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if _, err := os.Stat(path); !os.IsPermission(err) {
		t.Skip("cannot simulate an inaccessible library")
	}
	again := restart(m, f)
	if st := again.Status(); !st.Paused || st.Counts.Queued != 1 {
		t.Fatalf("lost the paused job during recovery: %+v", st)
	}
}

func TestQueueSaveFailureDefersConversionAndRetriesPause(t *testing.T) {
	for _, failure := range []string{"write", "rename"} {
		t.Run(failure, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(t.TempDir(), "film.mkv")
			if err := os.WriteFile(path, make([]byte, 1000), 0o644); err != nil {
				t.Fatal(err)
			}
			f := &fakeRunner{outSize: 300, outProbe: probeJSON("av1", 100, 1, 0, 0, ""), probes: map[string][]byte{path: probeJSON("hevc", 100, 1, 0, 0, "")}}
			m := New(f, testTools, dir)
			m.SetOptions(Options{Enabled: true, Concurrency: 1})
			m.enc = EncSVT
			block := m.path
			if failure == "write" {
				block += ".tmp"
			}
			if err := os.Mkdir(block, 0o700); err != nil {
				t.Fatal(err)
			}
			if m.Submit(Item{Path: path}) {
				t.Error("submission acknowledged before saving")
			}
			if err := m.SubmitHistory([]Item{{Path: path}}); err == nil {
				t.Error("acknowledged unsaved path to the history poller")
			}
			m.startReady(t.Context())
			m.workers.Wait()
			if st := m.Status(); st.Error == "" || st.Counts.Queued != 1 || len(f.ran) != 0 || size(t, path) != 1000 {
				t.Fatalf("job ran without a durable queue entry: %+v", st)
			}
			m.SetPaused(true)
			if st := m.Status(); st.Error == "" || !st.Paused {
				t.Errorf("no warning for unsaved pause: %+v", st)
			}
			if err := os.Remove(block); err != nil {
				t.Fatal(err)
			}
			m.startReady(t.Context())
			if st := New(f, testTools, dir).Status(); !st.Paused || st.Counts.Queued != 1 || m.Status().Error != "" {
				t.Fatalf("retry did not persist the held queue: %+v", st)
			}
			m.SetPaused(false)
			m.startReady(t.Context())
			m.workers.Wait()
			if st := New(f, testTools, dir).Status(); st.Counts.Done != 1 || st.Paused || size(t, path) != 300 {
				t.Fatalf("conversion after retry: %+v", st)
			}
		})
	}
}
