package hide

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

// search is one tracked path being looked for on one branch.
type search struct {
	path, branch string
	tree         string   // where to look next
	rest         []string // what is left of the path, below tree
}

// OnOtherBranches returns the tracked paths that switching to another branch would
// replace without a warning, with the names of those branches. That is so if the
// branch has the path itself, or a file where the path has a folder. unread has the
// branches that a partial clone lacks the folders of.
func OnOtherBranches(root string, tracked []history.Tracked) (found map[string][]string, unread []string, err error) {
	if len(tracked) == 0 {
		return nil, nil, nil
	}
	out, err := git(root, nil, "for-each-ref", "--format=%(HEAD)%(symref)%00%(refname:short)%00%(tree)", "refs/heads", "refs/remotes")
	if err != nil {
		return nil, nil, err
	}
	var todo []search
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(l, "\x00")
		if len(f) != 3 || strings.TrimSpace(f[0]) != "" || f[2] == "" {
			continue // the current branch, or a name for another one
		}
		for _, t := range tracked {
			todo = append(todo, search{path: t.Path, branch: f[1], tree: f[2], rest: strings.Split(t.Path, "/")})
		}
	}
	found = map[string][]string{}
	for len(todo) > 0 { // one level of folders at a time, on all branches at once
		trees, err := readTrees(root, todo)
		if err != nil {
			return nil, nil, err
		}
		var next []search
		for _, s := range todo {
			entries, have := trees[s.tree]
			if !have && !slices.Contains(unread, s.branch) {
				unread = append(unread, s.branch)
			}
			for _, e := range entries {
				if !sameName(e.name, s.rest[0]) {
					continue
				}
				if e.folder && len(s.rest) > 1 {
					next = append(next, search{path: s.path, branch: s.branch, tree: e.id, rest: s.rest[1:]})
				} else if !slices.Contains(found[s.path], s.branch) {
					found[s.path] = append(found[s.path], s.branch)
				}
			}
		}
		todo = next
	}
	for _, branches := range found {
		slices.Sort(branches)
	}
	slices.Sort(unread)
	return found, unread, nil
}

func sameName(a, b string) bool {
	return a == b || (projfs.FoldsNames && projfs.Fold(a) == projfs.Fold(b))
}

type treeEntry struct {
	name, id string
	folder   bool
}

// readTrees returns the trees that the repository has.
func readTrees(root string, searches []search) (map[string][]treeEntry, error) {
	ids := map[string]bool{}
	for _, s := range searches {
		ids[s.tree] = true
	}
	in := strings.Join(slices.Sorted(maps.Keys(ids)), "\n") + "\n"
	out, err := git(root, []byte(in), "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	trees := map[string][]treeEntry{}
	for range ids {
		head, rest, ok := bytes.Cut(out, []byte("\n"))
		f := strings.Fields(string(head))
		if ok && len(f) == 2 && f[1] == "missing" {
			out = rest
			continue
		}
		if !ok || len(f) != 3 || f[1] != "tree" {
			return nil, fmt.Errorf("git cannot read a folder of another branch: %s", head)
		}
		size, err := strconv.Atoi(f[2])
		if err != nil || size >= len(rest) {
			return nil, fmt.Errorf("git's answer about another branch is cut off: %s", head)
		}
		if trees[f[0]], err = parseTree(rest[:size], len(f[0])/2); err != nil {
			return nil, err
		}
		out = rest[size+1:]
	}
	return trees, nil
}

// parseTree reads a Git tree: for each entry "<mode> <name>", a zero byte and the
// raw ID.
func parseTree(b []byte, idSize int) ([]treeEntry, error) {
	var entries []treeEntry
	for len(b) > 0 {
		head, rest, ok := bytes.Cut(b, []byte{0})
		mode, name, ok2 := strings.Cut(string(head), " ")
		if !ok || !ok2 || len(rest) < idSize {
			return nil, errors.New("a folder of another branch is damaged")
		}
		entries = append(entries, treeEntry{name: name, id: fmt.Sprintf("%x", rest[:idSize]), folder: mode == "40000"})
		b = rest[idSize:]
	}
	return entries, nil
}
