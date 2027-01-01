package engine

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/hide"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

// Track starts saving files and folders of one project, and saves them.
func (e *Engine) Track(paths []string) (Report, error) {
	if len(paths) == 0 {
		return Report{}, errors.New("no path given")
	}
	var in Project
	var rels []string
	for _, given := range paths {
		p, rel, err := e.Locate(given)
		if err != nil {
			return Report{Project: p}, err
		}
		if in.Root != "" && p.Root != in.Root {
			return Report{Project: p}, fmt.Errorf("%s is in another project than %s; track them one after the other", given, paths[0])
		}
		in, rels = p, append(rels, rel)
	}
	s, err := e.begin(in)
	if err != nil {
		return Report{}, err
	}
	defer s.end()

	info := s.info
	for _, rel := range rels {
		if info, err = s.add(info, rel); err != nil {
			return Report{Project: s.p}, err
		}
	}
	r, err := s.save(info, "track", false)
	if err == nil && s.p.Git {
		var unread []string
		if r.OnBranches, unread, err = hide.OnOtherBranches(s.p.Root, info.Tracked); err != nil {
			err = fmt.Errorf("saved, but looking at the project's other branches failed: %w", err)
		}
		r.Warnings = append(r.Warnings, unreadBranches(unread)...)
	}
	return r, err
}

// add returns info with rel tracked as well.
func (s *session) add(info history.Info, rel string) (history.Info, error) {
	if rel == "" {
		return info, errors.New("a whole project cannot be tracked; name the files or folders in it")
	}
	if err := errors.Join(history.CheckPath(rel), hide.CheckName(rel)); err != nil {
		return info, fmt.Errorf("%q cannot be tracked: %w", rel, err)
	}
	// On macOS the name given may differ from the one on disk.
	rel, err := s.dir.Spelling(rel)
	if err != nil {
		return info, fmt.Errorf("tracking: %w", err)
	}
	found, _, err := s.dir.List(rel, func(projfs.Entry) bool { return false })
	if err != nil || len(found) == 0 {
		return info, fmt.Errorf("%s cannot be tracked: %w", rel, errors.Join(err, errUnreadable(found)))
	}
	kind := found[0].Kind
	if kind != projfs.File && kind != projfs.Folder {
		return info, fmt.Errorf("%s cannot be tracked: it is a %s", rel, kind)
	}

	if i := slices.IndexFunc(info.Except, func(x string) bool { return underSpelled(rel, x) }); i >= 0 {
		if onThisSystem(info.Except[i]) != onThisSystem(rel) {
			return info, fmt.Errorf("%s is inside %s, which you untracked; track that again instead", rel, info.Except[i])
		}
		info.Except = slices.Delete(slices.Clone(info.Except), i, i+1)
		// Another spelling of it may be there as well.
		info.Except = slices.DeleteFunc(info.Except, func(x string) bool { return onThisSystem(x) == onThisSystem(rel) })
		return info, nil
	}
	if covered(info, rel) {
		return info, nil
	}
	if err := s.refuseName(rel); err != nil {
		return info, err
	}
	info.Tracked = s.without(info.Tracked, rel)
	info.Tracked = append(info.Tracked, history.Tracked{Path: rel, Dir: kind == projfs.Folder})
	return info, nil
}

// without returns what is tracked without the paths inside rel, which is tracked from
// now on. A folder whose files are all missing stays in it: it may be a drive that is
// not connected, and only somebody who tracks it can be asked about that.
func (s *session) without(tracked []history.Tracked, rel string) []history.Tracked {
	return slices.DeleteFunc(slices.Clone(tracked), func(t history.Tracked) bool {
		return under(t.Path, rel) && (t.Path == rel || !t.Dir || !s.allMissing(t.Path))
	})
}

// allMissing reports whether a folder has saved files, and none of them is there.
func (s *session) allMissing(dir string) bool {
	saved := false
	for p := range s.last {
		if under(p, dir) {
			if saved = true; isFile(filepath.Join(s.p.Root, p)) && exists(filepath.Join(s.p.Root, p)) {
				return false
			}
		}
	}
	return saved
}

func errUnreadable(found []projfs.Entry) error {
	if len(found) == 0 {
		return errors.New("it cannot be read")
	}
	return nil
}

func (s *session) refuseName(rel string) error {
	name := onThisSystem(rel)
	first, _, _ := strings.Cut(name, "/")
	switch {
	case name == projfs.SearchFileName, name == ".rgignore", first == projfs.PlainStaging:
		return fmt.Errorf("%s cannot be tracked: aimd uses it itself", rel)
	case s.p.Git && isIgnoreFile(rel):
		return fmt.Errorf("%s cannot be tracked: restoring an old version could make private files visible to git", rel)
	}
	return nil
}

func onThisSystem(p string) string {
	if projfs.FoldsNames {
		return projfs.Fold(p)
	}
	return p
}

func isIgnoreFile(p string) bool { return path.Base(onThisSystem(p)) == ".gitignore" }

// Untrack stops saving a path, or everything tracked below it. The files stay where
// they are, and their saved versions stay in the history. A path inside a tracked
// folder stays hidden from git, since git cannot show a part of a hidden folder.
func (e *Engine) Untrack(given string) (Report, error) {
	p, rel, err := e.Locate(given)
	if err != nil {
		return Report{Project: p}, err
	}
	s, err := e.begin(p)
	if err != nil {
		return Report{Project: p}, err
	}
	defer s.end()
	if !s.inStore {
		return Report{Project: s.p}, fmt.Errorf("%s: %w", given, ErrNotTracked)
	}
	if spelled, err := s.dir.Spelling(rel); err == nil {
		rel = spelled
	}

	info, before := s.info, len(s.info.Tracked)
	info.Tracked = slices.DeleteFunc(slices.Clone(info.Tracked), func(t history.Tracked) bool { return rel == "" || under(t.Path, rel) })
	// Also if the path itself was tracked: see without.
	inFolder := covered(info, rel) && !excepted(info, rel)
	if len(info.Tracked) == before && !inFolder {
		return s.finishUntrack(given, rel)
	}
	info.Except = slices.DeleteFunc(slices.Clone(info.Except), func(x string) bool {
		return !covered(info, x) || (inFolder && underSpelled(x, rel))
	})
	if inFolder {
		info.Except = append(info.Except, rel)
	}
	r, err := s.save(info, "untrack", true)
	if err != nil || !inFolder || !s.p.Git {
		return r, err
	}
	if r.StillHidden, err = s.staysHidden(rel); err != nil {
		return r, fmt.Errorf("saved, but checking what git sees failed: %w", err)
	}
	return r, nil
}

// staysHidden asks git about a path that is not tracked any more, but inside a tracked
// folder. A rule in the project can show it all the same.
func (s *session) staysHidden(rel string) (bool, error) {
	path := []history.Tracked{{Path: rel, Dir: !isFile(filepath.Join(s.p.Root, rel))}}
	visible, err := hide.Check(s.p.Root, hide.Probes(path))
	if err != nil || len(visible) > 0 {
		return false, err //nolint:wrapcheck // the caller says what this was about
	}
	known, err := hide.InProjectGit(s.p.Root, path)
	return len(known) == 0, err //nolint:wrapcheck // the caller says what this was about
}

func isFile(path string) bool {
	fi, err := os.Lstat(path)
	return err != nil || !fi.IsDir()
}

// finishUntrack reports that a path is not tracked. An earlier try may have been
// stopped right after it recorded that, or another aimd may still hide the path, so
// this does what came next, without saving anything.
func (s *session) finishUntrack(given, rel string) (Report, error) {
	r := Report{Project: s.p, Commit: s.head}
	if s.e.DryRun {
		return r, fmt.Errorf("%s: %w", given, ErrNotTracked)
	}
	others, err := hide.Others(s.dir, s.info.Tracked)
	if err != nil {
		return r, fmt.Errorf("looking at what is hidden from git: %w", err)
	}
	others = slices.DeleteFunc(others, func(p string) bool { return rel != "" && !under(onThisSystem(p), onThisSystem(rel)) })
	if err := s.hide(&r, s.info.Tracked, true, others...); err != nil {
		return r, err
	}
	r.Shown = len(others) > 0
	if len(s.info.Tracked) == 0 {
		if _, err := hide.Searchable(s.dir, hide.Rules{}); err != nil {
			return r, fmt.Errorf("removing the rules for search: %w", err)
		}
	}
	return r, errors.Join(fmt.Errorf("%s: %w", given, ErrNotTracked), s.publish(&r))
}

// covered reports whether rel is tracked or inside a tracked folder.
func covered(info history.Info, rel string) bool {
	return slices.ContainsFunc(info.Tracked, func(t history.Tracked) bool { return under(rel, t.Path) })
}

// excepted reports whether the user untracked p inside a tracked folder.
func excepted(info history.Info, p string) bool {
	return slices.ContainsFunc(info.Except, func(x string) bool { return underSpelled(p, x) })
}

// underSpelled is under for names that this system may take for the same. In doubt,
// what the user untracked stays out.
func underSpelled(p, dir string) bool { return under(onThisSystem(p), onThisSystem(dir)) }

// under reports whether p is dir or inside it.
func under(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }
