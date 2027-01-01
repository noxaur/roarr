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
	const done = "data: {\"type\":\"done\"}\n\n"
	for name, body := range map[string]string{
		"error event":        `data: {"type":"error","error":"prowlarr not configured"}` + "\n\n" + done,
		"bad json":           "data: {\n\n" + done,
		"closed before done": `data: {"type":"plan"}` + "\n\n",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, body)
		}))
		_, _, err := streamSearch(srv.URL, &arrival{start: time.Now()})
		srv.Close()
		if err == nil {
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
}

func TestStreamTimesEligibleAndCompletePlans(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		old := client
		defer func() { client = old }()
		client = &http.Client{Timeout: time.Second, Transport: eventStream{
			`data: {"type":"plan"}` + "\n\n",
			`data: {"type":"batch","batch":{"indexer":"one","ms":95},"releases":[{"key":"a","score":90,"covers":[7,8],"rejected":true},{"key":"too-wide","score":90,"covers":[7,8,99]}]}` + "\n\n",
			`data: {"type":"batch","batch":{},"releases":[{"key":"b","score":60,"covers":[7]}]}` + "\n\n",
			// Another source makes the previously rejected release eligible.
			`data: {"type":"batch","batch":{},"releases":[{"key":"a","score":90,"covers":[7,8]}]}` + "\n\n",
			`data: {"type":"done"}` + "\n\n",
		}}
		a := &arrival{start: time.Now(), wanted: []int{7, 8}}
		if _, _, err := streamSearch("http://roarr/api/search", a); err != nil {
			t.Fatal(err)
		}
		var r result
		a.summarize(&r)
		tr := a.stream
		tick := 100 * time.Millisecond
		if tr.Schedule != tick || r.First != 2*tick || tr.FirstPick != 3*tick || tr.FirstFull != 4*tick || tr.done != 5*tick {
			t.Fatalf("first=%v stream=%+v", r.First, tr)
		}
		if r.Count != 3 || r.P90 != 3*tick || tr.FirstIndexer != "one" || tr.FirstUpstreamMS != 95 {
			t.Fatalf("result=%+v stream=%+v", r, tr)
		}
	})
}
