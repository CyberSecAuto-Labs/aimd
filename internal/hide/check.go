package hide

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/gitcmd"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

// Check asks Git which of the paths it would show. A rule in the exclude file does
// not prove anything, since the project's .gitignore files can cancel it. Paths
// need not exist.
func Check(root string, paths []string) (visible []string, err error) {
	// Git never looks behind a symlink.
	paths = slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return behindLink(root, p) })
	if len(paths) == 0 {
		return nil, nil
	}
	spelled, err := gitSpelling(root, paths)
	if err != nil {
		return nil, err
	}
	var in strings.Builder
	for _, p := range spelled {
		in.WriteString(literal(p) + "\x00")
	}
	out, err := git(root, []byte(in.String()), "check-ignore", "--no-index", "-v", "-n", "-z", "--stdin")
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		return nil, err
	}
	// For each path: file, line and text of the rule that decides, and the path.
	answers := fields(out)
	if len(answers) != 4*len(paths) {
		return nil, fmt.Errorf("git answered with %d fields for %d paths", len(answers), len(paths))
	}
	for i, p := range paths {
		if rule := answers[4*i+2]; rule == "" || strings.HasPrefix(rule, "!") {
			visible = append(visible, p)
		}
	}
	return visible, nil
}

// behindLink reports whether p leads through a symlink. "notes/" does if notes is one.
func behindLink(root, p string) bool {
	for i, c := range p {
		if c == '/' {
			if fi, err := os.Lstat(filepath.Join(root, p[:i])); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
				return true
			}
		}
	}
	return false
}

// literal protects a path that starts with a colon, which has a meaning to Git.
func literal(p string) string { return "./" + p }

// InProjectGit returns the files at or below the tracked paths that the project's
// Git already contains. Those cannot be hidden.
func InProjectGit(root string, tracked []history.Tracked) ([]string, error) {
	if len(tracked) == 0 {
		return nil, nil // without a path, git would list everything
	}
	args := []string{"--literal-pathspecs", "ls-files", "-z", "--"}
	if !projfs.FoldsNames {
		args = append(args, paths(tracked)...)
	}
	out, err := git(root, nil, args...)
	if err != nil {
		return nil, err
	}
	found := fields(out)
	if projfs.FoldsNames {
		// Git may know the file under another spelling, and would still commit it.
		var folded []string
		for _, t := range tracked {
			folded = append(folded, projfs.Fold(t.Path))
		}
		found = slices.DeleteFunc(found, func(p string) bool {
			p = projfs.Fold(p)
			return !slices.ContainsFunc(folded, func(t string) bool { return p == t || strings.HasPrefix(p, t+"/") })
		})
	}
	slices.Sort(found)
	return slices.Compact(found), nil // an unmerged file is listed several times
}

// Untracked returns the files that git would offer to add.
func Untracked(root string) ([]string, error) {
	out, err := git(root, nil, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	// A repository inside the project is listed as a folder.
	return slices.DeleteFunc(fields(out), func(p string) bool { return strings.HasSuffix(p, "/") }), nil
}

// gitSpelling returns the paths as Git spells them. On macOS, Git composes accents
// that the file system may store apart, and a rule in the other form hides nothing.
func gitSpelling(root string, paths []string) ([]string, error) {
	if !slices.ContainsFunc(paths, notASCII) {
		return paths, nil
	}
	var literals []string
	for _, p := range paths {
		literals = append(literals, literal(p))
	}
	// Git only composes names given as arguments, and then has no option to print
	// them raw.
	out, err := git(root, nil, append([]string{"check-ignore", "-v", "-n", "--no-index", "--"}, literals...)...)
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		return nil, err
	}
	var spelled []string
	for _, l := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		name := l[strings.LastIndex(l, "\t")+1:]
		if strings.HasPrefix(name, `"`) {
			if name, err = strconv.Unquote(name); err != nil {
				return nil, fmt.Errorf("reading git's answer %q: %w", l, err)
			}
		}
		spelled = append(spelled, strings.TrimPrefix(name, "./"))
	}
	if len(spelled) != len(paths) {
		return nil, fmt.Errorf("git answered with %d names for %d paths", len(spelled), len(paths))
	}
	return spelled, nil
}

func notASCII(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r > 127 })
}

func fields(out []byte) []string {
	if len(out) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

func git(root string, in []byte, args ...string) ([]byte, error) {
	cmd := gitcmd.Command(append([]string{"-C", root}, args...)...)
	// A partial clone would otherwise download what is missing, just for a look.
	cmd.Env = append(cmd.Env, "GIT_NO_LAZY_FETCH=1")
	cmd.Stdin = strings.NewReader(string(in))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("asking git about %s: %w %s", root, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
