package app

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestFeedPollsOnlyWithSubscribers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		f := NewFeed(func(context.Context) any {
			calls++
			return calls
		}, time.Minute)

		time.Sleep(time.Minute)
		if calls != 0 {
			t.Fatalf("polled %d times before subscribe", calls)
		}
		_, ch, cancel := f.Subscribe()
		synctest.Wait()
		// Leave the initial value unread. The next poll must replace it.
		time.Sleep(time.Minute)
		synctest.Wait()
		cancel()
		select {
		case b := <-ch:
			if string(b) != "2" {
				t.Fatalf("slow subscriber got %s, want 2", b)
			}
		default:
			t.Fatal("subscriber received no update")
		}
		time.Sleep(2 * time.Minute)
		if calls != 2 {
			t.Fatalf("got %d polls, want just the initial and periodic polls", calls)
		}
	})
}

func TestFeedKickPollsNow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		value := 0
		f := NewFeed(func(context.Context) any { return value }, time.Hour)
		_, ch, cancel := f.Subscribe()
		defer cancel()
		synctest.Wait()
		if len(ch) != 1 || string(<-ch) != "0" {
			t.Fatal("missing initial value")
		}
		f.Kick()
		synctest.Wait()
		if len(ch) != 0 {
			t.Fatal("unchanged value sent again")
		}
		value = 1
		f.Kick()
		synctest.Wait()
		if len(ch) != 1 || string(<-ch) != "1" {
			t.Fatal("kick did not send the new value immediately")
		}
	})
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
