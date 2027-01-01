package isofs

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildAndRead(t *testing.T) {
	files := map[string][]byte{"$WinPEDriver$/viostor/viostor.inf": []byte("inf"), "$WinPEDriver$/netkvm/netkvm.sys": bytes.Repeat([]byte("x"), 5000), "empty.txt": {}}
	for i := range 60 { // a folder of several sectors
		files[fmt.Sprintf("many/a file number %02d.txt", i)] = []byte(fmt.Sprint(i))
	}
	b, err := Build("OPENRAID", files)
	if err != nil {
		t.Fatal(err)
	}
	im, err := Open(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	got, err := im.ReadFile("/_winpedriver_/NETKVM/netkvm.sys", 1<<20)
	if err != nil || !bytes.Equal(got, files["$WinPEDriver$/netkvm/netkvm.sys"]) {
		t.Fatalf("read back: %v, %d bytes", err, len(got))
	}
	if es, err := im.ReadDir("many"); err != nil || len(es) != 60 {
		t.Fatalf("many: %v %d", err, len(es))
	}
	if _, err := im.ReadFile("/_winpedriver_/netkvm/netkvm.sys", 100); err == nil {
		t.Fatal("limit ignored")
	}
	if _, err := im.ReadFile("nope", 100); err == nil {
		t.Fatal("found a file that is not there")
	}
	// Another reader agrees, Joliet names included.
	if _, err := exec.LookPath("7z"); err == nil {
		f := filepath.Join(t.TempDir(), "x.iso")
		if err := os.WriteFile(f, b, 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("7z", "l", f).CombinedOutput()
		if err != nil || !strings.Contains(string(out), "$WinPEDriver$") {
			t.Fatalf("7z: %v\n%s", err, out)
		}
	}
}

func TestBuildRefuses(t *testing.T) {
	for _, p := range []string{"", "a//b", "../x", "a/" + strings.Repeat("n", 61)} {
		if _, err := Build("X", map[string][]byte{p: nil}); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
	if _, err := Build("X", map[string][]byte{"a b": nil, "a-b": nil}); err == nil {
		t.Error("two files with one plain name accepted")
	}
}

func TestOpenNotAnImage(t *testing.T) {
	for _, b := range [][]byte{nil, make([]byte, 100), make([]byte, 64*sector)} {
		if _, err := Open(bytes.NewReader(b)); err == nil {
			t.Error("opened something that is not an image")
		}
	}
	// A cut-off image gives errors, never a crash.
	good, _ := Build("X", map[string][]byte{"d/file.txt": []byte("hello")})
	for n := 0; n < len(good); n += 512 {
		if im, err := Open(bytes.NewReader(good[:n])); err == nil {
			_, _ = im.ReadFile("d/file.txt", 100)
		}
	}
}
