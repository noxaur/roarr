package app

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"
)

const feedTimeout = 10 * time.Second

// Feed polls one JSON value while at least one subscriber watches, and sends
// the latest value only when it changes.
type Feed struct {
	load     func(context.Context) (any, func() bool)
	interval time.Duration

	mu      sync.Mutex
	value   json.RawMessage
	current func() bool
	subs    map[*feedSub]struct{}
	stop    context.CancelFunc
	kick    chan struct{}
}

type feedSub struct {
	ch chan json.RawMessage
}

// NewFeed polls load every interval while the feed has subscribers.
func NewFeed(load func(context.Context) any, interval time.Duration) *Feed {
	return newFeed(func(ctx context.Context) (any, func() bool) { return load(ctx), nil }, interval)
}

// A load may also return a cheap check that its value is still current.
func newFeed(load func(context.Context) (any, func() bool), interval time.Duration) *Feed {
	return &Feed{load: load, interval: interval, subs: map[*feedSub]struct{}{}, kick: make(chan struct{}, 1)}
}

// Subscribe returns the latest value (nil before the first poll), every later
// change, and a cancel that stops the poll loop once the last subscriber is
// gone.
func (f *Feed) Subscribe() (json.RawMessage, <-chan json.RawMessage, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := &feedSub{ch: make(chan json.RawMessage, 1)}
	f.subs[s] = struct{}{}
	if f.stop == nil {
		ctx, cancel := context.WithCancel(context.Background())
		f.stop = cancel
		go f.loop(ctx)
	}
	cancel := func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if _, ok := f.subs[s]; !ok {
			return
		}
		delete(f.subs, s)
		if len(f.subs) == 0 && f.stop != nil {
			f.stop()
			f.stop = nil
		}
	}
	return f.value, s.ch, cancel
}

// Kick polls again now (coalesced), if the feed is running.
func (f *Feed) Kick() {
	f.mu.Lock()
	running := f.stop != nil
	f.mu.Unlock()
	if !running {
		return
	}
	select {
	case f.kick <- struct{}{}:
	default:
	}
}

func (f *Feed) loop(ctx context.Context) {
	t := time.NewTicker(f.interval)
	defer t.Stop()
	for f.poll(ctx) {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-f.kick:
		}
	}
}

func (f *Feed) poll(parent context.Context) bool {
	f.mu.Lock()
	current := f.current
	f.mu.Unlock()
	if current != nil && current() {
		return parent.Err() == nil
	}
	ctx, cancel := context.WithTimeout(parent, feedTimeout)
	v, current := f.load(ctx)
	cancel()
	b, err := json.Marshal(v)
	if err != nil {
		slog.Warn("live feed encode failed", "err", err)
		return true
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if parent.Err() != nil {
		return false
	}
	f.current = current
	if bytes.Equal(b, f.value) {
		return true
	}
	f.value = b
	for s := range f.subs {
		select {
		case s.ch <- b:
		default:
			// State, not events: replace the stale value with the newest.
			select {
			case <-s.ch:
			default:
			}
			s.ch <- b
		}
	}
	return true
}

type activityMessage struct {
	Type   string            `json:"type"`
	Items  []ActivityItem    `json:"items"`
	Errors map[string]string `json:"errors"`
}

func newActivityFeed(a *App) *Feed {
	return NewFeed(func(ctx context.Context) any {
		items, errs := a.Activity(ctx)
		if items == nil {
			items = []ActivityItem{}
		}
		if errs == nil {
			errs = map[string]string{}
		}
		return activityMessage{Type: "activity", Items: items, Errors: errs}
	}, 2*time.Second)
}

type verifyMessage struct {
	Type    string         `json:"type"`
	Enabled bool           `json:"enabled"`
	Items   []VerifyRecord `json:"items"`
}

func newVerifyFeed(a *App) *Feed {
	return newFeed(func(context.Context) (any, func() bool) {
		v := a.Verify
		enabled, rev := v.Enabled(), v.revision()
		items := v.Records(0, 0)
		if items == nil {
			items = []VerifyRecord{}
		}
		return verifyMessage{Type: "verify", Enabled: enabled, Items: items}, func() bool {
			return v.revision() == rev && v.Enabled() == enabled
		}
	}, 2*time.Second)
}

// requestsMessage carries the number of pending Seerr requests, or null when
// Seerr is not configured or not answering, which hides Requests.
type requestsMessage struct {
	Type    string `json:"type"`
	Pending *int   `json:"pending"`
}

func newRequestsFeed(a *App) *Feed {
	return NewFeed(func(ctx context.Context) any {
		msg := requestsMessage{Type: "requests"}
		if s := a.C().Seerr; s != nil {
			if n, err := s.PendingCount(ctx); err == nil {
				msg.Pending = &n
			}
		}
		return msg
	}, 10*time.Second)
}
