package replica

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// mount attaches the job's other-NAS share at MountRoot/<job> (read-write
// for a push, read-only for a pull: nothing is ever written to a source)
// and returns its folder and a function that detaches it. The password
// goes in a 0600 credentials file in RAM, removed right after mounting.
func (m *Manager) mount(ctx context.Context, j Job, password string) (string, func(), error) {
	dir := filepath.Join(m.MountRoot, j.Name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	if err := os.MkdirAll(m.CredDir, 0o700); err != nil {
		return "", nil, err
	}
	cred, err := os.CreateTemp(m.CredDir, "cred-")
	if err != nil {
		return "", nil, err
	}
	user := j.User
	if user == "" {
		user = "guest"
	}
	fmt.Fprintf(cred, "username=%s\npassword=%s\n", user, password)
	cred.Close()
	defer os.Remove(cred.Name())
	// nobody:users, like every shared file here; mfsymlinks keeps links.
	mode := "rw"
	if j.Direction == Pull {
		mode = "ro"
	}
	opts := mode + ",credentials=" + cred.Name() + ",iocharset=utf8,noserverino,nobrl,mfsymlinks,uid=65534,gid=100,file_mode=0664,dir_mode=0775"
	res, err := m.Run(ctx, "mount.cifs", "//"+j.Host+"/"+j.Share, dir, "-o", opts)
	if err == nil && res.ExitCode != 0 {
		err = errors.New(mountError(string(res.Output)))
	}
	if err != nil {
		_ = os.Remove(dir)
		return "", nil, fmt.Errorf("대상에 연결하지 못했습니다: %w", err)
	}
	return dir, func() {
		c := context.WithoutCancel(ctx)
		if r, err := m.Run(c, "umount", dir); err != nil || r.ExitCode != 0 {
			_, _ = m.Run(c, "umount", "-l", dir) // busy: let go when free
		}
		_ = os.Remove(dir)
	}, nil
}

// mountError says what mount.cifs's error means.
func mountError(out string) string {
	switch {
	case strings.Contains(out, "Permission denied") || strings.Contains(out, "error(13)"):
		return "아이디 또는 비밀번호가 틀렸거나, 그 공유에 접근 권한이 없습니다"
	case strings.Contains(out, "No such file") || strings.Contains(out, "error(2)"):
		return "그 공유 폴더가 없습니다"
	case strings.Contains(out, "Host is down") || strings.Contains(out, "error(112)") || strings.Contains(out, "error(113)") || strings.Contains(out, "timed out") ||
		strings.Contains(out, "error(115)") || strings.Contains(out, "could not connect"):
		return "그 주소에 연결할 수 없습니다 — 대상 NAS 가 켜져 있는지 확인하세요"
	case strings.Contains(out, "could not resolve"):
		return "그 이름을 찾을 수 없습니다 — IP 주소로 넣어 보세요"
	}
	l := strings.Split(strings.TrimSpace(out), "\n")
	return l[len(l)-1]
}

// Test mounts the other NAS's share and detaches: the "연결 확인" button.
// A push target gets a file written and removed (it must be writable);
// a pull source is only read: its folder must be there. An empty
// password uses the saved one of job old.
func (m *Manager) Test(ctx context.Context, old string, j Job) error {
	if j.Name == "" {
		j.Name = "test"
	}
	if j.Source == "" {
		j.Source = "x"
	}
	if j.Mode == "" {
		j.Mode = Mirror
	}
	j.Schedule = "off"
	if err := check(&j); err != nil {
		return err
	}
	pw := j.Password
	if pw == "" && old != "" {
		pw = m.password(old)
	}
	j.Name = "check-" + j.Name
	mnt, unmount, err := m.mount(ctx, j, pw)
	if err != nil {
		return refuse("%s", err)
	}
	defer unmount()
	if j.Direction == Pull {
		p := filepath.Join(mnt, j.Path)
		if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
			return refuse("연결은 되었지만 그 안에 %q 폴더가 없습니다", j.Path)
		}
		return nil
	}
	probe := filepath.Join(mnt, ".openraid-write-test")
	if err := os.WriteFile(probe, []byte("ok"), 0o644); err != nil {
		return refuse("연결은 되었지만 쓸 수 없습니다 — 그 아이디에 쓰기 권한을 주세요")
	}
	_ = os.Remove(probe)
	return nil
}
