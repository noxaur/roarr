package server

import (
	"context"
	"encoding/json"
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
	livePing      = 30 * time.Second
	liveWriteTime = 10 * time.Second
)

// live pushes the library and the activity, verify, status and requests feeds
// over one WebSocket: a snapshot on connect, then a message per change.
func (s *Server) live(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		CompressionMode:      websocket.CompressionNoContextTakeover,
		CompressionThreshold: 1024,
	})
	if err != nil {
		return
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	items, etag, errs, patches, unsubscribe := s.app.Library.Subscribe()
	defer unsubscribe()
	activity, activityCh, cancelActivity := s.app.ActivityLive.Subscribe()
	defer cancelActivity()
	verify, verifyCh, cancelVerify := s.app.VerifyLive.Subscribe()
	defer cancelVerify()
	status, statusCh, cancelStatus := s.statusLive.Subscribe()
	defer cancelStatus()
	requests, requestsCh, cancelRequests := s.app.RequestsLive.Subscribe()
	defer cancelRequests()

	// The client sends nothing, but reading handles the close frame and
	// cancels ctx when the socket goes away.
	ctx := conn.CloseRead(r.Context())

	writeWS := writeLiveJSON
	if r.URL.Query().Get("stream") == "1" {
		// Preview actions need to know who manages each title. The status
		// feed reads local settings, even on its first poll.
		if status == nil {
			select {
			case status = <-statusCh:
			case <-ctx.Done():
				return
			}
		}
		if !writeWSRaw(ctx, conn, status) {
			return
		}
		status = nil
		writeWS = writeLibraryStream
	}

	// Before the first load there is nothing to say: an empty snapshot would
	// blank a cached shelf. The first patch (from "") makes the client resync.
	if first := firstLibrary(r, items, etag, errs); first != nil && !writeWS(ctx, conn, first) {
		return
	}
	for _, v := range []json.RawMessage{activity, verify, status, requests} {
		if v != nil && !writeWSRaw(ctx, conn, v) {
			return
		}
	}

	ping := time.NewTicker(livePing)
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
			if !writeWS(ctx, conn, msg) {
				return
			}
		case v, ok := <-activityCh:
			if !ok || !writeWSRaw(ctx, conn, v) {
				return
			}
		case v, ok := <-verifyCh:
			if !ok || !writeWSRaw(ctx, conn, v) {
				return
			}
		case v, ok := <-statusCh:
			if !ok || !writeWSRaw(ctx, conn, v) {
				return
			}
		case v, ok := <-requestsCh:
			if !ok || !writeWSRaw(ctx, conn, v) {
				return
			}
		case <-ping.C:
			pctx, cancel := context.WithTimeout(ctx, liveWriteTime)
			err := conn.Ping(pctx)
			cancel()
			if err != nil {
				return
			}
		}
	}
}

func firstLibrary(r *http.Request, items []app.LibraryItem, etag string, errs map[string]string) any {
	switch {
	case etag == "":
		return nil
	case r.URL.Query().Get("since") == etag:
		return libraryCurrent{Type: "current", Etag: etag}
	default:
		if items == nil {
			items = []app.LibraryItem{}
		}
		return librarySnapshot{Type: "snapshot", Etag: etag, Items: items, Errors: errs}
	}
}

type libraryBatch struct {
	Type   string            `json:"type"`
	Offset int               `json:"offset"`
	Items  []app.LibraryItem `json:"items"`
	Etag   string            `json:"etag,omitempty"`
	Errors map[string]string `json:"errors,omitzero"`
	From   string            `json:"from,omitempty"`
	Remove []string          `json:"remove,omitzero"`
}

func writeLibraryStream(ctx context.Context, conn *websocket.Conn, msg any) bool {
	var items []app.LibraryItem
	var last libraryBatch
	switch m := msg.(type) {
	case librarySnapshot:
		items, last.Etag, last.Errors = m.Items, m.Etag, m.Errors
	case libraryPatch:
		items, last.Etag, last.Errors = m.Upsert, m.Etag, m.Errors
		// The first patch from the empty version is itself a full snapshot.
		if m.From != "" {
			last.From, last.Remove = m.From, m.Remove
		}
	}
	const first = 64
	if len(items) <= first {
		return writeLiveJSON(ctx, conn, msg)
	}
	// Fill the first screen quickly, then amortize compression and framing
	// without putting the entire remaining transfer on one write deadline.
	for offset, size := 0, first; offset < len(items); size = min(size*4, 4096) {
		end := min(offset+size, len(items))
		var batch libraryBatch
		if end == len(items) {
			batch = last
		}
		batch.Type, batch.Offset, batch.Items = "batch", offset, items[offset:end]
		if !writeLiveJSON(ctx, conn, batch) {
			return false
		}
		offset = end
	}
	return true
}

func writeLiveJSON(ctx context.Context, conn *websocket.Conn, v any) bool {
	wctx, cancel := context.WithTimeout(ctx, liveWriteTime)
	defer cancel()
	return wsjson.Write(wctx, conn, v) == nil
}

func writeWSRaw(ctx context.Context, conn *websocket.Conn, v json.RawMessage) bool {
	wctx, cancel := context.WithTimeout(ctx, liveWriteTime)
	defer cancel()
	return conn.Write(wctx, websocket.MessageText, v) == nil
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

// activityRefresh asks the activity feed to poll now. The new state arrives
// over the live socket if it changed.
func (s *Server) activityRefresh(w http.ResponseWriter, r *http.Request) {
	s.app.ActivityLive.Kick()
	writeJSON(w, 200, map[string]any{"ok": true})
}

// verifyRefresh asks the verify feed to poll now.
func (s *Server) verifyRefresh(w http.ResponseWriter, r *http.Request) {
	s.app.VerifyLive.Kick()
	writeJSON(w, 200, map[string]any{"ok": true})
}
