package apps

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// Recreating an app's container also recreates the apps that go through it
// (rejoin). Two operations must not do that to one app at the same time:
// Compose then trips over the other one's half-renamed containers. So an
// operation holds the app and its dependents while it changes containers,
// and others wait for it. All are taken at once, so nothing can deadlock.

// hold waits until no other operation holds name or its dependents, takes
// them and returns what lets them go.
func (m *Manager) hold(ctx context.Context, name string) (func(), error) {
	return m.holdWhen(ctx, name, func() bool { return true })
}

// holdUpdate also lets the updates of the apps that name goes through finish
// first: name is then recreated once, not twice.
func (m *Manager) holdUpdate(ctx context.Context, name string) (func(), error) {
	via := m.joins(name)
	return m.holdWhen(ctx, name, func() bool {
		return !slices.ContainsFunc(via, func(n string) bool { return m.ops[n] == "update" })
	})
}

// holdWhen: ready is called with m.mu held.
func (m *Manager) holdWhen(ctx context.Context, name string, ready func() bool) (func(), error) {
	for {
		want := append([]string{name}, m.dependents(name)...)
		m.mu.Lock()
		if ready() && !slices.ContainsFunc(want, func(n string) bool { return m.held[n] }) {
			if m.held == nil {
				m.held = map[string]bool{}
			}
			for _, n := range want {
				m.held[n] = true
			}
			m.mu.Unlock()
			return func() {
				m.mu.Lock()
				for _, n := range want {
					delete(m.held, n)
				}
				m.wake()
				m.mu.Unlock()
			}, nil
		}
		if m.changed == nil {
			m.changed = make(chan struct{})
		}
		changed := m.changed
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			why := ctx.Err()
			if errors.Is(why, context.DeadlineExceeded) {
				why = errors.New("시간 초과")
			}
			return nil, fmt.Errorf("연결된 앱의 작업이 끝나기를 기다리다 그만두었습니다 (앱은 그대로): %w", why)
		case <-changed:
		}
	}
}

// wake lets the waiting operations look again. Called with m.mu held.
func (m *Manager) wake() {
	if m.changed != nil {
		close(m.changed)
		m.changed = nil
	}
}
