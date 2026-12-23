package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/openraid/openraid/internal/config"
	"github.com/openraid/openraid/internal/shares"
)

// SMB shares and users — docs/ko/design-shares.md. Without a share manager
// (development backends) GET /shares falls back to the mock inventory and
// the write endpoints answer 501.

func (s *Server) routeShares() {
	s.mux.HandleFunc("GET /api/v1/shares", s.listShares)
	s.mux.HandleFunc("POST /api/v1/shares", s.withShares(s.createShare))
	s.mux.HandleFunc("PUT /api/v1/shares/{name}", s.withShares(s.updateShare))
	s.mux.HandleFunc("DELETE /api/v1/shares/{name}", s.withShares(s.deleteShare))
	s.mux.HandleFunc("POST /api/v1/shares/{name}/empty-recycle", s.withShares(func(w http.ResponseWriter, r *http.Request) {
		freed, err := s.shares.EmptyRecycle(r.Context(), r.PathValue("name"))
		if err != nil {
			shareError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]int64{"freed": freed})
	}))
	// Make everything in a share changeable over SMB (files apps made as
	// another user).
	s.mux.HandleFunc("POST /api/v1/shares/{name}/fix-owners", s.withShares(func(w http.ResponseWriter, r *http.Request) {
		n, err := s.shares.FixOwners(r.Context(), r.PathValue("name"))
		if err != nil {
			shareError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]int{"fixed": n})
	}))
	// What sharing a folder would do (files whose owner changes, overlaps).
	s.mux.HandleFunc("GET /api/v1/share-folder", s.withShares(func(w http.ResponseWriter, r *http.Request) {
		info, err := s.shares.Folder(r.URL.Query().Get("folder"), r.URL.Query().Get("storage"))
		if err != nil {
			shareError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, info)
	}))
	s.mux.HandleFunc("GET /api/v1/share-users", s.withShares(s.listShareUsers))
	s.mux.HandleFunc("POST /api/v1/share-users", s.withShares(s.createShareUser))
	s.mux.HandleFunc("PUT /api/v1/share-users/{name}/password", s.withShares(s.setSharePassword))
	s.mux.HandleFunc("DELETE /api/v1/share-users/{name}", s.withShares(s.deleteShareUser))
}

func (s *Server) listShares(w http.ResponseWriter, r *http.Request) {
	if s.shares != nil {
		writeJSON(w, http.StatusOK, s.shares.List())
		return
	}
	list(s.inv.Shares)(w, r)
}

func (s *Server) withShares(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.shares == nil {
			writeError(w, http.StatusNotImplemented, "shares need a real storage array (snapraid backend)")
			return
		}
		h(w, r)
	}
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func shareError(w http.ResponseWriter, err error) {
	var refused *shares.RefusedError
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.As(err, &refused):
		writeError(w, http.StatusConflict, refused.Reason)
	case errors.Is(err, shares.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	default:
		slog.Error("shares", "err", err)
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

type shareBody struct {
	Name          string   `json:"name"`
	Comment       string   `json:"comment"`
	Access        string   `json:"access"`
	Users         []string `json:"users"`
	ReadUsers     []string `json:"readUsers"`
	Storage       string   `json:"storage"` // array (default) | cache
	Folder        string   `json:"folder"`  // inside the pool, e.g. data/movie; "" = the name
	Recycle       bool     `json:"recycle"`
	RecycleDays   int      `json:"recycleDays"`
	TimeMachine   bool     `json:"timeMachine"`
	TimeMachineGB int      `json:"timeMachineGB"`
	NFS           string   `json:"nfsMode"`
	NFSHosts      []string `json:"nfsHosts"`
	Disks         []string `json:"disks"`
}

func (b shareBody) share() config.Share {
	st := b.Storage
	if st == "array" {
		st = ""
	}
	return config.Share{Name: b.Name, Comment: b.Comment, Access: b.Access, Users: b.Users, ReadUsers: b.ReadUsers, Storage: st, Folder: b.Folder, Recycle: b.Recycle, RecycleDays: b.RecycleDays, TimeMachine: b.TimeMachine, TimeMachineGB: b.TimeMachineGB, NFS: b.NFS, NFSHosts: b.NFSHosts, Disks: b.Disks}
}

func (s *Server) createShare(w http.ResponseWriter, r *http.Request) {
	var b shareBody
	if decode(w, r, &b) {
		shareError(w, s.shares.CreateShare(r.Context(), b.share()))
	}
}

func (s *Server) updateShare(w http.ResponseWriter, r *http.Request) {
	var b shareBody
	if decode(w, r, &b) {
		shareError(w, s.shares.UpdateShare(r.Context(), r.PathValue("name"), b.share()))
	}
}

func (s *Server) deleteShare(w http.ResponseWriter, r *http.Request) {
	shareError(w, s.shares.DeleteShare(r.Context(), r.PathValue("name")))
}

func (s *Server) listShareUsers(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.shares.Users())
}

func (s *Server) createShareUser(w http.ResponseWriter, r *http.Request) {
	var b struct{ Name, Password string }
	if decode(w, r, &b) {
		shareError(w, s.shares.CreateUser(r.Context(), b.Name, b.Password))
	}
}

func (s *Server) setSharePassword(w http.ResponseWriter, r *http.Request) {
	var b struct{ Password string }
	if decode(w, r, &b) {
		shareError(w, s.shares.SetPassword(r.Context(), r.PathValue("name"), b.Password))
	}
}

func (s *Server) deleteShareUser(w http.ResponseWriter, r *http.Request) {
	shareError(w, s.shares.DeleteUser(r.Context(), r.PathValue("name")))
}
