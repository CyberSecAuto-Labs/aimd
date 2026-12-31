package hide

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
)

// CheckName returns an error if a path cannot be tracked because no rule can hide it.
func CheckName(p string) error {
	_, err := gitPattern(p)
	return err
}

// gitPattern returns the rule that hides exactly path, a file or a folder. It has
// no slash at the end, so that it still applies if a folder becomes a file.
func gitPattern(p string) (string, error) {
	if strings.ContainsAny(p, "\r\n") {
		return "", fmt.Errorf("%q cannot be hidden from git: its name contains a line break", p)
	}
	return "/" + escape(p), nil
}

// searchPattern is gitPattern for ripgrep, which drops any white space at the end of
// a line. "?" stands for what a line cannot hold.
func searchPattern(p string) string {
	s := []rune(escape(p))
	for i, r := range s {
		last := i == len(s)-1
		if r == '\n' || r == '\r' || (last && r != ' ' && unicode.IsSpace(r)) {
			s[i] = '?'
		}
	}
	return "/" + string(s)
}

// special lists the characters with a meaning in a rule. Braces have none for Git,
// but ripgrep reads the exclude file too, and to it {a,b} means a or b.
const special = `\*?[{}`

func escape(p string) string {
	var sb strings.Builder
	trailing := len(strings.TrimRight(p, " "))
	for i, r := range p {
		if strings.ContainsRune(special, r) || i >= trailing {
			sb.WriteByte('\\')
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

// needsSearchFile reports whether search would miss a tracked file without help. In
// a plain folder that only happens to names starting with a dot.
func needsSearchFile(r Rules) bool {
	if len(r.Tracked) == 0 {
		return false
	}
	return r.Git || r.Dotted || slices.ContainsFunc(r.Tracked, func(t history.Tracked) bool {
		return slices.ContainsFunc(strings.Split(t.Path, "/"), dotted)
	})
}

func dotted(name string) bool { return strings.HasPrefix(name, ".") }

// searchRules returns the lines for .ignore. They are made together and in this
// order, because the last matching line decides: open the folders on the way, add
// the tracked paths, then close what must stay out.
func searchRules(root string, r Rules) ([]string, error) {
	tracked := slices.Clone(r.Tracked)
	slices.SortFunc(tracked, func(a, b history.Tracked) int { return strings.Compare(a.Path, b.Path) })

	opened, err := foldersToOpen(root, tracked, r.Git)
	if err != nil {
		return nil, err
	}
	var rules []string
	for _, dir := range opened {
		p := searchPattern(dir)
		rules = append(rules, "!"+p+"/", p+"/*")
	}
	for _, t := range tracked {
		p := searchPattern(t.Path)
		rules = append(rules, "!"+p)
		if t.Dir {
			rules = append(rules, "!"+p+"/**")
		}
	}
	rules = append(rules, ".git")
	for _, c := range slices.Sorted(slices.Values(r.Closed)) {
		rules = append(rules, searchPattern(c))
	}
	return rules, nil
}

// foldersToOpen returns the folders above tracked paths that search would not
// enter: dot-folders, folders the project ignores, and everything below those.
// Parents come before their children.
func foldersToOpen(root string, tracked []history.Tracked, git bool) ([]string, error) {
	var parents []string
	for _, t := range tracked {
		for dir := path.Dir(t.Path); dir != "."; dir = path.Dir(dir) {
			parents = append(parents, dir)
		}
	}
	slices.Sort(parents)
	parents = slices.Compact(parents)
	ignored := map[string]bool{}
	if git && len(parents) > 0 {
		visible, err := Check(root, parents)
		if err != nil {
			return nil, err
		}
		for _, p := range parents {
			ignored[p] = !slices.Contains(visible, p)
		}
	}
	var open []string
	closed := map[string]bool{}
	for _, p := range parents { // sorted, so a parent comes first
		if closed[path.Dir(p)] || dotted(path.Base(p)) || ignored[p] {
			closed[p] = true
			open = append(open, p)
		}
	}
	return open, nil
}
