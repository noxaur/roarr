package app

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/media"
)

const (
	discoveredRadarr = `[{"implementation":"Radarr","fields":[{"name":"baseUrl","value":"http://radarr"},{"name":"apiKey","value":"k"}]}]`
	discoveredQBit   = `[{"implementation":"QBittorrent","enable":true,"fields":[{"name":"host","value":"qb"},{"name":"port","value":8080}]}]`
)

func TestDiscoverPublishesLibraryBeforeQBit(t *testing.T) {
	for _, changeSettings := range []bool{false, true} {
		t.Run(fmt.Sprintf("changeSettings=%t", changeSettings), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := &Clients{Prowlarr: arr.NewProwlarr("http://prowlarr", "k"), Sonarr: arr.NewSonarr("http://sonarr", "k")}
				a := testApp(t, c)
				a.Library = newLibrary(a)
				c.Prowlarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
					fmt.Fprint(w, discoveredRadarr)
				})
				release := make(chan struct{})
				c.Sonarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
					<-release
					fmt.Fprint(w, discoveredQBit)
				})

				go a.discover(c, config.Settings{QBit: config.Service{Password: "password"}})
				synctest.Wait()
				early := a.C()
				if early.Radarr == nil || early.Sonarr != c.Sonarr || early.QBit != nil {
					t.Error("expected both library clients while download client lookup was blocked")
				}
				select {
				case <-a.Library.kick:
				default:
					t.Error("library refresh waited for download client lookup")
				}

				if changeSettings {
					a.rebuild(config.Settings{QBit: config.Service{URL: "http://replacement"}})
				}
				close(release)
				synctest.Wait()
				got := a.C()
				if changeSettings {
					if got.Radarr != nil || got.QBit == nil || got.QBit.Base != "http://replacement" {
						t.Error("late discovery replaced new settings")
					}
				} else if got.Radarr != early.Radarr || got.QBit == nil || got.QBit.Base != "http://qb:8080" || early.QBit != nil {
					t.Error("expected a new snapshot with qBittorrent and the same library clients")
				}
				if len(a.Library.kick) != 0 {
					t.Error("qBittorrent discovery caused an extra library refresh")
				}
			})
		})
	}
}

func TestDiscoverNoLinkedLibrary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c := &Clients{Prowlarr: arr.NewProwlarr("http://prowlarr", "k")}
		c.Prowlarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, "[]")
		})
		a := testApp(t, c)
		a.Library = newLibrary(a)
		go a.Library.loop(ctx)
		synctest.Wait()
		a.discover(c, config.Settings{})
		synctest.Wait()
		snap, _, _, stop := a.Library.Subscribe()
		defer stop()
		if snap.Etag == "" || len(snap.Items) != 0 {
			t.Fatalf("expected an empty library after discovery, got %+v", snap)
		}
	})
}

func TestDiscoverStopsWhenSettingsChangeDuringProwlarrLookup(t *testing.T) {
	c := &Clients{Prowlarr: arr.NewProwlarr("http://prowlarr", "k"), Sonarr: arr.NewSonarr("http://sonarr", "k")}
	a := testApp(t, c)
	a.Library = newLibrary(a)
	c.Prowlarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		a.rebuild(config.Settings{Radarr: config.Service{URL: "http://replacement"}})
		fmt.Fprint(w, discoveredRadarr)
	})
	c.Sonarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		t.Error("queried a download client after its source was replaced")
		fmt.Fprint(w, discoveredQBit)
	})
	a.discover(c, config.Settings{QBit: config.Service{Password: "password"}})
	if got := a.C(); got.Radarr == nil || got.Radarr.Base != "http://replacement" || len(a.Library.kick) != 0 {
		t.Error("stale Prowlarr result changed the library")
	}
}

func TestDiscoverRetriesQBitWithoutRefreshingLibrary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &Clients{Sonarr: arr.NewSonarr("http://sonarr", "k")}
		a := testApp(t, c)
		a.Library = newLibrary(a)
		calls := 0
		c.Sonarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if calls == 1 {
				http.Error(w, "starting", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprint(w, discoveredQBit)
		})
		start := time.Now()
		a.discover(c, config.Settings{QBit: config.Service{Password: "password"}})
		if calls != 2 || time.Since(start) != 3*time.Second || a.C().QBit == nil {
			t.Fatalf("expected qBittorrent on first retry, got %d calls in %v", calls, time.Since(start))
		}
		if len(a.Library.kick) != 0 {
			t.Error("qBittorrent discovery refreshed an unchanged library")
		}
	})
}

func TestDiscoverRecoversFailedEarlyLoad(t *testing.T) {
	for _, tc := range []struct {
		name    string
		delay   time.Duration
		fail    bool
		clients string
		want    int
	}{
		{"already failed", 0, true, discoveredQBit, 2},
		{"still loading", time.Second, true, discoveredQBit, 2},
		{"no download client", 0, true, "[]", 2},
		{"healthy", time.Second, false, discoveredQBit, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				c := &Clients{Prowlarr: arr.NewProwlarr("http://prowlarr", "k"), Sonarr: arr.NewSonarr("http://sonarr", "k")}
				a := testApp(t, c)
				a.Library = newLibrary(a)
				c.Prowlarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
					fmt.Fprint(w, discoveredRadarr)
				})
				ready := make(chan struct{})
				c.Sonarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/api/v3/downloadclient" {
						<-ready
						fmt.Fprint(w, tc.clients)
						return
					}
					fmt.Fprint(w, "[]")
				})
				go a.discover(c, config.Settings{QBit: config.Service{Password: "password"}})
				synctest.Wait()
				select {
				case <-a.Library.kick:
				default:
					close(ready)
					t.Fatal("missing early refresh")
				}
				calls := 0
				a.C().Radarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/api/v3/downloadclient" {
						fmt.Fprint(w, "[]")
						return
					}
					calls++
					if calls == 1 {
						time.Sleep(tc.delay)
						if tc.fail {
							http.Error(w, "starting", http.StatusServiceUnavailable)
							return
						}
					}
					fmt.Fprint(w, `[{"id":5,"title":"Movie"}]`)
				})
				go a.Library.loop(ctx)
				synctest.Wait()
				close(ready)
				time.Sleep(3 * time.Second)
				synctest.Wait()
				if _, ok := a.Library.Find("movie:5"); !ok || calls != tc.want {
					t.Fatalf("movie loaded = %t after %d requests, want %d", ok, calls, tc.want)
				}
			})
		})
	}
}

func TestDiscoverDuringDeclinedGrab(t *testing.T) {
	c := &Clients{Radarr: arr.NewRadarr("http://radarr", "k")}
	a := testApp(t, c)
	f := &fakeRadarr{profile: 1, alwaysReject: true}
	c.Radarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/downloadclient":
			fmt.Fprint(w, discoveredQBit)
		case "/api/v3/release":
			a.discover(c, config.Settings{QBit: config.Service{Password: "password"}})
			fmt.Fprint(w, "[]")
		default:
			f.ServeHTTP(w, r)
		}
	})
	res, err := a.Grab(t.Context(), GrabRequest{Kind: media.Movie, MovieID: 5, Release: Release{Title: "Movie.2024.2160p.x265", Protocol: "torrent"}})
	if err != nil || res.OK || !res.CanForce {
		t.Fatalf("expected Download anyway after discovery, got %+v, %v", res, err)
	}
}

func TestDiscoverDuringPackGrab(t *testing.T) {
	f := &fakeRadarr{profile: 99}
	var a *App
	a = sonarrPackApp(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/downloadclient":
			fmt.Fprint(w, discoveredQBit)
			return
		case "/api/v3/release/push":
			a.discover(a.C(), config.Settings{QBit: config.Service{Password: "password"}})
		}
		f.ServeHTTP(w, r)
	})
	a.clients.QBit = nil
	res, err := a.Grab(t.Context(), GrabRequest{Kind: media.TV, SeriesID: 7, WatchFirst: ptr(true),
		Release: Release{Title: "Show.S01.1080p.WEB-DL-GRP", Protocol: "torrent", InfoHash: goodHash}})
	if err != nil || !res.WatchFirst || len(a.Watch.Jobs()) != 1 {
		t.Fatalf("expected watch-first after discovery, got %+v, %v", res, err)
	}
}
