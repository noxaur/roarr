package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/noxaur/roarr/internal/app"
)

func (s *Server) verifyRoutes(guarded func(string, http.HandlerFunc)) {
	guarded("GET /api/verify", s.verifyList)
	guarded("POST /api/verify/refresh", s.verifyRefresh)
	guarded("GET /api/verify/{hash}", s.verifyGet)
	guarded("POST /api/verify/{hash}/recheck", s.verifyRecheck)
	guarded("POST /api/verify/{hash}/regrab", s.verifyRegrab)
	guarded("POST /api/verify/{hash}/dismiss", s.verifyDismiss)
}

// Admin asks for ?summary=1 because its counts come from the live verify feed.
func (s *Server) verifyList(w http.ResponseWriter, r *http.Request) {
	v := s.app.Verify
	q := r.URL.Query()
	items := []app.VerifyRecord{}
	if q.Get("summary") != "1" {
		seriesID, _ := strconv.Atoi(q.Get("seriesId"))
		movieID, _ := strconv.Atoi(q.Get("movieId"))
		items = v.Records(seriesID, movieID)
		if level := q.Get("level"); level != "" {
			items = slices.DeleteFunc(items, func(rec app.VerifyRecord) bool {
				return rec.Verdict == nil || string(rec.Verdict.Level) != level
			})
		}
	}
	writeJSON(w, 200, map[string]any{"enabled": v.Enabled(), "items": items, "tools": v.Tools()})
}

func (s *Server) verifyGet(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.app.Verify.Record(r.PathValue("hash"))
	if !ok {
		writeErr(w, 404, errors.New("download not verified"))
		return
	}
	writeJSON(w, 200, rec)
}

func (s *Server) verifyRecheck(w http.ResponseWriter, r *http.Request) {
	// ffmpeg on a large file takes a while; do not die with the browser.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Minute)
	defer cancel()
	rec, err := s.app.Verify.Recheck(ctx, r.PathValue("hash"))
	if err != nil {
		writeErr(w, verifyStatus(s, r, err), err)
		return
	}
	writeJSON(w, 200, rec)
}

func (s *Server) verifyRegrab(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 4*time.Minute)
	defer cancel()
	rec, err := s.app.Verify.Regrab(ctx, r.PathValue("hash"), false)
	if err != nil {
		writeErr(w, verifyStatus(s, r, err), err)
		return
	}
	writeJSON(w, 200, rec)
}

func (s *Server) verifyDismiss(w http.ResponseWriter, r *http.Request) {
	rec, err := s.app.Verify.DismissFile(r.PathValue("hash"), r.URL.Query().Get("file"))
	if err != nil {
		writeErr(w, verifyStatus(s, r, err), err)
		return
	}
	writeJSON(w, 200, rec)
}

func verifyStatus(s *Server, r *http.Request, err error) int {
	if _, ok := s.app.Verify.Record(r.PathValue("hash")); !ok {
		return 404
	}
	if errors.Is(err, app.ErrVerifyNotReady) {
		return http.StatusConflict
	}
	return statusFor(err)
}
