package history

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Change is the complete new state of one project.
type Change struct {
	Parent        CommitID // the save that Files is based on, "" for none
	Key           string
	Info          Info
	Files         Tree
	Verb, Machine string
	Remove        bool // take the project out of the store instead
	Again         bool // make a save also if nothing changed
}

// Commit saves c on top of the last save. Nothing else in the store can end up in
// it. When c changes nothing, it makes no commit and returns the last one. An
// error means that nothing was saved.
func (s *Store) Commit(c Change) (CommitID, bool, error) {
	if err := checkKey(c.Key); err != nil {
		return "", false, fmt.Errorf("project key %q: %w", c.Key, err)
	}
	parent, err := s.at(c.Parent)
	if err != nil {
		return "", false, err
	}
	before, err := s.entries(parent, "")
	if err != nil {
		return "", false, err
	}
	want, err := s.after(before, c)
	if err != nil {
		return "", false, err
	}
	// Also what did not change, and even if nothing did: a save says that the files are
	// safe. Git only notices damage when it reads them.
	if !c.Remove {
		root, mine := projects+c.Key+"/", map[BlobID]bool{}
		for p, e := range want {
			if strings.HasPrefix(p, root) {
				mine[BlobID(e.id)] = true
			}
		}
		if err := s.CheckBlobs(mine); err != nil {
			return "", false, err
		}
	}
	if maps.Equal(before, want) && !c.Again {
		return parent, false, nil
	}
	tree, err := s.buildTree(parent, before, want)
	if err != nil {
		return "", false, err
	}
	id, err := s.commitTree(tree, message(c.Verb, c.Info.Name, c.Machine, c.Key), parent)
	if err != nil {
		return "", false, err
	}
	// Git leaves out what it cannot store without an error, so read it back.
	got, err := s.entries(id, "")
	if err != nil {
		return "", false, err
	}
	if !maps.Equal(got, want) {
		return "", false, errors.New("the new save does not match your files; nothing was saved")
	}
	if s.beforeMove != nil {
		s.beforeMove()
	}
	if err := s.moveBranch(id, parent); err != nil {
		return "", false, err
	}
	return id, true, nil
}

// after returns every entry of the store once c is applied to before.
func (s *Store) after(before map[string]entry, c Change) (map[string]entry, error) {
	root := projects + c.Key + "/"
	want := maps.Clone(before)
	maps.DeleteFunc(want, func(p string, _ entry) bool { return strings.HasPrefix(p, root) })
	if c.Remove {
		return want, nil
	}
	if _, ok := before[root+infoName]; !ok && len(want) != len(before) {
		return nil, fmt.Errorf("project %s in the store: %w", c.Key, errNoInfo)
	}
	info := c.Info
	info.Format = format
	// The order has no meaning, so it must not look like a change.
	info.Tracked = append([]Tracked{}, info.Tracked...)
	slices.SortFunc(info.Tracked, func(a, b Tracked) int { return strings.Compare(a.Path, b.Path) })
	info.Except = slices.Sorted(slices.Values(info.Except))
	if err := checkInfo(info); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("describing the project: %w", err)
	}
	blob, err := s.WriteBlob(append(data, '\n'))
	if err != nil {
		return nil, err
	}
	want[root+infoName] = entry{mode: modeFile, id: string(blob)}
	for p, f := range c.Files {
		if err := CheckPath(p); err != nil {
			return nil, fmt.Errorf("%q cannot be saved: %w", p, err)
		}
		e := entry{mode: modeFile, id: string(f.Blob)}
		if f.Exec {
			e.mode = modeExec
		}
		want[root+filesName+p] = e
	}
	return want, nil
}

// buildTree writes the tree for want, starting from the parent commit. It uses its
// own index file, so that changes staged in the store by hand are not included.
func (s *Store) buildTree(parent CommitID, before, want map[string]entry) (string, error) {
	tmp, err := os.MkdirTemp(filepath.Join(s.dir, ".git"), "aimd-index-*")
	if err != nil {
		return "", fmt.Errorf("creating a private index: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	index := filepath.Join(tmp, "index")

	start := []string{"read-tree", "--empty"}
	if parent != "" {
		start = []string{"read-tree", string(parent)}
	}
	if _, err := (command{dir: s.dir, args: start, index: index}).run(); err != nil {
		return "", err
	}
	// Removals first: a file may have become a folder.
	var changes strings.Builder
	for _, p := range sortedKeys(before) {
		if _, kept := want[p]; !kept {
			fmt.Fprintf(&changes, "0 %s\t%s\x00", strings.Repeat("0", len(before[p].id)), p)
		}
	}
	for _, p := range sortedKeys(want) {
		if want[p] != before[p] {
			fmt.Fprintf(&changes, "%s %s 0\t%s\x00", want[p].mode, want[p].id, p)
		}
	}
	update := command{dir: s.dir, args: []string{"update-index", "-z", "--index-info"}, in: []byte(changes.String()), index: index}
	if _, err := update.run(); err != nil {
		return "", err
	}
	out, err := command{dir: s.dir, args: []string{"write-tree"}, index: index}.run()
	return strings.TrimSpace(string(out)), err
}

// at returns the last save, and an error if that is not id.
func (s *Store) at(id CommitID) (CommitID, error) {
	head, err := s.Head()
	if err != nil {
		return "", err
	}
	if head != id {
		return "", ErrStoreChanged
	}
	return head, nil
}

func (s *Store) commitTree(tree, msg string, parents ...CommitID) (CommitID, error) {
	args := []string{"commit-tree", "--no-gpg-sign", tree}
	for _, p := range parents {
		if p != "" {
			args = append(args, "-p", string(p))
		}
	}
	out, err := command{dir: s.dir, args: args, in: []byte(msg)}.run()
	return CommitID(strings.TrimSpace(string(out))), err
}

// moveBranch makes id the last save, unless the branch is no longer at from.
func (s *Store) moveBranch(id, from CommitID) error {
	old := string(from)
	if old == "" {
		old = strings.Repeat("0", len(id))
	}
	if _, err := s.git("update-ref", "-m", "aimd", mainRef, string(id), old); err != nil {
		return fmt.Errorf("recording the save: %w", err)
	}
	now, err := s.Head()
	if err != nil {
		return err
	}
	if now != id {
		return errors.New("recording the save: the store's branch did not move")
	}
	return nil
}

// message returns a commit message whose trailers Log reads back.
func message(verb, name, machine, key string) string {
	line := func(v string) string { return strings.Join(strings.Fields(v), " ") }
	msg := fmt.Sprintf("%s: %s [%s]\n\nAimd-Verb: %s\nAimd-Machine: %s\n",
		line(verb), line(name), line(machine), line(verb), line(machine))
	if key != "" {
		msg += "Aimd-Project: " + trailerKey(key) + "\n"
	}
	return msg
}

// trailerKey writes a project key so that git gives it back as it was: a folder's
// name can have any white space.
func trailerKey(key string) string {
	var b strings.Builder
	for _, c := range []byte(key) {
		if c <= ' ' || c == '%' || c == 0x7f {
			fmt.Fprintf(&b, "%%%02X", c)
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// RefreshCopies makes the store's readable files and its ordinary index match the
// last save. They are a convenience: nothing is ever saved from them.
func (s *Store) RefreshCopies() error {
	head, err := s.Head()
	if err != nil || head == "" {
		return err
	}
	attributes := filepath.Join(s.dir, ".git", "info", "attributes")
	if err := os.Mkdir(filepath.Dir(attributes), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("refreshing the readable copies: %w", err)
	}
	if err := os.WriteFile(attributes, []byte(rawBytes), 0o600); err != nil {
		return fmt.Errorf("refreshing the readable copies: %w", err)
	}
	if _, err := s.git("read-tree", "--reset", "-u", string(head)); err != nil {
		return fmt.Errorf("refreshing the readable copies: %w", err)
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
