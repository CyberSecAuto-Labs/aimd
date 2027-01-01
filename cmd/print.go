package cmd

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/output"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

// line prints one line. Names in it may come from files, so nothing in them can start
// a line of its own.
func (a *app) line(color output.Color, mark, format string, args ...any) {
	if color != "" {
		mark = output.Colorize(a.Out, color, mark)
	}
	_, _ = fmt.Fprintln(a.Out, mark+" "+output.Line(fmt.Sprintf(format, args...)))
}

func (a *app) ok(format string, args ...any)     { a.line(output.Green, "✓", format, args...) }
func (a *app) change(format string, args ...any) { a.line(output.Yellow, "✎", format, args...) }
func (a *app) warn(format string, args ...any)   { a.line(output.Yellow, "⚠", format, args...) }
func (a *app) bad(format string, args ...any)    { a.line(output.Red, "✗", format, args...) }
func (a *app) info(format string, args ...any)   { a.line("", " ", format, args...) }

func (a *app) plain(format string, args ...any) {
	_, _ = fmt.Fprintln(a.Out, output.Line(fmt.Sprintf(format, args...)))
}

func (a *app) prompt(question string) {
	_, _ = fmt.Fprint(a.Out, output.Colorize(a.Out, output.Yellow, "?")+" "+output.Line(question))
}

// notTracked says how to start, for a project without tracked files.
func (a *app) notTracked(name string) {
	a.plain("Nothing is tracked in %s yet. Run `aimd track <path>` to start.", name)
}

// dry ends the output of a dry run.
func (a *app) dry() error {
	a.info("Nothing was changed (dry run)")
	return nil
}

// files is "1 file" or "3 files".
func files(n int) string { return count(n, "file") }

func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func changes(changed, added, deleted []string) string {
	var parts []string
	for _, c := range []struct {
		paths []string
		what  string
	}{{changed, "changed"}, {added, "new"}, {deleted, "deleted"}} {
		if len(c.paths) > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", len(c.paths), c.what))
		}
	}
	return strings.Join(parts, ", ")
}

// list names a few paths and counts the rest.
func list(paths []string) string {
	const most = 8
	if len(paths) <= most+1 {
		return strings.Join(paths, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(paths[:most], ", "), len(paths)-most)
}

func isAre(paths []string) string {
	if len(paths) == 1 {
		return "is"
	}
	return "are"
}

// ago says how long ago something was.
func ago(t time.Time) string {
	d := time.Since(t)
	hours := int(d.Hours())
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return count(int(d.Minutes()), "minute") + " ago"
	case hours < 24:
		return count(hours, "hour") + " ago"
	case hours < 48:
		return "yesterday"
	case hours < 24*30:
		return count(hours/24, "day") + " ago"
	default:
		return t.Local().Format("2006-01-02")
	}
}

func short(id history.CommitID) string { return string(id[:min(len(id), 7)]) }

// shown is a tracked path as a user would write it.
func shown(t history.Tracked) string {
	if t.Dir {
		return t.Path + "/"
	}
	return t.Path
}

// saved prints what a save did.
func (a *app) saved(r engine.Report) {
	word := map[bool]string{true: "Would track", false: "Tracking"}[a.dryRun]
	for _, m := range r.Followed {
		how := map[bool]string{true: "as well as", false: "instead of"}[m.Both]
		a.ok("%s %s %s %s", word, shown(m.To), how, shown(m.From))
	}
	what := changes(r.Result.Changed, r.Result.New, r.Result.Deleted)
	all := everything(len(r.Result.Held) + len(r.Result.Skipped) + len(r.Kept))
	switch {
	case a.dryRun && what != "":
		a.ok("Would save %s", what)
	case a.dryRun:
		a.ok("%s is saved already", all)
	case what != "":
		a.ok("Saved %s", what)
	case r.Made:
		a.ok("Saved")
	case r.Push == history.Pushed:
		a.ok("%s was saved already, but not pushed", all)
	case r.Push == history.NothingToPush:
		a.ok("%s was saved already", all)
	default:
		a.ok("%s is saved", all)
	}
}

// everything starts a sentence, which must not hide that n files are not saved.
func everything(n int) string {
	if n > 0 {
		return "Everything else"
	}
	return "Everything"
}

// pushed prints what became of a push.
func (a *app) pushed(state history.PushState, problem string) {
	switch state {
	case history.Pushed:
		a.ok("Pushed to your private store")
	case history.Offline, history.Rejected:
		a.warn("Not pushed, the next save tries again: %s", oneLine(problem))
	case history.UnknownSaves:
		a.warn("Not pushed: your private store has saves this machine doesn't know. Run `aimd save` to decide")
	case history.NotPushed, history.NothingToPush:
	}
}

// oneLine joins the lines of a message of git.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// attention prints what a save could not do as usual.
func (a *app) attention(r engine.Report) {
	a.moves(r.Moves)
	a.visible(r.Visible, r.InGit)
	a.exposed(r.Exposed)
	a.held(r.Result.Held)
	a.kept(r.Kept)
	for _, w := range r.Warnings {
		a.warn("%s", w)
	}
	n := 0
	for _, why := range r.Result.Skipped {
		if why != capture.Refused || !r.Made { // the user's own choice is no news
			n++
		}
	}
	if n > 0 {
		a.info("%s %s not saved, `aimd status` says why", files(n), map[bool]string{true: "is", false: "are"}[n == 1])
	}
}

func (a *app) visible(visible, inGit []string) {
	for _, p := range inGit {
		a.warn("%s is already in this project's Git, so it can't be hidden", p)
	}
	for _, p := range visible {
		a.warn("%s can be seen by Git, because a rule in this project's .gitignore shows it", p)
	}
}

func (a *app) moves(moves []engine.Move) {
	for _, m := range moves {
		a.warn("%s. Run `aimd save` in a terminal to hide and save it there", movedText(m))
	}
}

func movedText(m engine.Move) string {
	return shown(m.From) + " is now " + shown(m.To) + ", where Git can see it"
}

func (a *app) exposed(dirs []string) {
	for _, d := range dirs {
		a.warn("%s/ %s", d, exposedText)
	}
}

// exposedText follows the name of a folder.
const exposedText = "has become a Git repository of its own, and that one can see private files in it. List them in its .git/info/exclude, or remove its .git folder"

func (a *app) held(held map[string]capture.Reason) {
	var gone []string
	for _, p := range slices.Sorted(maps.Keys(held)) {
		switch why := held[p]; why {
		case capture.Moved: // see moves
		case capture.Deleted:
			gone = append(gone, p)
		case capture.LikelySecret:
			a.warn("%s is not saved: it %s. Run `aimd save` in a terminal to decide", p, why)
		default:
			a.warn("%s is not saved for now: %s. The next save tries again", p, reason(why))
		}
	}
	if len(gone) > 0 {
		a.warn("%s %s gone, but not recorded as deleted: %s. Run `aimd save` in a terminal to decide", files(len(gone)), isAre(gone), list(gone))
	}
}

func (a *app) kept(kept []projfs.Leftover) {
	for _, l := range kept {
		name := l.Note.Path
		if name == "" {
			name = "a file"
		}
		a.warn("An edit to %s came in during a restore and is not saved. It is in %s", name, l.Where)
	}
}

func (a *app) otherBranches(found map[string][]string) {
	for _, p := range slices.Sorted(maps.Keys(found)) {
		word := "branch"
		if len(found[p]) > 1 {
			word = "branches"
		}
		a.warn("%s is also on the %s %s. Switching to it replaces your file without a warning", p, word, list(found[p]))
	}
}

// reason completes "it is not saved: …".
func reason(r capture.Reason) string {
	switch r {
	case capture.LikelySecret, capture.Changing, capture.Unreadable, capture.KindChanged:
		return "it " + r.String()
	case capture.TooBig, capture.Link, capture.Special, capture.NestedRepo:
		return "it is " + r.String()
	case capture.Refused, capture.BadName, capture.Deleted, capture.Moved:
		return r.String()
	}
	return r.String()
}
