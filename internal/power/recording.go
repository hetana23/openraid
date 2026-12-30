package power

import (
	"bytes"
	"errors"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

// recorders are programs that save a live stream or convert a video; stopping
// one in the middle loses what cannot be fetched again. Apps start them as
// processes of their own, which the host sees. Not aria2c: it often runs all
// the time as a download server.
var recorders = map[string]bool{
	"streamlink": true, "yt-dlp": true, "yt_dlp": true, "youtube-dl": true, "ytarchive": true,
	"ffmpeg": true, "minyami": true, "N_m3u8DL-RE": true, "N_m3u8DL-CLI": true,
}

// unfinished are the names downloads have until they are complete. Not
// qBittorrent's (.!qB): a torrent can take days and goes on by itself.
var unfinished = regexp.MustCompile(`\.(part\d*|partial|download|crdownload)$`)

// Recording names a recorder that runs now, or the file an app is
// downloading; "" when there is none.
func Recording() string {
	if r := recording("/proc"); r != "" {
		return r
	}
	return downloading("/proc")
}

// RecordingIn: a recorder or an unfinished download runs in this container.
// One whose file is on a pool that broke does not count: what it writes is
// lost already, and it would hold up the repair for good.
func RecordingIn(container string) bool { return recordingIn("/proc", container) }

func recordingIn(proc, container string) bool {
	if container == "" {
		return false
	}
	dirs, _ := filepath.Glob(filepath.Join(proc, "[0-9]*"))
	for _, d := range dirs {
		if b, err := os.ReadFile(filepath.Join(d, "cgroup")); err != nil || !bytes.Contains(b, []byte(container)) {
			continue
		}
		cmd, _ := os.ReadFile(filepath.Join(d, "cmdline"))
		busy := len(cmd) > 0 && recorders[program(strings.Split(string(bytes.TrimRight(cmd, "\x00")), "\x00"))]
		broken := false
		fds, _ := os.ReadDir(filepath.Join(d, "fd"))
		for _, f := range fds {
			p := filepath.Join(d, "fd", f.Name())
			if _, err := os.Stat(p); errors.Is(err, syscall.ENOTCONN) {
				broken = true
				continue
			}
			to, err := os.Readlink(p)
			busy = busy || err == nil && unfinished.MatchString(to) && writes(filepath.Join(d, "fdinfo", f.Name()))
		}
		if busy && !broken {
			return true
		}
	}
	return false
}

// downloading finds a file that a container has open for writing under an
// unfinished name: apps that download by themselves start no program.
func downloading(proc string) string {
	dirs, _ := filepath.Glob(filepath.Join(proc, "[0-9]*"))
	for _, d := range dirs {
		if b, err := os.ReadFile(filepath.Join(d, "cgroup")); err != nil || !bytes.Contains(b, []byte("docker")) {
			continue
		}
		fds, _ := os.ReadDir(filepath.Join(d, "fd"))
		for _, f := range fds {
			to, err := os.Readlink(filepath.Join(d, "fd", f.Name()))
			if err == nil && unfinished.MatchString(to) && writes(filepath.Join(d, "fdinfo", f.Name())) {
				return path.Base(to)
			}
		}
	}
	return ""
}

// writes reads the open flags (octal; the low two bits are the access mode).
func writes(fdinfo string) bool {
	b, _ := os.ReadFile(fdinfo)
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, "flags:"); ok {
			n, err := strconv.ParseUint(strings.TrimSpace(v), 8, 64)
			return err == nil && n&3 != 0
		}
	}
	return false
}

func recording(proc string) string {
	files, _ := filepath.Glob(filepath.Join(proc, "[0-9]*", "cmdline"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil || len(b) == 0 {
			continue // ended, or a kernel thread
		}
		if n := program(strings.Split(string(bytes.TrimRight(b, "\x00")), "\x00")); recorders[n] {
			return n
		}
	}
	return ""
}

// program is the name of what runs: for python and node the script's.
func program(args []string) string {
	name := path.Base(args[0])
	if !strings.HasPrefix(name, "python") && name != "node" {
		return name
	}
	for i, a := range args[1:] {
		if a == "-m" && i+2 < len(args) {
			return args[i+2]
		}
		if !strings.HasPrefix(a, "-") {
			return path.Base(a)
		}
	}
	return name
}
