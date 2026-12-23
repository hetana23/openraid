package apps

import (
	"context"
	"fmt"
	"log/slog"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// The shared account (docs/ko/design-docker.md §4): an app that runs as
// root makes files in the shares that Windows cannot delete, because SMB
// works as nobody:users. Images that know PUID/PGID switch by themselves;
// the others run as `user: "${PUID}:${PGID}"` (공유 계정으로 실행).

// sharedAccount: does this compose user mean nobody:users?
func sharedAccount(u string) bool {
	return slices.Contains([]string{"${PUID}:${PGID}", "$PUID:$PGID", "nobody:users", fmt.Sprintf("%d:%d", PUID, PGID)}, strings.TrimSpace(u))
}

// asRoot: nothing in the file says the service runs as anyone but root.
func (s service) asRoot() bool {
	name, _, _ := strings.Cut(strings.TrimSpace(s.User), ":")
	if name != "" {
		return name == "root" || name == "0"
	}
	p := envValue(s.Environment, "PUID")
	return p == "" || p == "0"
}

// envValue reads one variable of a service's environment (a list of
// NAME=value, or a map).
func envValue(env any, name string) string {
	switch x := env.(type) {
	case []any:
		for _, e := range x {
			if k, v, _ := strings.Cut(fmt.Sprint(e), "="); k == name {
				return v
			}
		}
	case map[string]any:
		if v, ok := x[name]; ok && v != nil {
			return fmt.Sprint(v)
		}
	}
	return ""
}

// writesShares: the service can make files in a shared folder.
func (s service) writesShares() bool {
	return slices.ContainsFunc(s.Volumes, func(v any) bool {
		src := filepath.Clean(volumeSource(v))
		if readOnly(v) {
			return false
		}
		for _, own := range []string{"/mnt/cache/appdata", "/mnt/cache/system"} {
			if src == own || strings.HasPrefix(src, own+"/") {
				return false
			}
		}
		return src == "/mnt/user" || src == "/mnt/cache" || underSafeRoot(src)
	})
}

func readOnly(v any) bool {
	switch x := v.(type) {
	case string:
		parts := strings.Split(x, ":")
		return len(parts) > 2 && slices.Contains(strings.Split(parts[len(parts)-1], ","), "ro")
	case map[string]any:
		ro, _ := x["read_only"].(bool)
		return ro
	}
	return false
}

// genEnv is what OpenRAID fills in for every app's compose file.
func (m *Manager) genEnv(appData string) string {
	return fmt.Sprintf("APPDATA=%s\nPUID=%d\nPGID=%d\nRENDER_GID=%d\nTZ=%s\n", appData, PUID, PGID, renderGID(), m.TZ())
}

// renderGID is the group that may use the graphics card (/dev/dri): an app
// that is not root needs it. Its number differs between images of the OS.
func renderGID() int {
	if g, err := user.LookupGroup("render"); err == nil {
		if n, err := strconv.Atoi(g.Gid); err == nil {
			return n
		}
	}
	return PGID // harmless: it has this one anyway
}

// sharedData lists the app's own folders and files (./config) that its
// services with the shared account write in, by service.
func sharedData(text string) map[string][]string {
	var f composeFile
	if yaml.Unmarshal([]byte(text), &f) != nil {
		return nil
	}
	out := map[string][]string{}
	for name, s := range f.Services {
		if !sharedAccount(s.User) {
			continue
		}
		out[name] = nil
		for _, v := range s.Volumes {
			src := volumeSource(v)
			if rest, ok := strings.CutPrefix(src, "${APPDATA}/"); ok {
				src = "./" + rest
			}
			if !strings.HasPrefix(src, ".") || readOnly(v) {
				continue
			}
			if rel := filepath.Clean(src); filepath.IsLocal(rel) {
				out[name] = append(out[name], rel)
			}
		}
	}
	return out
}

// handOver gives the data a service made as root to the shared account when
// it is switched to it; otherwise it could not write its own database. The
// app stops first, so nothing new is made as root meanwhile.
func (m *Manager) handOver(ctx context.Context, p Paths, name, before, now string) error {
	old := sharedData(before)
	var paths []string
	for svc, rel := range sharedData(now) {
		if _, was := old[svc]; !was {
			paths = append(paths, rel...)
		}
	}
	if len(paths) == 0 || m.FixOwners == nil {
		return nil
	}
	if before != "" {
		if err := m.compose(ctx, p, name, "stop"); err != nil {
			return err
		}
	}
	slices.Sort(paths)
	for _, rel := range slices.Compact(paths) {
		n, err := m.FixOwners(ctx, filepath.Join(p.AppData, name, rel))
		if err != nil {
			return fmt.Errorf("앱 데이터(%s)의 소유자를 바꾸지 못했습니다: %w", rel, err)
		}
		if n > 0 {
			slog.Info("app data handed to the shared account", "app", name, "folder", rel, "entries", n)
		}
	}
	return nil
}
