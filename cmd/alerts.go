package cmd

import (
	"context"
	"slices"
	"sync"
	"time"
)

const (
	failsTooLong  = 15 * time.Minute
	unpushedLimit = 24 * time.Hour
)

// alerts shows notifications about what the background service cannot ask. Each problem
// is shown once, and again if it was solved and comes back. They name no file, because
// others may see the screen. A nil alerts shows nothing.
type alerts struct {
	send  func(title, text string) error
	now   func() time.Time
	lost  func(err error) // called if a notification could not be shown
	queue chan alert

	mu    sync.Mutex
	shown map[string][]string  // by problem, the items it was shown for
	since map[string]time.Time // when a project began to fail, by key
}

type alert struct{ problem, text string }

func newAlerts(a *app, lost func(err error)) *alerts {
	return &alerts{send: a.Notify, now: a.Now, lost: lost, queue: make(chan alert, 100),
		shown: map[string][]string{}, since: map[string]time.Time{}}
}

// deliver shows what comes up until ctx ends. It is not done while saving, because
// that could take a while and keep the last save from being made.
func (l *alerts) deliver(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-l.queue:
			if err := l.send("aimd", m.text); err != nil {
				l.forget(m.problem) // the next save tries again
				l.lost(err)
			}
		}
	}
}

func (l *alerts) forget(problem string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.shown, problem)
}

// about shows text if the problem has items it was not shown for. Without items, the
// problem is solved.
func (l *alerts) about(problem, text string, items ...string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	before := l.shown[problem]
	l.shown[problem] = items
	l.mu.Unlock()
	if !slices.ContainsFunc(items, func(i string) bool { return !slices.Contains(before, i) }) {
		return
	}
	select {
	case l.queue <- alert{problem, text}:
	default: // far too many are waiting already
		l.forget(problem)
	}
}

// failing notes whether a project can be saved, and shows it after a while if not.
// Without a key, it is about all of them.
func (l *alerts) failing(key, name string, err error) {
	if l == nil {
		return
	}
	l.mu.Lock()
	since, known := l.since[key]
	switch {
	case err == nil:
		delete(l.since, key)
	case !known:
		since = l.now()
		l.since[key] = since
	}
	l.mu.Unlock()
	switch {
	case err == nil:
		l.about("failing "+key, "")
	case l.now().Sub(since) < failsTooLong:
	case key == "", key == unsent:
		l.about("failing ", "Saving fails. Run `aimd status --all` to see why", "it")
	default:
		l.about("failing "+key, name+": saving fails. Run `aimd status` there", "it")
	}
}
