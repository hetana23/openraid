package apps

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openraid/openraid/internal/config"
)

// Private images on GitHub's registry need a login. It is kept the way
// Docker does (config.json, read by docker-compose through DOCKER_CONFIG), on
// the boot USB, and is not part of the settings backup.

const ghcr = "ghcr.io"

// GitHubAPI answers whose token it is (replaced in tests).
var GitHubAPI = "https://api.github.com"

type dockerAuth struct {
	Auth string `json:"auth"` // base64 of user:token
}

type dockerConfig struct {
	Auths map[string]dockerAuth `json:"auths"`
}

// DockerConfigDir is where the login is kept (DOCKER_CONFIG).
func (m *Manager) DockerConfigDir() string { return filepath.Join(filepath.Dir(m.Dir), "docker") }

// login reads the saved login for ghcr.io; empty when there is none.
func login(dir string) (user, token string) {
	b, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		return "", ""
	}
	var c dockerConfig
	if json.Unmarshal(b, &c) != nil {
		return "", ""
	}
	raw, _ := base64.StdEncoding.DecodeString(c.Auths[ghcr].Auth)
	user, token, _ = strings.Cut(string(raw), ":")
	return user, token
}

// GitHubUser is the account logged in to ghcr.io, "" if none.
func (m *Manager) GitHubUser() string {
	u, _ := login(m.DockerConfigDir())
	return u
}

// GitHubLogin checks a token with GitHub and saves it.
func (m *Manager) GitHubLogin(ctx context.Context, token string) error {
	if err := m.checkWritable(); err != nil {
		return err
	}
	token = strings.TrimSpace(token)
	if token == "" || strings.ContainsAny(token, " \r\n\t:") {
		return &RefusedError{Reason: "토큰이 올바르지 않습니다. ghp_ 로 시작하는 토큰 전체를 붙여 넣으세요"}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, GitHubAPI+"/user", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "openraid")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return &RefusedError{Reason: "GitHub 에 연결하지 못했습니다. 인터넷 연결을 확인하세요"}
	}
	defer resp.Body.Close()
	var who struct {
		Login string `json:"login"`
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return &RefusedError{Reason: "GitHub 이 이 토큰을 받지 않습니다. 잘못 복사했거나 만료된 토큰입니다"}
	case resp.StatusCode != http.StatusOK:
		return &RefusedError{Reason: "GitHub 이 확인해 주지 않았습니다 (" + resp.Status + "). 잠시 뒤 다시 해 보세요"}
	case json.NewDecoder(resp.Body).Decode(&who) != nil || who.Login == "":
		return &RefusedError{Reason: "GitHub 의 답을 읽지 못했습니다"}
	}
	// Only classic tokens name their scopes, and only they work for packages.
	scopes := resp.Header.Get("X-OAuth-Scopes")
	if !strings.Contains(scopes, "read:packages") && !strings.Contains(scopes, "write:packages") {
		return &RefusedError{Reason: "이 토큰에는 이미지를 받을 권한이 없습니다. read:packages 를 체크한 classic 토큰을 만드세요"}
	}
	b, err := json.Marshal(dockerConfig{Auths: map[string]dockerAuth{
		ghcr: {Auth: base64.StdEncoding.EncodeToString([]byte(who.Login + ":" + token))},
	}})
	if err != nil {
		return err
	}
	return writeSecret(filepath.Join(m.DockerConfigDir(), "config.json"), b)
}

// GitHubLogout forgets the login. Images already here keep working.
func (m *Manager) GitHubLogout() error {
	if err := m.checkWritable(); err != nil {
		return err
	}
	f := filepath.Join(m.DockerConfigDir(), "config.json")
	if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	config.SyncFS(filepath.Dir(f))
	return nil
}

func writeSecret(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	config.SyncFS(tmp)
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	config.SyncFS(path)
	return nil
}

// registryAuth is the Engine API's login header for an image, "" if none.
func registryAuth(dir, ref string) string {
	user, token := login(dir)
	if user == "" || !strings.HasPrefix(ref, ghcr+"/") {
		return ""
	}
	b, _ := json.Marshal(map[string]string{"username": user, "password": token, "serveraddress": ghcr})
	return base64.URLEncoding.EncodeToString(b)
}

// explain adds what to do about a failure whose own words do not say it.
func explain(out string) string {
	l := strings.ToLower(out)
	if strings.Contains(l, ghcr) && (strings.Contains(l, "denied") || strings.Contains(l, "unauthorized")) {
		return out + "\n비공개 이미지이면 Docker 설정에서 GitHub 에 로그인하세요. 이미 로그인했으면 토큰이 만료되었을 수 있습니다."
	}
	switch {
	case strings.Contains(l, "no space left on device"):
		return "Docker 를 두는 디스크에 남은 공간이 없습니다. 파일이나 쓰지 않는 이미지를 지운 뒤 다시 하세요.\n" + out
	case strings.Contains(l, "download failed after") || strings.Contains(l, "no such host") || strings.Contains(l, "dial tcp: lookup") || strings.Contains(l, "tls handshake timeout") || strings.Contains(l, "failed to resolve"):
		return "이미지를 내려받지 못했습니다. 인터넷 연결을 확인하고 다시 하세요.\n" + out
	}
	return out
}
