package history

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// ChangeKind is what a save did to a file.
type ChangeKind int

// The kinds of change.
const (
	Added ChangeKind = iota
	Changed
	Deleted
)

func (k ChangeKind) String() string { return [...]string{"added", "changed", "deleted"}[k] }

// PathChange is one file in a save.
type PathChange struct {
	Path string
	Kind ChangeKind
}

// Version is a save that changed something in a project.
type Version struct {
	ID            CommitID
	When          time.Time
	Machine, Verb string
	Changes       []PathChange
}

// LastSave returns the newest save of a project that was not made with the verb
// except, "" if there is none, and whether it is the project's newest of all. It
// follows this store's own line, so a save from another machine never counts, even
// if KeepMine joined it.
func (s *Store) LastSave(key, except string) (id CommitID, newest bool, err error) {
	if err := checkKey(key); err != nil {
		return "", false, fmt.Errorf("project key %q: %w", key, err)
	}
	head, err := s.Head()
	if err != nil || head == "" {
		return "", false, err
	}
	out, err := s.git("rev-list", "--first-parent", "--no-commit-header",
		"--format=%H%x00%(trailers:key=Aimd-Project,valueonly,separator=%x20)%x00%(trailers:key=Aimd-Verb,valueonly,separator=%x20)", string(head))
	if err != nil {
		return "", false, err
	}
	newest = true
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Split(l, "\x00")
		if len(f) != 3 || f[1] != trailerKey(key) {
			continue
		}
		if f[2] != except {
			return CommitID(f[0]), newest, nil
		}
		newest = false
	}
	return "", false, nil
}

// EverTracked returns every path of a project that was tracked at some time up to a
// commit.
func (s *Store) EverTracked(at CommitID, key string) ([]string, error) {
	if err := checkKey(key); err != nil {
		return nil, fmt.Errorf("project key %q: %w", key, err)
	}
	if at == "" {
		return nil, nil
	}
	out, err := s.git("--literal-pathspecs", "log", "-m", "--format=", "--raw", "--no-abbrev", "--no-renames", string(at), "--", projects+key+"/"+infoName)
	if err != nil {
		return nil, err
	}
	var ids, paths []string
	for _, l := range strings.Split(string(out), "\n") {
		// :100644 100644 <old id> <new id> M<tab><path>
		if f := strings.Fields(l); len(f) > 4 && f[1] == modeFile && !slices.Contains(ids, f[3]) {
			ids = append(ids, f[3])
		}
	}
	for _, id := range ids {
		data, err := s.ReadBlob(BlobID(id))
		if err != nil {
			return nil, err
		}
		info, err := parseInfo(data)
		if err != nil {
			continue // written by another version; nothing depends on all of them
		}
		for _, t := range info.Tracked {
			if !slices.Contains(paths, t.Path) {
				paths = append(paths, t.Path)
			}
		}
	}
	return paths, nil
}

// Log lists the saves that changed path, newest first: a file, a folder, or
// everything in the project for "". It includes saves from another machine that
// KeepMine joined. A limit of 0 means all.
func (s *Store) Log(key, path string, limit int) ([]Version, error) {
	if err := checkKey(key); err != nil {
		return nil, fmt.Errorf("project key %q: %w", key, err)
	}
	head, err := s.Head()
	if err != nil || head == "" {
		return nil, err
	}
	root := projects + key + "/" + filesName
	where := strings.TrimSuffix(root+path, "/")

	// Full history: by default git skips a line of history whose end result was
	// not kept, which is exactly where the other machine's versions are.
	out, err := s.git("--literal-pathspecs", "rev-list", "--full-history", "--no-commit-header",
		"--format=%H%x00%cI%x00%(trailers:key=Aimd-Verb,valueonly,separator=%x20)%x00%(trailers:key=Aimd-Machine,valueonly,separator=%x20)%x00",
		string(head), "--", where)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	var found []Version
	var ids strings.Builder
	// A zero byte cannot occur in a commit, so it separates the fields. Git adds a
	// line break after each commit.
	fields := strings.Split(string(out), "\x00")
	for ; len(fields) >= 4; fields = fields[4:] {
		f := fields[:4]
		f[0] = strings.TrimPrefix(f[0], "\n")
		when, err := time.Parse(time.RFC3339, f[1])
		if err != nil {
			return nil, fmt.Errorf("reading the store's history: %w", err)
		}
		found = append(found, Version{ID: CommitID(f[0]), When: when, Verb: f[2], Machine: f[3]})
		ids.WriteString(f[0] + "\n")
	}

	changes, err := s.changes(ids.String(), root, where)
	if err != nil {
		return nil, err
	}
	var versions []Version
	for _, v := range found {
		v.Changes = changes[v.ID]
		if len(v.Changes) == 0 {
			continue // a KeepMine commit, which changes nothing here
		}
		versions = append(versions, v)
		if len(versions) == limit {
			break
		}
	}
	return versions, nil
}

// changes compares each commit in ids with its first parent, below where.
func (s *Store) changes(ids, root, where string) (map[CommitID][]PathChange, error) {
	out, err := command{dir: s.dir, in: []byte(ids), args: []string{"--literal-pathspecs", "diff-tree", "--stdin", "--root", "-r", "-z",
		"--raw", "--no-renames", "--no-abbrev", "--diff-merges=first-parent", "--", where}}.run()
	if err != nil {
		return nil, err
	}
	found := map[CommitID][]PathChange{}
	var at CommitID
	fields := strings.Split(string(out), "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if !strings.HasPrefix(f, ":") {
			at = CommitID(f) // also the empty field at the end
			continue
		}
		i++
		if i == len(fields) {
			return nil, fmt.Errorf("unexpected end of the store's history after %q", f)
		}
		c := PathChange{Path: strings.TrimPrefix(fields[i], root), Kind: Changed}
		switch f[strings.LastIndex(f, " ")+1:] {
		case "A":
			c.Kind = Added
		case "D":
			c.Kind = Deleted
		}
		found[at] = append(found[at], c)
	}
	return found, nil
}

// When returns the time of a save.
func (s *Store) When(id CommitID) (time.Time, error) {
	out, err := s.line("show", "-s", "--format=%cI", string(id), "--")
	if err != nil {
		return time.Time{}, err
	}
	when, err := time.Parse(time.RFC3339, out)
	if err != nil {
		return when, fmt.Errorf("reading the store's history: %w", err)
	}
	return when, nil
}
