package app

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/noxaur/roarr/internal/media"
)

// Subscribe captures a snapshot and registration together, so the next load
// arrives as a patch whose From is the snapshot's etag.
func TestLibrarySubscribePatchesChanges(t *testing.T) {
	l := newLibrary(&App{})
	l.apply([]LibraryItem{
		{Key: "tv:1", Kind: media.TV, ID: 1, Title: "A"},
		{Key: "movie:2", Kind: media.Movie, ID: 2, Title: "B"},
	}, nil)
	snap, last, ch, cancel := l.Subscribe()
	defer cancel()
	if len(snap.Items) != 2 || snap.Etag == "" || len(snap.Errors) != 0 || last.Etag != "" {
		t.Fatalf("first load: snapshot %+v, last patch %+v", snap, last)
	}

	l.apply([]LibraryItem{
		{Key: "tv:1", Kind: media.TV, ID: 1, Title: "A2"},
		{Key: "movie:3", Kind: media.Movie, ID: 3, Title: "C"},
	}, nil)
	p := <-ch
	if p.From != snap.Etag || p.Etag == snap.Etag || p.Etag == "" {
		t.Fatalf("patch from %q to %q, want from %q to a new etag", p.From, p.Etag, snap.Etag)
	}
	if len(p.Upsert) != 2 || p.Upsert[0].Key != "tv:1" || p.Upsert[0].Title != "A2" || p.Upsert[1].Key != "movie:3" {
		t.Fatalf("upsert = %+v", p.Upsert)
	}
	if !reflect.DeepEqual(p.Remove, []string{"movie:2"}) {
		t.Fatalf("remove = %v, want [movie:2]", p.Remove)
	}
	if p.Errors == nil || len(p.Errors) != 0 {
		t.Fatalf("errors = %v, want an empty map", p.Errors)
	}

	// A load that changes nothing sends nothing.
	l.apply([]LibraryItem{
		{Key: "tv:1", Kind: media.TV, ID: 1, Title: "A2"},
		{Key: "movie:3", Kind: media.Movie, ID: 3, Title: "C"},
	}, nil)
	select {
	case p := <-ch:
		t.Fatalf("unchanged load sent %+v", p)
	default:
	}

	cancel()
	cancel() // idempotent
	l.apply([]LibraryItem{{Key: "tv:9", Kind: media.TV, ID: 9, Title: "Z"}}, nil)
}

// An error-only change still moves the etag and reaches subscribers.
func TestLibraryEtagCoversErrors(t *testing.T) {
	l := newLibrary(&App{})
	l.apply([]LibraryItem{{Key: "tv:1", Kind: media.TV, ID: 1, Title: "A"}}, nil)
	snap, _, ch, cancel := l.Subscribe()
	defer cancel()

	// Sonarr fails: no fresh TV side, so the previous one stays.
	l.apply(nil, map[string]string{"sonarr": "down"})
	p := <-ch
	if p.Etag == snap.Etag {
		t.Fatal("an error-only change kept the etag")
	}
	if len(p.Upsert) != 0 || len(p.Remove) != 0 {
		t.Fatalf("upsert %+v remove %v, want nothing changed", p.Upsert, p.Remove)
	}
	if p.Errors["sonarr"] != "down" {
		t.Fatalf("errors = %v, want sonarr down", p.Errors)
	}

	l.apply(nil, map[string]string{"sonarr": "down"})
	select {
	case p := <-ch:
		t.Fatalf("the same error sent %+v", p)
	default:
	}

	_, last, next, stop := l.Subscribe()
	defer stop()
	l.apply(snap.Items, nil)
	if !reflect.DeepEqual(last, p) {
		t.Fatalf("reconnect got %+v, want error patch %+v", last, p)
	}
	if recovery := <-next; recovery.From != last.Etag || recovery.Etag != snap.Etag || !reflect.DeepEqual(recovery.Errors, map[string]string{}) {
		t.Fatalf("recovery after reconnect = %+v", recovery)
	}
}

func TestLibraryRetainsOnlyTheLastSmallChange(t *testing.T) {
	l := newLibrary(&App{})
	l.apply([]LibraryItem{{Key: "old"}}, nil)
	var items []LibraryItem
	for i := range 31 {
		items = append(items, LibraryItem{Key: fmt.Sprint(i)})
	}
	l.apply(items, nil)
	if len(l.last.Upsert) != 31 || len(l.last.Remove) != 1 {
		t.Fatalf("missing 32-key patch: %+v", l.last)
	}
	l.apply([]LibraryItem{{Key: "new1"}, {Key: "new2"}}, nil)
	if !reflect.DeepEqual(l.last, Patch{}) {
		t.Fatalf("retained a patch after 33 keys changed: %+v", l.last)
	}
}

// A subscriber that does not drain its buffer is dropped instead of blocking
// the load, and its channel closes so the client reconnects and resyncs.
func TestLibraryDropsSlowSubscriber(t *testing.T) {
	l := newLibrary(&App{})
	l.apply([]LibraryItem{{Key: "tv:1", Kind: media.TV, ID: 1, Title: "0"}}, nil)
	_, _, ch, cancel := l.Subscribe()
	defer cancel()
	buf := cap(ch)

	for i := 0; i < buf+2; i++ {
		l.apply([]LibraryItem{{Key: "tv:1", Kind: media.TV, ID: 1, Title: fmt.Sprint(i)}}, nil)
	}

	n := 0
	var etag string
	for p := range ch {
		n++
		etag = p.Etag
	}
	if n != buf {
		t.Fatalf("read %d patches before close, want the buffer's %d", n, buf)
	}
	l.mu.RLock()
	subs := len(l.subs)
	l.mu.RUnlock()
	if subs != 0 {
		t.Fatalf("%d subscribers left after the drop", subs)
	}
	snap, last, _, stop := l.Subscribe()
	defer stop()
	if last.From != etag || last.Etag != snap.Etag {
		t.Fatalf("reconnect from %q to %q got %+v", etag, snap.Etag, last)
	}
}
