package cmd

import (
	"errors"
	"fmt"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
)

var errNeedsYes = errors.New("this needs your confirmation: run it in a terminal, or with --yes")

// asker asks what the engine cannot know.
type asker struct{ a *app }

// Secret asks whether a likely secret may be saved.
func (k asker) Secret(path string) (save, answered bool) {
	return k.a.confirm(fmt.Sprintf("%s looks like a secret. Save it to your private store?", path))
}

// Moved asks whether to go on with a tracked path under its new name.
func (k asker) Moved(m engine.Move) (follow, answered bool) {
	return k.a.confirm(fmt.Sprintf("%s is now %s, where Git can see it. Hide and save it there?", shown(m.From), shown(m.To)))
}

// Deletions asks whether missing files are really deleted.
func (k asker) Deletions(paths []string) (record, answered bool) {
	question := "This file is gone. Record it as deleted? Its saved versions stay in history"
	if len(paths) > 1 {
		question = fmt.Sprintf("These %d files are gone. Record them as deleted? Their saved versions stay in history", len(paths))
	}
	if !k.a.yes {
		for _, p := range paths {
			k.a.info("%s", p)
		}
	}
	return k.a.confirm(question)
}

// confirm asks a question. answered is false if there is nobody to ask, or if they
// closed the input instead of answering.
func (a *app) confirm(question string) (yes, answered bool) {
	if a.yes {
		return true, true
	}
	if !a.Terminal {
		return false, false
	}
	a.prompt(question + " [y/N] ")
	line, ok := a.typed()
	if !ok {
		return false, false
	}
	switch strings.ToLower(line) {
	case "y", "yes":
		return true, true
	}
	return false, true
}

// typed reads one line. A line that was not finished with Enter is no answer.
func (a *app) typed() (string, bool) {
	line, err := a.in.ReadString('\n')
	if err != nil {
		_, _ = fmt.Fprintln(a.Out)
		return "", false
	}
	return strings.TrimSpace(line), true
}

// mustConfirm is confirm for a command that does nothing without a yes.
func (a *app) mustConfirm(question string) (bool, error) {
	yes, answered := a.confirm(question)
	if !answered {
		return false, errNeedsYes
	}
	if !yes {
		a.plain("Nothing was changed")
	}
	return yes, nil
}
