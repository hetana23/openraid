package power

import (
	"bytes"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// recorders are programs that save a live stream or convert a video; stopping
// one in the middle loses what cannot be fetched again. Apps start them as
// processes of their own, which the host sees. Not aria2c: it often runs all
// the time as a download server.
var recorders = map[string]bool{
	"streamlink": true, "yt-dlp": true, "yt_dlp": true, "youtube-dl": true, "ytarchive": true,
	"ffmpeg": true, "minyami": true, "N_m3u8DL-RE": true, "N_m3u8DL-CLI": true,
}

// Recording names a recorder that runs now, "" when there is none.
func Recording() string { return recording("/proc") }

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
