package hide

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

// CheckName returns an error if a path cannot be tracked because no rule can hide it.
func CheckName(p string) error {
	_, err := gitPattern(p)
	return err
}

// gitPattern returns the rule that hides exactly p, a file or a folder. It has no
// slash at the end, so that it still applies if a folder becomes a file.
func gitPattern(p string) (string, error) {
	if strings.ContainsAny(p, "\r\n") {
		return "", fmt.Errorf("%q cannot be hidden from git: its name contains a line break", p)
	}
	return "/" + escape(p), nil
}

// searchPatterns returns the rules for ripgrep that match exactly p. ripgrep does not
// know that macOS treats different spellings of an accent as one name.
func searchPatterns(p string) []string {
	spellings := []string{p}
	if projfs.FoldsNames {
		spellings = []string{p, norm.NFC.String(p), norm.NFD.String(p)}
		slices.Sort(spellings)
		spellings = slices.Compact(spellings)
	}
	var out []string
	for _, s := range spellings {
		s = escape(s)
		// ripgrep drops any white space at the end of a line. To it, {x} is just x.
		if r, size := utf8.DecodeLastRuneInString(s); r != ' ' && unicode.IsSpace(r) {
			s = s[:len(s)-size] + "{" + string(r) + "}"
		}
		out = append(out, "/"+s)
	}
	return out
}

// patternPath returns the path that a rule made by gitPattern hides.
func patternPath(rule string) string {
	var sb strings.Builder
	escaped := false
	for _, r := range strings.TrimPrefix(rule, "/") {
		if escaped = r == '\\' && !escaped; !escaped {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

// closingPatterns is searchPatterns for names that may contain a line break, which a
// rule cannot hold. Its "?" may close another file too, but never opens one.
func closingPatterns(p string) []string {
	out := searchPatterns(p)
	for i := range out {
		out[i] = strings.NewReplacer("\n", "?", "\r", "?").Replace(out[i])
	}
	return out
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

// needsSearchFile reports whether search would miss a tracked file without help, or
// find one it must not. In a plain folder it only misses names starting with a dot.
func needsSearchFile(r Rules, git bool) bool {
	if len(r.Tracked) == 0 {
		return false
	}
	return git || r.Dotted || len(r.Closed) > 0 || slices.ContainsFunc(r.Tracked, func(t history.Tracked) bool {
		return slices.ContainsFunc(strings.Split(t.Path, "/"), dotted)
	})
}

func dotted(name string) bool { return strings.HasPrefix(name, ".") }

// searchRules returns the lines for .ignore. They are made together and in this
// order, because the last matching line decides: open the folders on the way, add
// the tracked paths, then close what must stay out.
func searchRules(root string, r Rules, git bool) ([]string, error) {
	tracked := slices.Clone(r.Tracked)
	slices.SortFunc(tracked, func(a, b history.Tracked) int { return strings.Compare(a.Path, b.Path) })

	opened, err := foldersToOpen(root, tracked, git)
	if err != nil {
		return nil, err
	}
	var rules []string
	for _, dir := range opened {
		for _, p := range searchPatterns(dir) {
			rules = append(rules, "!"+p+"/", p+"/*")
		}
	}
	for _, t := range tracked {
		for _, p := range searchPatterns(t.Path) {
			rules = append(rules, "!"+p)
			if t.Dir {
				rules = append(rules, "!"+p+"/**")
			}
		}
	}
	rules = append(rules, ".git")
	for _, c := range slices.Sorted(slices.Values(r.Closed)) {
		rules = append(rules, closingPatterns(c)...)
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
