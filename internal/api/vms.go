package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/coder/websocket"

	"github.com/openraid/openraid/internal/vms"
)

// Virtual machines — docs/ko/design-vms.md. Without a manager (development
// backends) the list is the mock inventory's.

func (s *Server) routeVMs() {
	with := func(h func(w http.ResponseWriter, r *http.Request) (any, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if s.vms == nil {
				writeError(w, http.StatusNotImplemented, "VMs need a real storage array (snapraid backend)")
				return
			}
			out, err := h(w, r)
			var refused *vms.RefusedError
			switch {
			case errors.Is(err, errHijacked):
			case errors.As(err, &refused):
				writeError(w, http.StatusConflict, refused.Reason)
			case errors.Is(err, vms.ErrNotFound):
				writeError(w, http.StatusNotFound, "no such VM")
			case err != nil:
				slog.Error("vm", "path", r.URL.Path, "err", err)
				writeError(w, http.StatusInternalServerError, err.Error())
			case out != nil:
				writeJSON(w, http.StatusOK, out)
			default:
				w.WriteHeader(http.StatusNoContent)
			}
		}
	}
	s.mux.HandleFunc("GET /api/v1/vms", func(w http.ResponseWriter, r *http.Request) {
		if s.vms == nil {
			list(s.inv.VMs)(w, r)
			return
		}
		writeJSON(w, http.StatusOK, s.vms.List(r.Context()))
	})
	save := func(w http.ResponseWriter, r *http.Request) (vms.VM, error) {
		var v vms.VM
		if !decode(w, r, &v) {
			return v, http.ErrBodyNotAllowed
		}
		return v, nil
	}
	s.mux.HandleFunc("POST /api/v1/vms", func(w http.ResponseWriter, r *http.Request) {
		v, err := save(w, r)
		if err != nil {
			return
		}
		with(func(http.ResponseWriter, *http.Request) (any, error) { return nil, s.vms.Create(v) })(w, r)
	})
	s.mux.HandleFunc("PUT /api/v1/vms/{name}", func(w http.ResponseWriter, r *http.Request) {
		v, err := save(w, r)
		if err != nil {
			return
		}
		v.Name = r.PathValue("name")
		with(func(_ http.ResponseWriter, r *http.Request) (any, error) { return nil, s.vms.Update(r.Context(), v) })(w, r)
	})
	s.mux.HandleFunc("DELETE /api/v1/vms/{name}", with(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, s.vms.Delete(r.Context(), r.PathValue("name"), r.URL.Query().Get("disk") == "1")
	}))
	s.mux.HandleFunc("POST /api/v1/vms/{name}/start", with(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, s.vms.Start(context.WithoutCancel(r.Context()), r.PathValue("name"))
	}))
	s.mux.HandleFunc("POST /api/v1/vms/{name}/stop", with(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, s.vms.Stop(r.Context(), r.PathValue("name"), r.URL.Query().Get("force") == "1")
	}))
	s.mux.HandleFunc("GET /api/v1/vms/{name}/console", with(s.vmConsole))
	s.mux.HandleFunc("GET /api/v1/vms/{name}/screen", with(func(w http.ResponseWriter, r *http.Request) (any, error) {
		b, err := s.vms.Screen(r.Context(), r.PathValue("name"))
		if err != nil {
			return nil, err
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(b)
		return nil, errHijacked
	}))
	s.mux.HandleFunc("GET /api/v1/vms/{name}/snapshots", with(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return s.vms.Snapshots(r.PathValue("name"))
	}))
	s.mux.HandleFunc("POST /api/v1/vms/{name}/snapshots", with(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Label string `json:"label"`
		}
		if !decode(w, r, &body) {
			return nil, errHijacked
		}
		return s.vms.TakeSnapshot(r.Context(), r.PathValue("name"), body.Label)
	}))
	s.mux.HandleFunc("POST /api/v1/vms/{name}/snapshots/{id}/restore", with(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, s.vms.RestoreSnapshot(r.Context(), r.PathValue("name"), r.PathValue("id"))
	}))
	s.mux.HandleFunc("DELETE /api/v1/vms/{name}/snapshots/{id}", with(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, s.vms.DeleteSnapshot(r.PathValue("name"), r.PathValue("id"))
	}))
	s.mux.HandleFunc("POST /api/v1/vms/{name}/clone", with(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Name string `json:"name"`
		}
		if !decode(w, r, &body) {
			return nil, errHijacked
		}
		return nil, s.vms.Clone(r.Context(), r.PathValue("name"), body.Name)
	}))
	s.mux.HandleFunc("GET /api/v1/vm-options", with(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return s.vms.Options(r.Context()), nil
	}))
	s.mux.HandleFunc("GET /api/v1/vms/{name}/command", with(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		args, err := s.vms.Command(r.PathValue("name"))
		return map[string]any{"args": args}, err
	}))
	s.mux.HandleFunc("GET /api/v1/vm-devices", with(func(http.ResponseWriter, *http.Request) (any, error) {
		return s.vms.Devices(), nil
	}))
	s.mux.HandleFunc("GET /api/v1/isos", with(func(http.ResponseWriter, *http.Request) (any, error) {
		l, err := s.vms.ISOs()
		return l, err
	}))
	// Images already on the NAS (HDD shares or SSD pool): browse, then link.
	s.mux.HandleFunc("GET /api/v1/iso-files", with(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return vms.BrowseISOs(r.URL.Query().Get("root"), r.URL.Query().Get("path"))
	}))
	s.mux.HandleFunc("POST /api/v1/iso-links", with(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Root string `json:"root"`
			Path string `json:"path"`
		}
		if !decode(w, r, &body) {
			return nil, errHijacked
		}
		name, err := s.vms.LinkISO(body.Root, body.Path)
		if err != nil {
			return nil, err
		}
		return map[string]string{"name": name}, nil
	}))
	s.mux.HandleFunc("PUT /api/v1/isos/{name}", with(s.uploadISO))
	s.mux.HandleFunc("DELETE /api/v1/isos/{name}", with(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		p, err := s.vms.ISOPath(r.PathValue("name"))
		if err != nil {
			return nil, err
		}
		return nil, os.Remove(p)
	}))
}

// vmConsole connects the browser (noVNC) to the VM's screen. The VNC
// socket is local; the session cookie and the same-origin check protect it.
func (s *Server) vmConsole(w http.ResponseWriter, r *http.Request) (any, error) {
	sock, err := s.vms.Console(r.PathValue("name"))
	if err != nil {
		return nil, err
	}
	vnc, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		return nil, &vms.RefusedError{Reason: "VM 이 꺼져 있습니다"}
	}
	defer vnc.Close()
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"binary"}})
	if err != nil {
		return nil, nil // Accept has answered
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	go func() {
		_, _ = io.Copy(vnc, c)
		vnc.Close()
	}()
	_, _ = io.Copy(c, vnc)
	_ = c.Close()
	return nil, errHijacked
}

// errHijacked: the connection is gone, there is nothing to answer.
var errHijacked = errors.New("hijacked")

// uploadISO streams an installation image to disk (they are gigabytes).
func (s *Server) uploadISO(_ http.ResponseWriter, r *http.Request) (any, error) {
	dst, err := s.vms.ISOPath(r.PathValue("name"))
	if err != nil {
		return nil, err
	}
	tmp := dst + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o664)
	if err != nil {
		return nil, err
	}
	_, err = io.Copy(f, r.Body)
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(tmp) // cancelled or disk full
		return nil, err
	}
	if s.vms.Chown != nil {
		_ = s.vms.Chown(tmp)
	}
	return nil, os.Rename(tmp, dst)
}
