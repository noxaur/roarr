package qbit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAddTorrentFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("Fails."))
	}))
	defer srv.Close()
	err := New(srv.URL, "", "").AddTorrent(context.Background(), Add{URL: "magnet:?xt=urn:btih:x"})
	if err != ErrRejected {
		t.Fatalf("err = %v, want ErrRejected", err)
	}
}

// A session that expired between login and the add must be renewed, and the
// retried upload must still carry its body.
func TestAddTorrentRetryKeepsBody(t *testing.T) {
	var adds, logins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: fmt.Sprint(logins.Add(1)), Path: "/"})
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/add":
			attempt := adds.Add(1)
			cookie, err := r.Cookie("SID")
			if err != nil || cookie.Value != fmt.Sprint(attempt) {
				t.Errorf("upload %d has session %v: %v", attempt, cookie, err)
			}
			if r.PostFormValue("urls") != "magnet:?xt=urn:btih:abc" || r.PostFormValue("category") != "tv" {
				t.Errorf("upload %d lost its body: %+v", attempt, r.PostForm)
			}
			if attempt == 1 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte("Ok."))
		}
	}))
	defer srv.Close()
	if err := New(srv.URL, "u", "p").AddTorrent(context.Background(), Add{URL: "magnet:?xt=urn:btih:abc", Category: "tv"}); err != nil {
		t.Fatal(err)
	}
	if adds.Load() != 2 || logins.Load() != 2 {
		t.Fatalf("uploads=%d logins=%d", adds.Load(), logins.Load())
	}
}

// A refused login must not be repeated on every call, or roarr gets its own
// IP banned by qBittorrent.
func TestLoginBackoff(t *testing.T) {
	var logins int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&logins, 1)
		if r.Header.Get("Origin") != "" {
			t.Error("login sent an Origin header")
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	c := New(srv.URL, "u", "wrong")
	for i := 0; i < 5; i++ {
		if _, err := c.Version(context.Background()); err == nil {
			t.Fatal("want login error")
		}
	}
	if logins != 1 {
		t.Fatalf("logins = %d, want 1", logins)
	}
}

// A URL that cannot be parsed is an error, not a nil request.
func TestMalformedURL(t *testing.T) {
	if _, err := New("http://bad host", "u", "p").Version(context.Background()); err == nil || !strings.Contains(err.Error(), "invalid character") {
		t.Fatalf("err = %v, want the URL parse error", err)
	}
}

// Only a failed connection is "unreachable": a timeout and a cancelled
// request keep their own cause.
func TestTransportErrorKeepsCause(t *testing.T) {
	hang := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-hang }))
	defer srv.Close()
	defer close(hang)
	for _, password := range []string{"", "p"} { // with a password the login is the request that fails
		c := New(srv.URL, "u", password)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		_, err := c.Version(ctx)
		cancel()
		if err == nil || !strings.Contains(err.Error(), "timed out") || strings.Contains(err.Error(), "unreachable") {
			t.Errorf("password %q: timeout err = %v, want timed out", password, err)
		}
		ctx, cancel = context.WithCancel(context.Background())
		time.AfterFunc(20*time.Millisecond, cancel)
		if _, err := c.Version(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("password %q: cancel err = %v, want context.Canceled", password, err)
		}
	}
}

func TestModernSessionAndUpload(t *testing.T) {
	const id = "abcdef0123456789abcdef0123456789abcdef01"
	var logins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Referer() != "http://"+r.Host+"/qbt" {
			t.Errorf("unexpected request %s %s", r.Method, r.Referer())
		}
		switch r.URL.Path {
		case "/qbt/api/v2/auth/login":
			value := "expired"
			if logins.Add(1) == 2 {
				value = "fresh"
			}
			http.SetCookie(w, &http.Cookie{Name: "QBT_SID_8080", Value: value, Path: "/qbt"})
			w.WriteHeader(204)
		case "/qbt/api/v2/torrents/add":
			cookie, err := r.Cookie("QBT_SID_8080")
			if err != nil {
				t.Error(err)
				w.WriteHeader(401)
				return
			}
			if cookie.Value == "expired" {
				w.WriteHeader(401)
				return
			}
			f, _, err := r.FormFile("torrents")
			if err != nil {
				t.Error(err)
				return
			}
			defer f.Close()
			b, err := io.ReadAll(f)
			if err != nil || string(b) != "payload" || r.FormValue("paused") != "true" || r.FormValue("stopped") != "true" {
				t.Errorf("bad upload %q %v", b, err)
			}
			io.WriteString(w, `{"success_count":1,"pending_count":0,"added_torrent_ids":["`+id+`"]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	got, err := New(srv.URL+"/qbt/", "admin", "password").AddWithID(t.Context(), Add{Torrent: []byte("payload"), Paused: true})
	if err != nil || got != id || logins.Load() != 2 {
		t.Fatalf("id=%q err=%v logins=%d", got, err, logins.Load())
	}
}

func TestAddResponses(t *testing.T) {
	for _, tc := range []struct {
		code         int
		body         string
		rejected, ok bool
	}{
		{202, `{"success_count":0,"pending_count":1,"added_torrent_ids":[]}`, false, true},
		{409, "private magnet", true, false},
		{415, "private magnet", true, false},
		{502, "private magnet", false, false},
		{200, "<html>private magnet</html>", false, false},
		{200, `{"added_torrent_ids":["all"]}`, false, false},
		{200, `{"failure_count":1,"pending_count":0}`, true, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.code); io.WriteString(w, tc.body) }))
		err := New(srv.URL, "", "").AddTorrent(t.Context(), Add{Torrent: []byte("torrent")})
		srv.Close()
		if errors.Is(err, ErrAddUnconfirmed) != (!tc.ok && !tc.rejected) {
			t.Errorf("status %d body %s: unexpected add certainty: %v", tc.code, tc.body, err)
		}
		if (err == nil) != tc.ok || errors.Is(err, ErrRejected) != tc.rejected || (err != nil && strings.Contains(err.Error(), "private magnet")) {
			t.Errorf("status %d body %s: %v", tc.code, tc.body, err)
		}
	}
}

func TestFailedLoginIsNotAnUnconfirmedAdd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/auth/login" {
			t.Errorf("unexpected request %s", r.URL)
		}
		http.Error(w, "offline", http.StatusGatewayTimeout)
	}))
	defer srv.Close()
	err := New(srv.URL, "user", "pass").AddTorrent(t.Context(), Add{Torrent: []byte("torrent")})
	if err == nil || errors.Is(err, ErrAddUnconfirmed) || errors.Is(err, ErrRejected) {
		t.Fatalf("login failure: %v", err)
	}
}

func TestStartFallbackOnlyForMissingEndpoint(t *testing.T) {
	for _, tc := range []struct {
		hashes        []string
		want          string
		start, resume int
		wantErr       string
	}{
		{[]string{"ABC"}, "abc", 404, 200, ""},
		{[]string{"ABC", "Def"}, "abc|def", 200, 0, ""},
		{[]string{"ABC", "Def"}, "abc|def", 404, 200, ""},
		{[]string{"ABC", "Def"}, "abc|def", 404, 503, "torrents/resume"},
		{[]string{"ABC", "Def"}, "abc|def", 403, 0, "torrents/start"},
		{[]string{"ABC", "Def"}, "abc|def", 500, 0, "torrents/start"},
	} {
		var starts, resumes atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.PostFormValue("hashes") != tc.want || len(r.PostForm["hashes"]) != 1 {
				t.Errorf("unexpected %s %s form %v", r.Method, r.URL, r.PostForm)
			}
			switch r.URL.Path {
			case "/api/v2/torrents/start":
				starts.Add(1)
				w.WriteHeader(tc.start)
			case "/api/v2/torrents/resume":
				if resumes.Add(1) != 1 || tc.resume == 0 {
					t.Errorf("unexpected resume after %d", tc.start)
					return
				}
				w.WriteHeader(tc.resume)
			default:
				t.Errorf("unexpected request %s", r.URL)
			}
		}))
		err := New(srv.URL, "", "").Start(t.Context(), tc.hashes...)
		srv.Close()
		if starts.Load() != 1 || (resumes.Load() == 1) != (tc.resume != 0) {
			t.Errorf("status %d: starts=%d resumes=%d", tc.start, starts.Load(), resumes.Load())
		}
		if (err == nil) != (tc.wantErr == "") || err != nil && !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("start %d resume %d: %v, want %q", tc.start, tc.resume, err, tc.wantErr)
		}
	}
}

func TestStartRejectsInvalidSelectorsBeforeSending(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") }))
	defer srv.Close()
	c := New(srv.URL, "", "")
	for _, hashes := range [][]string{nil, {""}, {"ALL"}, {"a|b"}, {"abc", " all "}, {"abc", " "}, {"abc", ""}, {"abc", "def|ghi"}} {
		if err := c.Start(t.Context(), hashes...); err == nil || !strings.Contains(err.Error(), "torrents/start") {
			t.Errorf("start %q: %v", hashes, err)
		}
	}
}

func TestInvalidRepliesDoNotProveAbsenceOrSuccess(t *testing.T) {
	for _, body := range []string{"null", "[] trailing", "[]{}", "<html>login</html>", "Fails."} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }))
		c := New(srv.URL, "", "")
		if _, err := c.Torrents(t.Context(), "abc"); err == nil {
			t.Errorf("info accepted %q", body)
		}
		if _, err := c.Files(t.Context(), "abc"); err == nil {
			t.Errorf("files accepted %q", body)
		}
		if err := c.Delete(t.Context(), "abc", true); err == nil {
			t.Errorf("delete accepted %q", body)
		}
		if _, err := c.Version(t.Context()); err == nil {
			t.Errorf("version accepted %q", body)
		}
		srv.Close()
	}
}

func TestSingleTorrentCommandsRejectBulkSelectors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") }))
	defer srv.Close()
	c := New(srv.URL, "", "")
	for _, hash := range []string{"", "ALL", "a|b", " all "} {
		if err := c.Delete(t.Context(), hash, true); err == nil {
			t.Errorf("accepted %q", hash)
		}
	}
}

func TestFileIndexes(t *testing.T) {
	for _, body := range []string{`[{"name":"a"},{"name":"b"}]`, `[{"name":"b","index":1},{"name":"a","index":0}]`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }))
		files, err := New(srv.URL, "", "").Files(t.Context(), "abc")
		srv.Close()
		if err != nil || len(files) != 2 {
			t.Fatalf("%v %v", files, err)
		}
		for _, f := range files {
			if f.Name != []string{"a", "b"}[f.Index] {
				t.Errorf("wrong index %+v", f)
			}
		}
	}
}

func TestConcurrentExpirySharesOneRenewal(t *testing.T) {
	var logins, requests atomic.Int32
	both := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/login") {
			logins.Add(1)
			io.WriteString(w, "Ok.")
			return
		}
		switch requests.Add(1) {
		case 1:
			select {
			case <-both:
			case <-r.Context().Done():
				return
			}
		case 2:
			close(both)
		default:
			io.WriteString(w, "v5.2.0")
			return
		}
		w.WriteHeader(403)
	}))
	defer srv.Close()
	c := New(srv.URL, "user", "password")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	results := make(chan error, 2)
	for range 2 {
		go func() { _, err := c.Version(ctx); results <- err }()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if logins.Load() != 2 {
		t.Fatalf("got %d logins, want one login and one renewal", logins.Load())
	}
}

func TestLoginRedirectStopsBeforeForwardingCredentials(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("login redirect followed") }))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 307) }))
	defer srv.Close()
	_, err := New(srv.URL, "user", "private-password").Version(t.Context())
	if err == nil || strings.Contains(err.Error(), "private-password") {
		t.Fatalf("login error=%v", err)
	}
}

func TestLegacyHashFilterAndPriorities(t *testing.T) {
	for _, tc := range []struct{ version, want string }{{"2.0", "1,2"}, {"2.1.1", "1,2"}, {"2.2.0", "1|2"}, {"2.11.4", "1|2"}} {
		t.Run(tc.version, func(t *testing.T) {
			var calls []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/torrents/info":
					io.WriteString(w, `[{"hash":"other"},{"hash":"abc"}]`)
				case "/api/v2/app/webapiVersion":
					io.WriteString(w, tc.version)
				case "/api/v2/torrents/filePrio":
					calls = append(calls, r.FormValue("id"))
				default:
					t.Errorf("unexpected %s", r.URL)
				}
			}))
			defer srv.Close()
			c := New(srv.URL, "", "")
			ts, err := c.Torrents(t.Context(), "ABC")
			if err != nil || len(ts) != 1 || ts[0].Hash != "abc" {
				t.Fatalf("filtered list %+v %v", ts, err)
			}
			if err := c.SetFilePriority(t.Context(), "ABC", []int{1, 2}, PrioSkip); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(calls, ","); got != tc.want {
				t.Fatalf("filePrio %s want %s", got, tc.want)
			}
		})
	}
}

func TestSecondDenialStopsRetry(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/auth/login" {
			io.WriteString(w, "Ok.")
			return
		}
		if attempts.Add(1) > 2 {
			t.Error("retried more than once")
			return
		}
		http.Error(w, "session refused", http.StatusForbidden)
	}))
	defer srv.Close()
	_, err := New(srv.URL, "user", "password").Version(t.Context())
	if attempts.Load() != 2 || err == nil || !strings.Contains(err.Error(), "session refused") {
		t.Fatalf("%d attempts, err %v", attempts.Load(), err)
	}
}
