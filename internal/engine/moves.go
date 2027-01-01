package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/hide"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

// Asker gets the answers that only the user can give.
type Asker interface {
	capture.Asker
	// Moved asks whether to go on with a tracked path under its new name.
	Moved(m Move) (follow, answered bool)
}

// Move is a tracked path whose files are gone, and where they seem to be now. Git can
// see them there.
type Move struct {
	From, To history.Tracked
	// Both means that there are files under the old name as well, which stay tracked.
	Both bool
}

// moves looks for tracked paths that were renamed or moved inside the project. The rule
// that hides a path does not move along, so its files may end up in the project's Git.
// A plain folder has no Git that could see them.
func (s *session) moves() ([]Move, error) {
	if !s.p.Git {
		return nil, nil
	}
	gone := map[history.Tracked][]string{}
	here := map[history.Tracked]bool{} // whether there are other files
	var ids []history.BlobID
	for _, t := range s.info.Tracked {
		now, err := s.present(t)
		if err != nil {
			continue // the scan reports it
		}
		here[t] = len(now) > 0
		for p := range s.last {
			if under(p, t.Path) && !excepted(s.info, p) && !now[onThisSystem(p)] {
				gone[t] = append(gone[t], p)
				ids = append(ids, s.last[p].Blob)
			}
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	now, err := s.untracked(ids)
	if err != nil || len(now) == 0 {
		return nil, err
	}
	var moves []Move
	for _, t := range s.info.Tracked {
		if len(gone[t]) == 0 {
			continue
		}
		to := s.fileNow(t, now)
		if t.Dir {
			to = s.folderNow(t, gone[t], now)
		}
		if to != "" && !covered(s.info, to) &&
			errors.Join(history.CheckPath(to), hide.CheckName(to), s.refuseName(to)) == nil {
			moves = append(moves, Move{From: t, To: history.Tracked{Path: to, Dir: t.Dir}, Both: here[t]})
		}
	}
	return moves, nil
}

// present returns what there is at a tracked path, except for folders.
func (s *session) present(t history.Tracked) (map[string]bool, error) {
	found, unreadable, err := s.dir.List(t.Path, func(projfs.Entry) bool { return true })
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil || len(unreadable) > 0 {
		return nil, fmt.Errorf("listing %s: %w", t.Path, errors.Join(err, errUnreadable(nil)))
	}
	now := map[string]bool{}
	for _, e := range found {
		if e.Kind != projfs.Folder && !capture.Ignorable(e.Path) {
			now[onThisSystem(e.Path)] = true
		}
	}
	return now, nil
}

// untracked returns the files that git shows as new and that have one of the contents.
func (s *session) untracked(ids []history.BlobID) (map[history.BlobID][]string, error) {
	sizes, err := s.e.Store.Sizes(ids)
	if err != nil {
		return nil, fmt.Errorf("the private store: %w", err)
	}
	delete(sizes, 0) // empty files say nothing
	if len(sizes) == 0 {
		return nil, nil
	}
	paths, err := hide.Untracked(s.p.Root)
	if err != nil {
		return nil, fmt.Errorf("looking for moved files: %w", err)
	}
	found := map[history.BlobID][]string{}
	for _, p := range paths {
		fi, err := os.Lstat(filepath.Join(s.p.Root, p))
		if err != nil || !fi.Mode().IsRegular() || !sizes[fi.Size()] {
			continue
		}
		c, err := s.dir.Read(p, projfs.SizeLimit)
		if err != nil {
			continue
		}
		if id := s.e.Store.BlobID(c.Bytes); slices.Contains(ids, id) {
			found[id] = append(found[id], p)
		}
	}
	return found, nil
}

// fileNow returns where a tracked file is now, or "": it has the same name in another
// folder, or another name in the same one. Any other file may have that content too.
func (s *session) fileNow(t history.Tracked, now map[history.BlobID][]string) string {
	for _, part := range []func(string) string{path.Base, path.Dir} {
		for _, p := range now[s.last[t.Path].Blob] {
			if onThisSystem(part(p)) == onThisSystem(part(t.Path)) {
				return p
			}
		}
	}
	return ""
}

// folderNow returns the folder that holds the files of a tracked folder now, at least
// half of them unchanged, or "". A few files that were moved out of it are no news.
func (s *session) folderNow(t history.Tracked, gone []string, now map[history.BlobID][]string) string {
	files := 0
	for p, f := range s.last {
		if under(p, t.Path) && f.Blob != s.e.Store.BlobID(nil) {
			files++
		}
	}
	votes := map[string]int{}
	for _, p := range gone {
		rel := strings.Split(strings.TrimPrefix(p, t.Path+"/"), "/")
		for _, other := range now[s.last[p].Blob] {
			parts := strings.Split(other, "/")
			n := len(parts) - len(rel)
			if n > 0 && onThisSystem(strings.Join(parts[n:], "/")) == onThisSystem(strings.Join(rel, "/")) {
				votes[strings.Join(parts[:n], "/")]++
			}
		}
	}
	best := ""
	for _, dir := range slices.Sorted(maps.Keys(votes)) {
		if votes[dir]*2 >= files && (best == "" || votes[dir] > votes[best]) {
			best = dir
		}
	}
	return best
}

// follow asks about moved paths. It returns the description of the project to go on
// with, and keeps what nobody decided about from being recorded as deleted.
func (s *session) follow() (info history.Info, followed, left []Move, err error) {
	info = s.info
	moves, err := s.moves()
	if err != nil {
		return info, nil, nil, err
	}
	s.answers = s.record.Answers[s.p.Key]
	for _, m := range moves {
		follow, answered := false, false
		if s.e.Ask != nil {
			follow, answered = s.e.Ask.Moved(m)
		}
		switch {
		case !answered:
			left = append(left, m)
			s.moved = append(s.moved, m.From.Path)
		case follow:
			followed = append(followed, m)
			info = m.apply(info)
			answers := map[string]home.Answer{}
			if m.Both {
				answers = maps.Clone(s.answers)
			}
			for p, a := range s.answers {
				answers[m.path(p)] = a
			}
			s.answers = answers
		}
	}
	return info, followed, left, nil
}

// path returns the new name of a path at or below From, and any other one as it is.
func (m Move) path(p string) string {
	if under(p, m.From.Path) {
		return m.To.Path + strings.TrimPrefix(p, m.From.Path)
	}
	return p
}

// apply returns info with the new path tracked, instead of the old one unless that has
// files again.
func (m Move) apply(info history.Info) history.Info {
	info.Tracked = slices.DeleteFunc(slices.Clone(info.Tracked), func(t history.Tracked) bool {
		return (t == m.From && !m.Both) || under(t.Path, m.To.Path)
	})
	if !covered(info, m.To.Path) {
		info.Tracked = append(info.Tracked, m.To)
	}
	var except []string
	for _, x := range info.Except {
		for _, x := range []string{x, m.path(x)} {
			if covered(info, x) && !slices.Contains(except, x) {
				except = append(except, x)
			}
		}
	}
	info.Except = except
	return info
}
