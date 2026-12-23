package apps

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitHubLogin(t *testing.T) {
	e := newEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer good":
			w.Header().Set("X-OAuth-Scopes", "read:packages")
		case "Bearer noscope":
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
		w.Write([]byte(`{"login":"octo"}`))
	}))
	defer srv.Close()
	old := GitHubAPI
	GitHubAPI = srv.URL
	defer func() { GitHubAPI = old }()
	ctx := context.Background()
	var r *RefusedError
	for _, tok := range []string{"", "bad", "noscope", "a b"} {
		if err := e.m.GitHubLogin(ctx, tok); !errors.As(err, &r) || e.m.GitHubUser() != "" {
			t.Errorf("%q: %v", tok, err)
		}
	}
	if err := e.m.GitHubLogin(ctx, " good\n"); err != nil || e.m.GitHubUser() != "octo" {
		t.Fatal(err, e.m.GitHubUser())
	}
	dir := e.m.DockerConfigDir()
	if b, _ := os.ReadFile(filepath.Join(dir, "config.json")); !strings.Contains(string(b), base64.StdEncoding.EncodeToString([]byte("octo:good"))) {
		t.Errorf("config.json: %s", b)
	}
	// Only ghcr.io gets the login.
	if registryAuth(dir, "ghcr.io/octo/app") == "" || registryAuth(dir, "nginx") != "" || registryAuth(dir, "ghcr.io.evil.example/x") != "" {
		t.Error("login for the wrong registry")
	}
	if err := e.m.GitHubLogout(); err != nil || e.m.GitHubUser() != "" {
		t.Error("logout", err)
	}
}

func TestExplain(t *testing.T) {
	if s := explain("Head https://ghcr.io/v2/x: denied"); !strings.Contains(s, "로그인") {
		t.Error(s)
	}
	if s := explain("docker.io: denied"); s != "docker.io: denied" {
		t.Error(s)
	}
}

func TestExplainPlainWords(t *testing.T) {
	for out, want := range map[string]string{
		"mkdir /mnt/cache/appdata/x: no space left on device":                                             "남은 공간이 없습니다",
		`Error Get "https://registry-1.docker.io/v2/": dial tcp: lookup registry-1.docker.io on [::1]:53`: "인터넷 연결",
	} {
		if s := explain(out); !strings.Contains(s, want) || !strings.HasSuffix(s, out) {
			t.Errorf("%q", s)
		}
	}
}
