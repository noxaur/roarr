package app

import (
	"context"
	"encoding/json"
	"slices"
	"sync/atomic"
	"testing"
	"time"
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
	for range 100 {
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
