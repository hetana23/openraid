package api

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/openraid/openraid/internal/drives"
)

// Cloud drives: WebDAV servers as read-only folders — internal/drives.
func (s *Server) routeDrives() {
	with := func(h func(w http.ResponseWriter, r *http.Request) (any, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if s.drives == nil {
				writeError(w, http.StatusNotImplemented, "cloud drives need a real storage array (snapraid backend)")
				return
			}
			out, err := h(w, r)
			var refused *drives.RefusedError
			switch {
			case errors.Is(err, errHijacked): // answered
			case errors.As(err, &refused):
				writeError(w, http.StatusConflict, refused.Reason)
			case errors.Is(err, drives.ErrNotFound):
				writeError(w, http.StatusNotFound, "no such drive")
			case err != nil:
				slog.Error("cloud drive", "path", r.URL.Path, "err", err)
				writeError(w, http.StatusInternalServerError, err.Error())
			case out != nil:
				writeJSON(w, http.StatusOK, out)
			default:
				w.WriteHeader(http.StatusNoContent)
			}
		}
	}
	read := func(w http.ResponseWriter, r *http.Request) (d drives.Drive, ok bool) { return d, decode(w, r, &d) }
	s.mux.HandleFunc("GET /api/v1/drives", with(func(http.ResponseWriter, *http.Request) (any, error) {
		return s.drives.List(), nil
	}))
	s.mux.HandleFunc("POST /api/v1/drives", with(func(w http.ResponseWriter, r *http.Request) (any, error) {
		d, ok := read(w, r)
		if !ok {
			return nil, errHijacked
		}
		return nil, s.drives.Save(r.Context(), "", d)
	}))
	s.mux.HandleFunc("PUT /api/v1/drives/{name}", with(func(w http.ResponseWriter, r *http.Request) (any, error) {
		d, ok := read(w, r)
		if !ok {
			return nil, errHijacked
		}
		return nil, s.drives.Save(r.Context(), r.PathValue("name"), d)
	}))
	s.mux.HandleFunc("DELETE /api/v1/drives/{name}", with(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, s.drives.Delete(r.Context(), r.PathValue("name"))
	}))
	s.mux.HandleFunc("POST /api/v1/drives/{name}/on", with(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, s.drives.Switch(r.Context(), r.PathValue("name"), false)
	}))
	s.mux.HandleFunc("POST /api/v1/drives/{name}/off", with(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, s.drives.Switch(r.Context(), r.PathValue("name"), true)
	}))
	// Settings that are not saved yet: does the server let us in, and what is there?
	s.mux.HandleFunc("POST /api/v1/drives-test", with(func(w http.ResponseWriter, r *http.Request) (any, error) {
		d, ok := read(w, r)
		if !ok {
			return nil, errHijacked
		}
		f, err := s.drives.Test(r.Context(), r.URL.Query().Get("drive"), d)
		if err != nil {
			return nil, err
		}
		return f, nil
	}))
}
