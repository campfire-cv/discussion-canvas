// Package agent runs the per-session LLM loop that listens to transcript
// updates and drives the canvas through MCP tools.
package agent

import (
	"slices"
	"sync"
	"time"
)

// Clock abstracts time so debounce and timeouts can be tested deterministically.
type Clock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) Timer
}

// Timer represents a scheduled callback returned by Clock.AfterFunc.
type Timer interface {
	Stop() bool
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) AfterFunc(d time.Duration, f func()) Timer {
	return time.AfterFunc(d, f)
}

// RealClock returns a Clock backed by the standard library time package.
func RealClock() Clock { return realClock{} }

// FakeClock is a deterministic, manually-advanced Clock for tests.
type FakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	clock   *FakeClock
	fireAt  time.Time
	fn      func()
	stopped bool
	fired   bool
}

// NewFakeClock creates a FakeClock starting at start (or a fixed UTC time if zero).
func NewFakeClock(start time.Time) *FakeClock {
	if start.IsZero() {
		start = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	}
	return &FakeClock{now: start}
}

func (fc *FakeClock) Now() time.Time {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.now
}

func (fc *FakeClock) AfterFunc(d time.Duration, f func()) Timer {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if d <= 0 {
		t := &fakeTimer{clock: fc, fireAt: fc.now, fn: f, fired: true}
		go f()
		return t
	}
	t := &fakeTimer{
		clock:  fc,
		fireAt: fc.now.Add(d),
		fn:     f,
	}
	fc.timers = append(fc.timers, t)
	return t
}

func (ft *fakeTimer) Stop() bool {
	ft.clock.mu.Lock()
	defer ft.clock.mu.Unlock()
	if ft.fired || ft.stopped {
		return false
	}
	ft.stopped = true
	return true
}

// Advance moves the FakeClock forward by d and fires all due timers in order.
func (fc *FakeClock) Advance(d time.Duration) {
	fc.mu.Lock()
	target := fc.now.Add(d)
	for {
		var next *fakeTimer
		for _, t := range fc.timers {
			if t.stopped || t.fired || t.fireAt.After(target) {
				continue
			}
			if next == nil || t.fireAt.Before(next.fireAt) {
				next = t
			}
		}
		if next == nil {
			break
		}
		fc.now = next.fireAt
		next.fired = true
		fn := next.fn
		fc.mu.Unlock()
		fn()
		fc.mu.Lock()
	}
	fc.now = target
	fc.timers = slices.DeleteFunc(fc.timers, func(t *fakeTimer) bool {
		return t.fired || t.stopped
	})
	fc.mu.Unlock()
}
