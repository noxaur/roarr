package app

import (
	"fmt"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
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
