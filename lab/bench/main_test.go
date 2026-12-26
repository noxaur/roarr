package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// Keep the body open after the last event. streamSearch must return on
// "done" without waiting for EOF. A pipe lets synctest advance the clock.
type eventStream []string

func (events eventStream) RoundTrip(req *http.Request) (*http.Response, error) {
	r, w := io.Pipe()
	go func() {
		defer w.Close()
		for _, ev := range events {
			time.Sleep(100 * time.Millisecond)
			if _, err := io.WriteString(w, ev); err != nil {
				return
			}
		}
		<-req.Context().Done()
	}()
	return &http.Response{StatusCode: http.StatusOK, Body: r}, nil
}

func TestStreamSearchTimesEachBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		old := client
		defer func() { client = old }()
		client = &http.Client{Timeout: time.Second, Transport: eventStream{
			`data: {"type":"plan","indexers":[{"id":1}]}` + "\n\n",
			`data: {"type":"batch","batch":{"indexer":"swiftbay","cached":true},"releases":[{"key":"a"},{"key":"b"}]}` + "\n\n",
			": ping\n\n",
			`data: {"type":"batch","batch":{"indexer":"deadpool","error":"timeout"}}` + "\n\n",
			// "a" again: a second indexer has it, so it is not a new result.
			`data: {"type":"batch","batch":{"indexer":"eztvish"},"releases":[{"key":"a"},{"key":"c"},{"key":"d"},{"key":"e"},{"key":"f"},{"key":"g"},{"key":"h"},{"key":"i"},{"key":"j"}]}` + "\n\n",
			`data: {"type":"done","ms":500,"total":10}` + "\n\n",
		}}
		a := &arrival{start: time.Now()}
		cached, failed, err := streamSearch("http://roarr/api/search", a)
		all := time.Since(a.start)
		if err != nil {
			t.Fatal(err)
		}
		var r result
		a.summarize(&r)
		if cached != 1 || failed != 1 || r.Count != 10 {
			t.Errorf("cached=%d failed=%d count=%d, want 1, 1, 10", cached, failed, r.Count)
		}
		if r.First != 200*time.Millisecond || r.P90 != 500*time.Millisecond || all != 600*time.Millisecond {
			t.Errorf("first=%v p90=%v done=%v, want 200ms, 500ms, 600ms", r.First, r.P90, all)
		}
	})
}

func TestStreamSearchReportsFailure(t *testing.T) {
	for name, event := range map[string]string{
		"error event": `data: {"type":"error","error":"prowlarr not configured"}` + "\n\n",
		"bad json":    "data: {\n\n",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, event)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}))
		defer srv.Close()
		if _, _, err := streamSearch(srv.URL, &arrival{start: time.Now()}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"unauthorized"}`, 401)
	}))
	defer srv.Close()
	_, _, err := streamSearch(srv.URL, &arrival{start: time.Now()})
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("401 answer: err = %v", err)
	}
	// The stream closing without a done event is a failed search, not an empty one.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `data: {"type":"plan"}`+"\n\n")
	}))
	defer srv2.Close()
	if _, _, err := streamSearch(srv2.URL, &arrival{start: time.Now()}); err == nil {
		t.Error("stream without done: no error")
	}
}
