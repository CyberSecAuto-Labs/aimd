package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/project"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

// Project is a folder whose files are tracked: a Git repository, or a plain folder.
type Project struct {
	Key, Name, RemoteURL, Root string
	Git                        bool

	gitDir string
}

// ProjectFor returns the project that path belongs to, and the path inside it with
// "/", "" for the project itself. The path need not exist. With ErrMoved and
// ErrSecondCopy, the project is returned too.
func (e *Engine) ProjectFor(path string) (Project, string, error) {
	r, err := home.LoadRecord(e.Home)
	if err != nil {
		return Project{}, "", fmt.Errorf("loading what aimd knows about this machine: %w", err)
	}
	return find(path, true, r)
}

// Locate is ProjectFor for the path of a tracked file or folder. If that is a
// symlink, it is the link itself that is meant, also when it leads to a project.
func (e *Engine) Locate(path string) (Project, string, error) {
	r, err := home.LoadRecord(e.Home)
	if err != nil {
		return Project{}, "", fmt.Errorf("loading what aimd knows about this machine: %w", err)
	}
	return find(path, false, r)
}

func movedTo(root, why string) error {
	return fmt.Errorf("%w: %s; run `aimd relocate` in %s if this is the project", ErrMoved, why, root)
}

func find(path string, follow bool, r *home.Record) (Project, string, error) {
	dir, rest, err := resolve(path, follow)
	if err != nil {
		return Project{}, "", err
	}
	repo, err := project.At(dir)
	if err != nil && !errors.Is(err, project.ErrNotRepository) {
		return Project{}, "", fmt.Errorf("looking for the project: %w", err)
	}
	key, place, recorded := nearest(r, dir)
	if repo == nil {
		if !recorded {
			if err := movedHere(r, dir); err != nil {
				return Project{}, "", err
			}
		}
		return plain(dir, rest, key, place, recorded)
	}

	p := Project{Key: repo.Key, Name: filepath.Base(repo.Root), RemoteURL: repo.RemoteURL, Root: repo.Root, Git: true, gitDir: repo.GitDir}
	rel, err := inside(p.Root, dir, rest)
	if err != nil {
		return p, "", err
	}
	if recorded && sameFolder(place.Path, p.Root) {
		// The key stays what it was at the first track, also if a remote was added.
		if !strings.HasPrefix(key, "local~") && repo.RemoteURL != "" && key != repo.Key {
			return p, rel, movedTo(p.Root, "the repository there belongs to "+repo.RemoteURL+" now")
		}
		p.Key = key
		if !place.Git {
			return p, rel, movedTo(p.Root, "the folder has become a git repository")
		}
		return p, rel, nil
	}
	if recorded && len(place.Path) > len(p.Root) {
		p.Key = key
		return p, rel, movedTo(p.Root, place.Path+" is now part of the git repository "+p.Root)
	}
	return p, rel, elsewhere(r, &p)
}

// plain returns the project for a path outside Git: the nearest recorded folder, or
// for a first track, the current folder.
func plain(dir, rest, key string, place home.Place, recorded bool) (Project, string, error) {
	if recorded {
		p := Project{Key: key, Name: filepath.Base(place.Path), Root: place.Path}
		rel, err := inside(p.Root, dir, rest)
		if err == nil && place.Git {
			err = movedTo(p.Root, place.Path+" is no longer a git repository")
		}
		return p, rel, err
	}
	root, _, err := resolve(".", true)
	if err != nil {
		return Project{}, "", err
	}
	p := Project{Key: project.DeriveKeyFromPath(root), Name: filepath.Base(root), Root: root}
	rel, err := inside(root, dir, rest)
	if err != nil {
		return Project{}, "", fmt.Errorf("%s is not in a project; go to the folder that should be one first", filepath.Join(dir, rest))
	}
	return p, rel, nil
}

// movedHere returns an error if dir is in a plain project that was moved.
func movedHere(r *home.Record, dir string) error {
	for ; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		fi, err := os.Stat(dir)
		if err != nil {
			return fmt.Errorf("finding the project: %w", err)
		}
		for _, place := range r.Projects {
			if !place.Git && place.Ino == inode(fi) && !exists(place.Path) {
				return movedTo(dir, "it was at "+place.Path)
			}
		}
	}
	return nil
}

// elsewhere returns an error if the project is recorded at another folder.
func elsewhere(r *home.Record, p *Project) error {
	for key, place := range r.Projects {
		if fi, err := os.Stat(p.Root); err == nil && place.Ino == inode(fi) && place.Git == p.Git && !exists(place.Path) {
			p.Key = key // the same folder under another name
			return movedTo(p.Root, "it was at "+place.Path)
		}
	}
	// Linked worktrees share the file that hides things from git, so each would
	// undo what the other one hid.
	for _, place := range r.Projects {
		if sharesGit(place, p) {
			return secondCopy(place)
		}
	}
	place, ok := r.Projects[p.Key]
	if !ok {
		return nil
	}
	if fi, err := os.Stat(place.Path); err == nil && inode(fi) == place.Ino {
		return secondCopy(place)
	}
	return movedTo(p.Root, "it was at "+place.Path)
}

// sharesGit reports whether p is another checkout of the repository at place.
func sharesGit(place home.Place, p *Project) bool {
	if !place.Git || !p.Git || !exists(place.Path) {
		return false
	}
	other, err := project.At(place.Path)
	return err == nil && sameFolder(other.GitDir, p.gitDir)
}

func secondCopy(place home.Place) error {
	return fmt.Errorf("%w at %s; aimd supports one copy per machine", ErrSecondCopy, place.Path)
}

// resolve returns the nearest folder that exists for path, without symlinks and as
// it is spelled on disk, and what is left of the path below it. A symlink at the end
// of path is kept as a name, unless follow is set and it leads to the root of a
// repository.
func resolve(path string, follow bool) (dir, rest string, err error) {
	full, err := filepath.Abs(path)
	if err != nil {
		return "", "", fmt.Errorf("finding %s: %w", path, err)
	}
	fi, err := os.Lstat(full)
	link := err == nil && fi.Mode()&fs.ModeSymlink != 0
	if link && path != "." {
		to, err := filepath.EvalSymlinks(full)
		if err != nil || !follow || !isRoot(to) {
			dir, rest, err := resolve(filepath.Dir(full), true)
			return dir, filepath.Join(rest, filepath.Base(full)), err
		}
	}
	for dir = full; ; dir = filepath.Dir(dir) {
		at, err := filepath.EvalSymlinks(dir)
		if err == nil {
			if fi, err := os.Stat(at); err == nil && fi.IsDir() {
				return onDisk(at), rest, nil
			}
		} else if !errors.Is(err, fs.ErrNotExist) && !strings.Contains(err.Error(), "not a directory") {
			return "", "", fmt.Errorf("finding %s: %w", path, err)
		}
		if dir == filepath.Dir(dir) {
			return "", "", fmt.Errorf("finding %s: %w", path, fs.ErrNotExist)
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

// onDisk returns the folder dir as it is spelled on disk. On macOS it is also found
// under other spellings, which would look like another folder here.
func onDisk(dir string) string {
	up, name := filepath.Dir(dir), filepath.Base(dir)
	if up == dir || !projfs.FoldsNames {
		return dir
	}
	up = onDisk(up)
	asGiven := filepath.Join(up, name)
	entries, err := os.ReadDir(up)
	if err != nil || slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() == name }) {
		return asGiven
	}
	for _, e := range entries {
		if p := filepath.Join(up, e.Name()); projfs.Fold(e.Name()) == projfs.Fold(name) && sameFolder(p, asGiven) {
			return p
		}
	}
	return asGiven
}

// contains reports whether inner is the folder outer or below it, whatever their
// spelling.
func contains(outer, inner string) bool {
	for ; ; inner = filepath.Dir(inner) {
		if sameFolder(outer, inner) {
			return true
		}
		if inner == filepath.Dir(inner) {
			return false
		}
	}
}

// overlaps returns an error if the plain folder p is inside another recorded one, or
// the reverse. Both would save the files they share, and restore them over each other.
func overlaps(r *home.Record, p *Project, key string) error {
	for other, place := range r.Projects {
		if other == key || p.Git || place.Git || !exists(place.Path) {
			continue
		}
		if contains(place.Path, p.Root) {
			return fmt.Errorf("%w: %s is inside the project %s", ErrRefusedPlace, p.Root, place.Path)
		}
		if contains(p.Root, place.Path) {
			return fmt.Errorf("%w: %s contains the project %s", ErrRefusedPlace, p.Root, place.Path)
		}
	}
	return nil
}

// isRoot reports whether dir is the root of a repository.
func isRoot(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

// inside returns the path of dir/rest relative to root, with "/".
func inside(root, dir, rest string) (string, error) {
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("%s is not in %s", filepath.Join(dir, rest), root)
	}
	rel = filepath.Join(rel, rest)
	if rel == "." {
		rel = ""
	}
	return filepath.ToSlash(rel), nil
}

// nearest returns the recorded project whose folder is dir or the closest above it.
func nearest(r *home.Record, dir string) (key string, place home.Place, ok bool) {
	for k, p := range r.Projects {
		if _, err := inside(p.Path, dir, ""); err == nil && len(p.Path) > len(place.Path) {
			key, place, ok = k, p, true
		}
	}
	return key, place, ok
}

func sameFolder(a, b string) bool {
	if a == b {
		return true
	}
	x, errX := os.Stat(a)
	y, errY := os.Stat(b)
	return errX == nil && errY == nil && os.SameFile(x, y)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// checkPlace refuses folders that must not become a project: aimd would hide or
// save far too much, or its own store.
func (e *Engine) checkPlace(root string) error {
	refuse := func(why string) error { return fmt.Errorf("%w: %s", ErrRefusedPlace, why) }
	if root == filepath.Dir(root) {
		return refuse("it is the top folder of the disk")
	}
	if user, err := os.UserHomeDir(); err == nil && sameFolder(user, root) {
		return refuse("it is your home folder")
	}
	for _, own := range []string{e.Home, e.Store.Dir()} {
		at, err := filepath.EvalSymlinks(own)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return fmt.Errorf("finding %s: %w", own, err)
		}
		if contains(at, root) || contains(root, at) {
			return refuse("it overlaps with aimd's own folder " + own)
		}
	}
	return nil
}

// checkGitDir refuses a repository whose own files git takes for files of a project.
// aimd keeps private files there, which is only safe in a folder called .git.
func checkGitDir(dir string) error {
	if at, err := filepath.EvalSymlinks(dir); err == nil {
		dir = at
	}
	for ; dir != "" && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if strings.EqualFold(filepath.Base(dir), ".git") {
			return nil
		}
		if up := filepath.Dir(dir); isRoot(up) {
			if _, err := project.At(up); err == nil { // an error: git has no files there
				return fmt.Errorf("%w: git itself would add the files in %s, which is not called .git", ErrRefusedPlace, dir)
			}
		}
	}
	return nil
}
