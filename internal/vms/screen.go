package vms

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// maxScreen: a PNG of a 4K screen is far smaller.
const maxScreen = 32 << 20

// Screen is a picture (PNG) of what a VM shows now, for the preview on the
// VM page. QEMU writes it into the VM's run folder; it is read and removed.
func (m *Manager) Screen(ctx context.Context, name string) ([]byte, error) {
	v, err := m.Get(name)
	if err != nil {
		return nil, err
	}
	if v.video() == "none" {
		return nil, refuse("화면 장치가 없는 VM 입니다")
	}
	// One at a time: every browser with the page open asks.
	m.screenMu.Lock()
	defer m.screenMu.Unlock()
	rd := m.run(name)
	file := filepath.Join(rd, "screen.png")
	_ = os.Remove(file)
	defer os.Remove(file)
	cmd, err := json.Marshal(map[string]any{"execute": "screendump", "arguments": map[string]string{"filename": file, "format": "png"}})
	if err != nil {
		return nil, err
	}
	if _, err := m.QMP(ctx, filepath.Join(rd, "qmp.sock"), string(cmd)); err != nil {
		return nil, refuse("VM 이 꺼져 있습니다")
	}
	return readScreen(file)
}

// readScreen reads the picture. The folder belongs to the user QEMU runs as,
// openraidd is root: never follow a link, and take nothing but a picture.
func readScreen(file string) ([]byte, error) {
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxScreen {
		return nil, fmt.Errorf("%s: not a picture", file)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxScreen))
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")) {
		return nil, errors.New("not a PNG picture")
	}
	return b, nil
}
