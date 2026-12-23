package apps

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRootInShares(t *testing.T) {
	const warn = "공유 계정으로 실행"
	for name, tc := range map[string]struct {
		body string
		warn bool
	}{
		"root":           {"volumes: [\"/mnt/user/movie:/media\"]", true},
		"long form":      {"volumes: [{type: bind, source: /mnt/user/movie, target: /m}]", true},
		"user root":      {"user: root\n    volumes: [\"/mnt/user/movie:/media\"]", true},
		"PUID 0":         {"environment: {PUID: 0}\n    volumes: [\"/mnt/disk1/movie:/media\"]", true},
		"read-only":      {"volumes: [\"/mnt/user/movie:/media:ro\"]", false},
		"long read-only": {"volumes: [{type: bind, source: /mnt/user/movie, target: /m, read_only: true}]", false},
		"own data":       {"volumes: [\"./config:/config\", \"/mnt/cache/appdata/x:/x\"]", false},
		"shared account": {"user: \"${PUID}:${PGID}\"\n    volumes: [\"/mnt/user/movie:/media\"]", false},
		"by name":        {"user: nobody:users\n    volumes: [\"/mnt/user/movie:/media\"]", false},
		"a number":       {"user: 1000\n    volumes: [\"/mnt/user/movie:/media\"]", false},
		"PUID in a list": {"environment: [\"PUID=65534\"]\n    volumes: [\"/mnt/user/movie:/media\"]", false},
		"PUID in a map":  {"environment: {PUID: 65534}\n    volumes: [\"/mnt/user/movie:/media\"]", false},
	} {
		r := analyze("services:\n  a:\n    image: x\n    " + tc.body + "\n")
		if len(r.Errors) > 0 {
			t.Errorf("%s: %v", name, r.Errors)
		}
		if got := slices.ContainsFunc(r.Warnings, func(w string) bool { return strings.Contains(w, warn) }); got != tc.warn {
			t.Errorf("%s: warnings %q", name, r.Warnings)
		}
	}
}

// Switching an installed app: it stops, its own data changes hands, then it
// starts; a database next to it with its own account is left alone.
func TestHandOver(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.m.FixOwners = func(_ context.Context, p string) (int, error) {
		rel, _ := filepath.Rel(e.paths.AppData, p)
		e.calls = append(e.calls, "fix "+rel)
		return 1, nil
	}
	file := func(user string) string {
		return "services:\n  tv:\n    image: x\n" + user + "    volumes: [\"./config:/config\", \"./web:/web:ro\", \"../other:/o\", \"/mnt/user/movie:/media\"]\n  db:\n    image: postgres\n    volumes: [\"./db:/data\"]\n"
	}
	if err := e.m.Create(ctx, Input{Name: "tv", Compose: file("")}, true); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(e.joined(), "fix ") {
		t.Fatalf("nothing to hand over:\n%s", e.joined())
	}
	e.calls = nil
	shared := file("    user: \"${PUID}:${PGID}\"\n")
	if err := e.m.Update(ctx, Input{Name: "tv", Compose: shared}, true); err != nil {
		t.Fatal(err)
	}
	all := e.joined()
	stop, fix, up := strings.Index(all, " stop"), strings.Index(all, "fix tv/config"), strings.Index(all, " up -d")
	if stop < 0 || fix < stop || up < fix || strings.Count(all, "fix ") != 1 {
		t.Errorf("want stop, fix ./config only, up:\n%s", all)
	}
	// Saved again: nothing more to do.
	e.calls = nil
	e.m.Update(ctx, Input{Name: "tv", Compose: shared}, true)
	if all := e.joined(); strings.Contains(all, "fix ") || strings.Contains(all, " stop") {
		t.Errorf("already switched:\n%s", all)
	}
	if b, _ := os.ReadFile(filepath.Join(e.m.EnvDir, "tv.env")); !strings.Contains(string(b), "PUID=65534\nPGID=100\nRENDER_GID=") {
		t.Errorf("env: %s", b)
	}
}

func TestSharedAccountForm(t *testing.T) {
	base := "services:\n  tv:\n    image: x\n    restart: unless-stopped\n    devices: [\"/dev/dri:/dev/dri\"]\n"
	for _, u := range []string{"${PUID}:${PGID}", "nobody:users", "65534:100"} {
		f, err := ReadForm("tv", base+"    user: \""+u+"\"\n    group_add: [\"${RENDER_GID}\"]\n")
		if err != nil || !f[0].SharedAccount {
			t.Errorf("%s: %+v %v", u, f, err)
		}
	}
	if f, err := ReadForm("tv", base); err != nil || f[0].SharedAccount {
		t.Errorf("no user: %+v %v", f, err)
	}
	for _, bad := range []string{"    user: \"1000\"\n", "    group_add: [\"44\"]\n", "    user: nobody:users\n    group_add: [\"7\"]\n"} {
		if _, err := ReadForm("tv", base+bad); err == nil {
			t.Errorf("the form would lose:\n%s", bad)
		}
	}
}
