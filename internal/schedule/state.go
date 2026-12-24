package schedule

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"time"

	"github.com/robfig/cron/v3"
)

// state is what must outlive a restart (the OS runs from RAM): when the
// catch-up tasks last ran, and what was already told.
type state struct {
	Ran  map[string]time.Time `json:"ran"`
	Told map[string]string    `json:"told"`
}

// load reads the file once it is there: it lives on the array, which starts
// after the scheduler. What happened before that stays. s.mu is held.
func (s *Scheduler) load() {
	if s.st.Ran == nil {
		s.st = state{Ran: map[string]time.Time{}, Told: map[string]string{}}
	}
	if s.loaded || s.Path == "" {
		return
	}
	b, err := os.ReadFile(s.Path)
	if err != nil {
		return
	}
	s.loaded = true
	var f state
	if err := json.Unmarshal(b, &f); err != nil {
		slog.Warn("schedule state", "err", err) // written anew
		return
	}
	for k, v := range f.Ran {
		if _, ok := s.st.Ran[k]; !ok {
			s.st.Ran[k] = v
		}
	}
	for k, v := range f.Told {
		if _, ok := s.st.Told[k]; !ok {
			s.st.Told[k] = v
		}
	}
}

// save never creates the folder: without the array it would end up in RAM,
// under the mount point. s.mu is held.
func (s *Scheduler) save() {
	if s.Path == "" {
		return
	}
	b, _ := json.Marshal(s.st)
	err := os.WriteFile(s.Path+".tmp", b, 0o600)
	if err == nil {
		err = os.Rename(s.Path+".tmp", s.Path)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("schedule state", "err", err)
	}
}

// Once tells whether value is new for key, also across restarts.
func (s *Scheduler) Once(key, value string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	if s.st.Told[key] == value {
		return false
	}
	s.st.Told[key] = value
	s.save()
	return true
}

// run runs an entry. Catch-up tasks run one at a time and are noted when
// they were not cut short.
func (s *Scheduler) run(e Entry) {
	if !e.CatchUp {
		e.Run()
		return
	}
	s.one.Lock()
	defer s.one.Unlock()
	start := time.Now()
	e.Run()
	if s.ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	s.st.Ran[e.Name] = start
	s.save()
}

// missed lists the catch-up tasks whose time has passed since they last ran.
func (s *Scheduler) missed(now time.Time) (out []Entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	for _, e := range s.entries {
		sp, err := cron.ParseStandard(e.Spec)
		if err != nil || !e.CatchUp {
			continue
		}
		// A time in the future comes from a clock that was wrong.
		if last := s.st.Ran[e.Name].In(time.Local); last.IsZero() || last.After(now) || !sp.Next(last).After(now) {
			out = append(out, e)
		}
	}
	return out
}

// CatchUp runs the tasks missed while the NAS was off, each once.
func (s *Scheduler) CatchUp() {
	for _, e := range s.missed(time.Now().In(time.Local)) {
		if s.ctx.Err() != nil {
			return
		}
		slog.Info("missed task starting", "task", e.Name)
		s.run(e)
	}
}
