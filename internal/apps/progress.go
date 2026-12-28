package apps

import (
	"regexp"
	"strconv"
	"strings"
)

// UpdateProgress is one app in the current run of updates: the updates from
// the first one started until none is left. The page shows it also after it
// was closed and opened again.
type UpdateProgress struct {
	State   string `json:"state"`           // running | done | failed
	Stage   string `json:"stage,omitempty"` // pull | wait | start | check | undo
	Percent int    `json:"percent"`         // of the whole update
	Bytes   int64  `json:"bytes,omitempty"` // downloaded so far
}

// How far the whole update is when a stage starts; pulling is most of it.
var stagePercent = map[string]int{"pull": 0, "wait": 80, "start": 80, "check": 88, "undo": 88}

// updateBegins and updateEnds are called with m.mu held.
func (m *Manager) updateBegins(name string) {
	others := false
	for n, op := range m.ops {
		others = others || (op == "update" && n != name)
	}
	if !others {
		m.run = map[string]UpdateProgress{}
	}
	m.run[name] = UpdateProgress{State: "running", Stage: "pull"}
}

func (m *Manager) updateEnds(name string, err error) {
	p := UpdateProgress{State: "done", Percent: 100}
	if err != nil {
		p.State = "failed"
	}
	m.run[name] = p
}

func (m *Manager) stage(name, stage string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.run[name]
	p.Stage, p.Percent = stage, max(p.Percent, stagePercent[stage])
	m.run[name] = p
}

// pulling returns what reads the output of "compose pull" for an app.
func (m *Manager) pulling(name string) func(string) {
	var p pull
	return func(line string) {
		if !p.line(line) {
			return
		}
		f, n := p.progress()
		m.mu.Lock()
		defer m.mu.Unlock()
		u := m.run[name]
		// Sizes become known on the way: never go back.
		u.Percent, u.Bytes = max(u.Percent, int(f*float64(stagePercent["start"]))), max(u.Bytes, n)
		m.run[name] = u
	}
}

// pull adds up the layers of the images being pulled.
type pull struct {
	layers map[string]*layer
}

type layer struct {
	size, got int64   // bytes; size 0: not known (yet)
	here      bool    // it was here before
	done      float64 // 0 to 1, with unpacking
}

// e.g. " 4bda9ae471e2 Downloading [=====>    ]  6.29MB/12.02MB"
var layerLine = regexp.MustCompile(`^\s*([0-9a-f]{12}) (Pulling fs layer|Waiting|Downloading|Verifying Checksum|Download complete|Extracting|Pull complete|Already exists)\s*(?:\[.*\]\s*([0-9.]+[a-zA-Z]+)/([0-9.]+[a-zA-Z]+))?`)

// Unpacking takes time too, most of all on a hard disk.
const downloadShare = 0.7

func (p *pull) line(s string) bool {
	f := layerLine.FindStringSubmatch(s)
	if f == nil {
		return false
	}
	if p.layers == nil {
		p.layers = map[string]*layer{}
	}
	l := p.layers[f[1]]
	if l == nil {
		l = &layer{}
		p.layers[f[1]] = l
	}
	cur, size := humanSize(f[3]), humanSize(f[4])
	part := 0.0
	if size > 0 {
		part = min(float64(cur)/float64(size), 1)
	}
	switch f[2] {
	case "Downloading":
		l.size, l.got = max(l.size, size), max(l.got, cur)
		l.done = max(l.done, part*downloadShare)
	case "Verifying Checksum", "Download complete":
		l.got = l.size
		l.done = max(l.done, downloadShare)
	case "Extracting":
		l.size = max(l.size, size)
		l.got = l.size
		l.done = max(l.done, downloadShare+part*(1-downloadShare))
	case "Pull complete":
		l.done = 1
	case "Already exists":
		l.here = true
	}
	return true
}

// progress is the part done (0 to 1) and the bytes downloaded. A layer whose
// size is not known yet counts as an average one.
func (p *pull) progress() (float64, int64) {
	var known, n, got int64
	for _, l := range p.layers {
		if !l.here && l.size > 0 {
			known += l.size
			n++
			got += l.got
		}
	}
	avg := 1.0
	if n > 0 {
		avg = float64(known) / float64(n)
	}
	var sum, done float64
	for _, l := range p.layers {
		if l.here {
			continue
		}
		w := avg
		if l.size > 0 {
			w = float64(l.size)
		}
		sum += w
		done += w * l.done
	}
	if sum == 0 {
		return 0, 0
	}
	return done / sum, got
}

// humanSize reads Docker's sizes: "948B", "65.54kB", "12.02MB".
func humanSize(s string) int64 {
	i := strings.IndexFunc(s, func(r rune) bool { return r != '.' && (r < '0' || r > '9') })
	if i < 0 {
		return 0
	}
	v, err := strconv.ParseFloat(s[:i], 64)
	unit, ok := map[string]float64{"B": 1, "kB": 1e3, "MB": 1e6, "GB": 1e9}[s[i:]]
	if err != nil || !ok {
		return 0
	}
	return int64(v * unit)
}
