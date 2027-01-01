package cmd

import (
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
	send func(title, text string) error
	now  func() time.Time

	mu    sync.Mutex
	shown map[string][]string  // by problem, the items it was shown for
	since map[string]time.Time // when a project began to fail
}

func newAlerts(a *app) *alerts {
	return &alerts{send: a.Notify, now: a.Now, shown: map[string][]string{}, since: map[string]time.Time{}}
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
	if slices.ContainsFunc(items, func(i string) bool { return !slices.Contains(before, i) }) {
		_ = l.send("aimd", text) // the log has it too
	}
}

// failing notes whether a project can be saved, and shows it after a while if not.
func (l *alerts) failing(name string, err error) {
	if l == nil {
		return
	}
	l.mu.Lock()
	since, known := l.since[name]
	switch {
	case err == nil:
		delete(l.since, name)
	case !known:
		since = l.now()
		l.since[name] = since
	}
	l.mu.Unlock()
	if err == nil {
		l.about("failing "+name, "")
	} else if l.now().Sub(since) >= failsTooLong {
		l.about("failing "+name, name+": saving fails. Run `aimd status` there", "it")
	}
}
