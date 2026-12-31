package capture

import (
	"maps"
	"runtime"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
)

// foldsNames says that the system usually treats "A.md" and "a.md" as one file.
const foldsNames = runtime.GOOS == "darwin"

// fold returns the form in which macOS compares names: without case, and with
// accents composed.
func fold(p string) string { return norm.NFC.String(strings.ToLower(norm.NFC.String(p))) }

// collide marks files that macOS could not keep apart, and returns the saved paths
// that only changed their spelling, such as readme.md to README.md.
func (s *scan) collide(l listing) (respelled map[string]bool) {
	onDisk, saved := map[string][]string{}, map[string][]string{}
	for _, f := range l.files {
		onDisk[fold(f)] = append(onDisk[fold(f)], f)
	}
	for p := range s.in.Last {
		if s.covers(p) && !l.has[p] {
			saved[fold(p)] = append(saved[fold(p)], p)
		}
	}
	respelled = map[string]bool{}
	for name, here := range onDisk {
		gone := saved[name]
		_, known := s.in.Last[here[0]]
		switch {
		case len(here) > 1:
		case !foldsNames || len(gone) == 0:
			continue
		case !known:
			for _, p := range gone {
				respelled[p] = true
			}
			continue
		}
		for _, p := range slices.Concat(here, gone) {
			s.skipped[p] = BadName
		}
	}
	return respelled
}

// deletions decides about saved files that are no longer there. It returns those
// to keep because somebody has to confirm that they were deleted.
func (s *scan) deletions(gone []string, files history.Tree, l listing) (keep []string) {
	// A new file with the same content explains one that is gone.
	fresh := map[history.BlobID]int{}
	for p, f := range files {
		if _, known := s.in.Last[p]; !known {
			fresh[f.Blob]++
		}
	}
	question := map[string]bool{}
	missing := 0
	for _, p := range gone {
		blob := s.in.Last[p].Blob
		if fresh[blob] > 0 {
			fresh[blob]--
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
	if missing <= 1 && !empty {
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
