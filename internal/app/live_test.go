package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/importer"
)

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(time.Millisecond)
	}
}

func recvFeed(t *testing.T, ch <-chan json.RawMessage) int32 {
	t.Helper()
	select {
	case b := <-ch:
		var v struct {
			N int32 `json:"n"`
		}
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		return v.N
	case <-time.After(2 * time.Second):
		t.Fatal("no value on the feed")
		return 0
	}
}

func TestFeedPollsOnlyWithSubscribers(t *testing.T) {
	var calls atomic.Int32
	f := NewFeed(func(context.Context) any {
		calls.Add(1)
		return struct{}{}
	}, 5*time.Millisecond)

	time.Sleep(30 * time.Millisecond)
	if n := calls.Load(); n != 0 {
		t.Fatalf("polled %d times with no subscriber", n)
	}

	_, ch, cancel := f.Subscribe()
	waitUntil(t, func() bool { return calls.Load() > 0 })
	recvFeed(t, ch)
	cancel()

	time.Sleep(20 * time.Millisecond)
	base := calls.Load()
	time.Sleep(60 * time.Millisecond)
	if n := calls.Load(); n != base {
		t.Fatalf("polled %d more times after the last subscriber left", n-base)
	}
}

func TestFeedSendsOnlyChanges(t *testing.T) {
	var n atomic.Int32
	f := NewFeed(func(context.Context) any {
		return struct {
			N int32 `json:"n"`
		}{n.Load()}
	}, 5*time.Millisecond)

	_, ch, cancel := f.Subscribe()
	defer cancel()
	if got := recvFeed(t, ch); got != 0 {
		t.Fatalf("first value = %d, want 0", got)
	}

	n.Store(1)
	if got := recvFeed(t, ch); got != 1 {
		t.Fatalf("changed value = %d, want 1", got)
	}

	select {
	case b := <-ch:
		t.Fatalf("unchanged value sent again: %s", b)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestVerifyFeedWithTiedAddedTimes(t *testing.T) {
	a := testApp(t, &Clients{})
	added := time.Unix(1700000000, 0).UTC()
	a.Verify = &Verification{app: a, recs: map[string]*VerifyRecord{
		"a": {Hash: "a", Added: added.Add(-time.Second), State: "pending"},
		"d": {Hash: "d", Added: added, State: "pending"},
		"c": {Hash: "c", Added: added, State: "pending"},
		"b": {Hash: "b", Added: added, State: "pending"},
	}}
	f := newVerifyFeed(a)
	// Drive poll synchronously so the timer cannot add an extra poll.
	sub := &feedSub{ch: make(chan json.RawMessage, 1)}
	f.subs[sub] = struct{}{}
	var polls, sends, bytes int
	poll := func() json.RawMessage {
		polls++
		f.poll(t.Context())
		select {
		case b := <-sub.ch:
			sends++
			bytes += len(b)
			return b
		default:
			return nil
		}
	}

	if poll() == nil {
		t.Fatal("missing initial verification list")
	}
	// Force a fresh sort each time. A new revision can encode to the same bytes.
	for range 100 {
		a.Verify.update("b", func(r *VerifyRecord) { r.State = "pending" })
		poll()
	}
	a.Verify.update("b", func(r *VerifyRecord) { r.State = "checking" })
	changed := poll()
	t.Logf("%d polls, %d sends, %d bytes", polls, sends, bytes)
	if sends != 2 {
		t.Errorf("got %d sends, want only the initial list and the state change", sends)
	}
	var msg verifyMessage
	if err := json.Unmarshal(changed, &msg); err != nil {
		t.Fatal(err)
	}
	var hashes []string
	for _, item := range msg.Items {
		hashes = append(hashes, item.Hash)
	}
	if !slices.Equal(hashes, []string{"b", "c", "d", "a"}) || msg.Items[0].State != "checking" {
		t.Fatalf("want b (checking), c, d, a, got %s", changed)
	}
}

func TestVerifyFeedReusesOnlyCurrentRecords(t *testing.T) {
	t.Setenv("VERIFY_MEDIA", "")
	a := testApp(t, &Clients{})
	v := newVerification(a, t.TempDir())
	v.tools.FFprobe = "ffprobe"
	a.Verify = v
	f := newVerifyFeed(a)
	load := f.load
	loads := 0
	f.load = func(ctx context.Context) (any, func() bool) {
		loads++
		return load(ctx)
	}
	poll := func(wantLoad bool) {
		t.Helper()
		before := loads
		f.poll(t.Context())
		want, err := json.Marshal(verifyMessage{Type: "verify", Enabled: v.Enabled(), Items: v.Records(0, 0)})
		if err != nil || !bytes.Equal(f.value, want) {
			t.Fatalf("want %s, got %s (err %v)", want, f.value, err)
		}
		if (loads != before) != wantLoad {
			t.Fatalf("want load = %v, got %d loads", wantLoad, loads-before)
		}
	}
	poll(true)
	poll(false)
	q := []arr.QueueRecord{{DownloadID: "ABC", EpisodeID: 1}}
	v.learn("sonarr", q)
	poll(true)
	q[0].EpisodeID = 2
	v.learn("sonarr", q)
	poll(true)
	if err := json.Unmarshal([]byte(`{"series":{"tvdbId":7}}`), &q[0]); err != nil {
		t.Fatal(err)
	}
	v.learn("sonarr", q)
	poll(true)
	q[0].Status, q[0].OutputPath = "completed", filepath.Join(t.TempDir(), "fake.exe")
	writeLib(t, q[0].OutputPath)
	v.learn("sonarr", q)
	v.prune()
	poll(false) // seen and outputPath are private
	if r, err := v.Recheck(t.Context(), "abc"); err != nil || !r.Failed() {
		t.Fatalf("recheck = %+v, %v", r, err)
	}
	poll(true)
	if r, err := v.Regrab(t.Context(), "abc", false); !errors.Is(err, ErrNotConfigured) || r.Regrab == nil {
		t.Fatalf("regrab = %+v, %v", r, err)
	}
	poll(true)
	if _, err := v.Dismiss("ABC"); err != nil {
		t.Fatal(err)
	}
	poll(true)
	v.update("abc", func(r *VerifyRecord) { r.Added = time.Now().Add(-31 * 24 * time.Hour) })
	poll(true)
	v.prune()
	poll(true)

	v.learn("radarr", []arr.QueueRecord{{DownloadID: "movie"}})
	poll(true)
	var movie arr.QueueRecord
	if err := json.Unmarshal([]byte(`{"downloadId":"movie","movie":{"tmdbId":9}}`), &movie); err != nil {
		t.Fatal(err)
	}
	v.learn("radarr", []arr.QueueRecord{movie})
	poll(true)

	// Hold the worker so the native insert is visible before any state update.
	v.sem <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := v.beforeImport(ctx, importer.Candidate{Hash: "native"}); !errors.Is(err, importer.ErrRetryLater) {
		t.Fatal(err)
	}
	<-v.sem
	poll(true)
	if _, err := a.Settings.Update(func(s *config.Settings) { s.Verify.Enabled = ptr(false) }); err != nil {
		t.Fatal(err)
	}
	poll(true)
	poll(false)
}

func TestFeedRetriesUnpublishedValuesOnReconnect(t *testing.T) {
	var calls atomic.Int32
	f := newFeed(func(context.Context) (any, func() bool) {
		current := func() bool { return true }
		n := calls.Add(1)
		if n == 1 {
			return make(chan int), current // cannot encode
		}
		return struct{ N int32 }{n}, current
	}, time.Hour)
	f.poll(t.Context())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if f.poll(ctx) || f.value != nil {
		t.Fatal("cancelled poll published a value")
	}
	_, ch, stop := f.Subscribe()
	if got := recvFeed(t, ch); got != 3 {
		t.Fatalf("got poll %d, want the third", got)
	}
	stop()
	first, _, stop := f.Subscribe()
	defer stop()
	if string(first) != `{"N":3}` {
		t.Fatalf("reconnect got %s", first)
	}
}

func TestFeedKickPollsNow(t *testing.T) {
	var n atomic.Int32
	f := NewFeed(func(context.Context) any {
		return struct {
			N int32 `json:"n"`
		}{n.Load()}
	}, time.Hour)

	_, ch, cancel := f.Subscribe()
	defer cancel()
	if got := recvFeed(t, ch); got != 0 {
		t.Fatalf("first value = %d, want 0", got)
	}

	n.Store(1)
	f.Kick()
	if got := recvFeed(t, ch); got != 1 {
		t.Fatalf("value after Kick = %d, want 1", got)
	}
}

func TestFeedLatestWins(t *testing.T) {
	var calls atomic.Int32
	f := NewFeed(func(context.Context) any {
		n := calls.Add(1)
		return struct {
			N int32 `json:"n"`
		}{n}
	}, time.Millisecond)

	_, ch, cancel := f.Subscribe()
	defer cancel()

	// Nobody reads, so a blocking feed would stop polling. Reaching 20 means
	// the slot kept being replaced instead.
	waitUntil(t, func() bool { return calls.Load() >= 20 })
	if got := recvFeed(t, ch); got < 10 {
		t.Fatalf("slow subscriber kept value %d after %d polls, want a recent one", got, calls.Load())
	}
}
