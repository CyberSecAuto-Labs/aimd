package capture

import (
	"errors"
	"io/fs"
	"maps"
	"path"
	"slices"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

// collide marks files that macOS could not keep apart. It returns the saved files
// that only changed their spelling, such as readme.md to README.md, with their new
// one.
func (s *scan) collide(l listing) (respelled map[string]string) {
	onDisk := map[string][]string{}
	for _, f := range l.files {
		onDisk[projfs.Fold(f)] = append(onDisk[projfs.Fold(f)], f)
	}
	for _, names := range onDisk {
		if len(names) > 1 {
			for _, p := range names {
				s.skipped[p] = BadName
			}
		}
	}

	before := map[string][]string{} // by the present spelling
	for p := range s.in.Last {
		if !s.covers(p) || l.has[p] {
			continue
		}
		// The disk knows best which names it takes for the same.
		if now, err := s.in.Dir.Spelling(p); err == nil && l.has[now] {
			before[now] = append(before[now], p)
		}
	}
	respelled = map[string]string{}
	for now, old := range before {
		if _, known := s.in.Last[now]; !known && len(old) == 1 {
			respelled[old[0]] = now
			continue
		}
		s.skipped[now] = BadName
		for _, p := range old {
			s.skipped[p] = BadName
		}
	}
	return respelled
}

// missing returns the saved files that are gone. back means that one of the files
// not in the listing is there after all.
func (s *scan) missing(l listing, respelled map[string]string) (gone []string, back bool) {
	for p := range s.in.Last {
		if _, ok := respelled[p]; ok || l.has[p] || !s.covers(p) || insideIgnorable(p) {
			continue
		}
		now, err := s.locate(p)
		switch {
		case s.blocked(p) || s.blocked(now):
		case errors.Is(err, fs.ErrNotExist):
			gone = append(gone, p)
		case err != nil:
			s.held[p] = Unreadable
		default:
			gone, back = append(gone, p), true
		}
	}
	slices.Sort(gone)
	return gone, back
}

// locate returns the present spelling of p. If p cannot be found, that is so for the
// folders above it that can, and the error says why.
func (s *scan) locate(p string) (string, error) {
	now, err := s.in.Dir.Spelling(p)
	if err == nil {
		return now, nil
	}
	rest := path.Base(p)
	for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
		if now, dirErr := s.in.Dir.Spelling(dir); dirErr == nil {
			return now + "/" + rest, err //nolint:wrapcheck // only compared
		}
		rest = path.Base(dir) + "/" + rest
	}
	return p, err //nolint:wrapcheck // only compared
}

// deletions decides about saved files that are no longer there. It returns those to
// keep because somebody has to confirm that they were deleted. fresh counts the new
// files: one with the same content explains one that is gone.
func (s *scan) deletions(gone []string, fresh map[history.File]int, l listing) (keep []string) {
	question := map[string]bool{}
	missing := 0
	for _, p := range gone {
		if f := s.in.Last[p]; fresh[f] > 0 {
			fresh[f]--
			continue
		}
		missing++
		question[p] = true
	}
	// A tracked folder that is missing or empty may be a drive that is not mounted.
	empty := false
	for _, t := range s.in.Info.Tracked {
		if !t.Dir || slices.ContainsFunc(l.entries, func(e found) bool { return !e.folder && under(e.path, t.Path) }) {
			continue
		}
		for _, p := range gone {
			if under(p, t.Path) {
				empty = true
				question[p] = true
			}
		}
	}
	if missing <= 1 && !empty && (missing == 0 || !s.in.Unrestored) {
		return nil
	}
	paths := slices.Sorted(maps.Keys(question))
	if s.in.Ask != nil {
		if record, answered := s.in.Ask.Deletions(paths); answered && record {
			return nil
		}
	}
	return paths
}
