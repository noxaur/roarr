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

type eventStream []string

func (events eventStream) RoundTrip(req *http.Request) (*http.Response, error) {
	r, w := io.Pipe()
	go func() {
		defer w.Close()
		for _, event := range events {
			time.Sleep(time.Second)
			if _, err := io.WriteString(w, event); err != nil {
				return
			}
		}
		// The client must stop at done even if the server keeps streaming.
		<-req.Context().Done()
	}()
	return &http.Response{StatusCode: http.StatusOK, Body: r}, nil
}

func TestStreamSearchTimesEachBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		original := client
		defer func() { client = original }()
		client = &http.Client{Timeout: time.Minute, Transport: eventStream{
			`data: {"type":"plan","indexers":[{"id":1}]}` + "\n\n",
			`data: {"type":"batch","batch":{"indexer":"swiftbay","cached":true},"releases":[{"key":"a"},{"key":"b"}]}` + "\n\n",
			": ping\n\n",
			`data: {"type":"batch","batch":{"indexer":"deadpool","error":"timeout"}}` + "\n\n",
			// "a" again: a second indexer has it, so it is not a new result.
			`data: {"type":"batch","batch":{"indexer":"eztvish"},"releases":[{"key":"a"},{"key":"c"},{"key":"d"},{"key":"e"},{"key":"f"},{"key":"g"},{"key":"h"},{"key":"i"},{"key":"j"}]}` + "\n\n",
			`data: {"type":"done","ms":500,"total":10}` + "\n\n",
		}}
		a := &arrival{start: time.Now()}
		cached, failed, err := streamSearch(roarrURL, a)
		if err != nil {
			t.Fatal(err)
		}
		var r result
		a.summarize(&r)
		if cached != 1 || failed != 1 || r.Count != 10 {
			t.Errorf("cached=%d failed=%d count=%d, want 1, 1, 10", cached, failed, r.Count)
		}
		if done := time.Since(a.start); r.First != 2*time.Second || r.P90 != 5*time.Second || done != 6*time.Second {
			t.Fatalf("first %v, p90 %v, done %v, want 2s, 5s, 6s", r.First, r.P90, done)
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
