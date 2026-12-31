package hide

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/gitcmd"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
)

// Check asks Git which of the paths it would show. A rule in the exclude file does
// not prove anything, since the project's .gitignore files can cancel it. Paths
// need not exist.
func Check(root string, paths []string) (visible []string, err error) {
	for _, p := range paths {
		// Quiet mode, one path at a time: with -v, git also reports the rules that
		// cancel hiding as a match.
		_, err := git(root, nil, "check-ignore", "-q", "--no-index", "--", p)
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			visible = append(visible, p)
			continue
		}
		if err != nil {
			return nil, err
		}
	}
	return visible, nil
}

// InProjectGit returns the files at or below the tracked paths that the project's
// Git already contains. Those cannot be hidden.
func InProjectGit(root string, tracked []history.Tracked) ([]string, error) {
	if len(tracked) == 0 {
		return nil, nil // without a path, git would list everything
	}
	out, err := git(root, nil, append([]string{"--literal-pathspecs", "ls-files", "-z", "--"}, paths(tracked)...)...)
	if err != nil {
		return nil, err
	}
	found := fields(out)
	slices.Sort(found)
	return slices.Compact(found), nil // an unmerged file is listed several times
}

// OnOtherBranches returns the tracked paths that exist on a branch other than the
// current one, with the names of those branches. Switching to such a branch makes
// Git replace the hidden file without a warning.
func OnOtherBranches(root string, tracked []history.Tracked) (map[string][]string, error) {
	if len(tracked) == 0 {
		return nil, nil
	}
	out, err := git(root, nil, "for-each-ref", "--format=%(HEAD)%(symref)%00%(refname:short)%00%(objectname)", "refs/heads", "refs/remotes")
	if err != nil {
		return nil, err
	}
	names, err := gitSpelling(root, paths(tracked))
	if err != nil {
		return nil, err
	}
	type query struct{ path, branch string }
	var queries []query
	var in strings.Builder
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(l, "\x00")
		if len(f) != 3 || strings.TrimSpace(f[0]) != "" {
			continue // the current branch, or a name for another one
		}
		for i, t := range tracked {
			queries = append(queries, query{path: t.Path, branch: f[1]})
			in.WriteString(f[2] + ":" + names[i] + "\n")
		}
	}
	if len(queries) == 0 {
		return nil, nil
	}
	out, err = git(root, []byte(in.String()), "cat-file", "--batch-check=%(objecttype)")
	if err != nil {
		return nil, err
	}
	answers := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(answers) != len(queries) {
		return nil, fmt.Errorf("git answered %d of %d questions about other branches", len(answers), len(queries))
	}
	found := map[string][]string{}
	for i, a := range answers {
		if a == "blob" || a == "tree" {
			found[queries[i].path] = append(found[queries[i].path], queries[i].branch)
		}
	}
	return found, nil
}

// gitSpelling returns the paths as Git spells them. On macOS, Git composes accents
// that the file system may store apart, and a rule in the other form hides nothing.
func gitSpelling(root string, paths []string) ([]string, error) {
	if !slices.ContainsFunc(paths, notASCII) {
		return paths, nil
	}
	// Git only composes names given as arguments, and then has no option to print
	// them raw.
	out, err := git(root, nil, append([]string{"check-ignore", "-v", "-n", "--no-index", "--"}, paths...)...)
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
		spelled = append(spelled, name)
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
	cmd.Stdin = strings.NewReader(string(in))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("asking git about %s: %w %s", root, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
