// Package schedule runs maintenance on cron schedules (e.g. nightly parity
// sync, weekly scrub) — design-snapraid-backend.md §4.
package schedule

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/robfig/cron/v3"
)

// Off disables an entry.
const Off = "off"

// Entry is one scheduled task.
type Entry struct {
	Name string
	Spec string // standard 5-field cron, or "off"
	Run  func()
	// CatchUp: run it after the start when its time passed while the NAS was
	// off (state.go).
	CatchUp bool
}

// Start schedules entries in local time until ctx ends. Invalid specs are
// rejected up front (config validation should already have caught them).
func Start(ctx context.Context, entries []Entry) error {
	c := cron.New(cron.WithLocation(time.Local))
	for _, e := range entries {
		if e.Spec == Off || e.Spec == "" {
			slog.Info("schedule disabled", "task", e.Name)
			continue
		}
		e := e
		if _, err := c.AddFunc(e.Spec, func() {
			slog.Info("scheduled task starting", "task", e.Name)
			e.Run()
		}); err != nil {
			return fmt.Errorf("schedule %s %q: %w", e.Name, e.Spec, err)
		}
		next := mustNext(e.Spec)
		slog.Info("scheduled", "task", e.Name, "spec", e.Spec, "next", next.Format(time.RFC3339))
	}
	c.Start()
	go func() {
		<-ctx.Done()
		<-c.Stop().Done()
	}()
	return nil
}

func mustNext(spec string) time.Time {
	s, err := cron.ParseStandard(spec)
	if err != nil {
		return time.Time{}
	}
	return s.Next(time.Now())
}

// Scheduler runs a set of entries that can be replaced while running —
// settings changes apply without restarting the daemon.
type Scheduler struct {
	Path string // where the last runs are kept (state.go); set before use

	ctx     context.Context
	one     sync.Mutex // one catch-up task at a time
	mu      sync.Mutex
	c       *cron.Cron
	entries []Entry
	st      state
	loaded  bool
}

// NewScheduler stops its entries when ctx ends.
func NewScheduler(ctx context.Context) *Scheduler {
	s := &Scheduler{ctx: ctx}
	go func() {
		<-ctx.Done()
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.c != nil {
			<-s.c.Stop().Done()
		}
	}()
	return s
}

// Set replaces all entries (in time.Local as it is now). Invalid specs
// leave the running set unchanged.
func (s *Scheduler) Set(entries []Entry) error {
	c := cron.New(cron.WithLocation(time.Local))
	for _, e := range entries {
		if e.Spec == Off || e.Spec == "" {
			slog.Info("schedule disabled", "task", e.Name)
			continue
		}
		e := e
		if _, err := c.AddFunc(e.Spec, func() {
			slog.Info("scheduled task starting", "task", e.Name)
			s.run(e)
		}); err != nil {
			return fmt.Errorf("schedule %s %q: %w", e.Name, e.Spec, err)
		}
		slog.Info("scheduled", "task", e.Name, "spec", e.Spec, "next", mustNext(e.Spec).Format(time.RFC3339))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.c != nil {
		s.c.Stop() // a running task finishes on its own
	}
	s.c, s.entries = c, entries
	c.Start()
	return nil
}

// Within lists the entries (name and clock time) that run at a clock time
// for which in is true.
func (s *Scheduler) Within(in func(time.Time) bool) (out []Entry) {
	s.mu.Lock()
	entries := s.entries
	s.mu.Unlock()
	for _, e := range entries {
		sp, err := cron.ParseStandard(e.Spec)
		if err != nil {
			continue // off
		}
		now := time.Now().In(time.Local)
		// A month covers daily, weekly and monthly tasks.
		for t := sp.Next(now); !t.IsZero() && t.Before(now.AddDate(0, 0, 32)); t = sp.Next(t) {
			if in(t) {
				out = append(out, Entry{Name: e.Name, Spec: t.Format("15:04")})
				break
			}
		}
	}
	return out
}
