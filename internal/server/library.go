package server

import (
	"context"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/noxaur/roarr/internal/app"
)

type libraryCurrent struct {
	Type string `json:"type"`
	Etag string `json:"etag"`
}

type librarySnapshot struct {
	Type   string            `json:"type"`
	Etag   string            `json:"etag"`
	Items  []app.LibraryItem `json:"items"`
	Errors map[string]string `json:"errors"`
}

type libraryPatch struct {
	Type   string            `json:"type"`
	From   string            `json:"from"`
	Etag   string            `json:"etag"`
	Upsert []app.LibraryItem `json:"upsert"`
	Remove []string          `json:"remove"`
	Errors map[string]string `json:"errors"`
}

const (
	libraryPing      = 30 * time.Second
	libraryWriteTime = 10 * time.Second
)

// libraryLive pushes the library over a WebSocket: a snapshot on connect, a
// patch per change, and a drop for a client that cannot keep up.
func (s *Server) libraryLive(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	items, etag, errs, patches, unsubscribe := s.app.Library.Subscribe()
	defer unsubscribe()
	// The client sends nothing, but reading handles the close frame and
	// cancels ctx when the socket goes away.
	ctx := conn.CloseRead(r.Context())
	write := func(v any) bool {
		wctx, cancel := context.WithTimeout(ctx, libraryWriteTime)
		defer cancel()
		return wsjson.Write(wctx, conn, v) == nil
	}

	// Before the first load there is nothing to say: an empty snapshot would
	// blank a cached shelf. The first patch (from "") makes the client resync.
	var first any
	switch {
	case etag == "":
	case r.URL.Query().Get("since") == etag:
		first = libraryCurrent{Type: "current", Etag: etag}
	default:
		if items == nil {
			items = []app.LibraryItem{}
		}
		first = librarySnapshot{Type: "snapshot", Etag: etag, Items: items, Errors: errs}
	}
	if first != nil && !write(first) {
		return
	}

	ping := time.NewTicker(libraryPing)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case p, ok := <-patches:
			if !ok {
				return
			}
			msg := libraryPatch{Type: "patch", From: p.From, Etag: p.Etag, Upsert: p.Upsert, Remove: p.Remove, Errors: p.Errors}
			if !write(msg) {
				return
			}
		case <-ping.C:
			pctx, cancel := context.WithTimeout(ctx, libraryWriteTime)
			err := conn.Ping(pctx)
			cancel()
			if err != nil {
				return
			}
		}
	}
}

// libraryRefresh asks the library loop to reload, or with wait=1 reloads now
// and answers once the patch is out.
func (s *Server) libraryRefresh(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("wait") == "1" {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		s.app.Library.Load(ctx)
	} else {
		s.app.Library.Refresh(r.Context())
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
