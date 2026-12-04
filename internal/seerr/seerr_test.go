package seerr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPendingCount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/request/count" || r.Header.Get("X-Api-Key") != "k" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"total":9,"pending":3,"approved":6}`))
	}))
	defer srv.Close()
	n, err := New(srv.URL, "k").PendingCount(context.Background())
	if err != nil || n != 3 {
		t.Fatalf("PendingCount = %d, %v; want 3", n, err)
	}
}
