package musicbrainz

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// MusicBrainz answers 503 to everyone when it is busy; a request is tried
// again after a longer gap instead of failing the page.
func TestBusyIsRetried(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls < 3 {
			http.Error(w, "The MusicBrainz web server is currently busy.", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"artists":[{"id":"x","name":"Radiohead"}]}`))
	}))
	defer srv.Close()
	c := New(srv.URL)
	c.gap = time.Millisecond
	got, err := c.SearchArtists(context.Background(), "radiohead")
	if err != nil || len(got) != 1 || calls != 3 {
		t.Fatalf("got %v, %v after %d calls", got, err, calls)
	}
}
